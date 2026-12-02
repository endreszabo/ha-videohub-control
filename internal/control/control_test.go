package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"

	"github.com/endreszabo/ha-videohub-control/internal/config"
	"github.com/endreszabo/ha-videohub-control/internal/store"
	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

type target struct {
	calls []string
	err   error
}

func (t *target) SetRoute(_ context.Context, output, input int) error {
	t.calls = append(t.calls, fmt.Sprintf("%d<-%d", output, input))
	return t.err
}

func setup() (*Controller, *target, *[]error) {
	lockAware := true
	st := store.New([]config.Hub{{Name: "studio", HubSettings: config.HubSettings{Expose: "listed", LockAware: &lockAware}, Outputs: []config.OutputConfig{
		{Output: 1, Allowed: []int{1, 3}},
		{Output: 2, AllowAll: true},
		{Output: 3},
	}}}, nil)
	st.Update("studio", videohub.State{
		InputLabels:  []string{"Cam", "Cam B", "Laptop"},
		OutputLabels: []string{"TV", "Office", "Booth"},
		Routing:      []int{0, 0, 0},
		Locks:        []string{videohub.LockUnlocked, videohub.LockLocked, videohub.LockUnlocked},
	})
	tg := &target{}
	var results []error
	c := New(st, map[string]Target{"studio": tg}, slog.New(slog.DiscardHandler))
	c.OnResult(func(_, _ string, err error) { results = append(results, err) })
	return c, tg, &results
}

func TestExecute(t *testing.T) {
	c, tg, results := setup()
	for _, tc := range []struct{ output, payload string }{
		{"output_1", "Laptop"},
		{"output_1", " #1 "},
	} {
		if err := c.Execute(t.Context(), "studio", tc.output, ActionSource, tc.payload); err != nil {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	if want := []string{"0<-2", "0<-0"}; !slices.Equal(tg.calls, want) {
		t.Errorf("calls = %v, want %v", tg.calls, want)
	}
	if len(*results) != 2 {
		t.Errorf("results = %v", *results)
	}
}

func TestRefused(t *testing.T) {
	c, tg, results := setup()
	for _, tc := range []struct {
		hub, output, action, payload string
		want                         error
	}{
		{"studio", "output_1", ActionSource, "Cam B", ErrBadPayload}, // exists, but is not an option
		{"studio", "output_1", ActionSource, "#2", ErrForbidden},
		{"studio", "output_1", ActionSource, "#99", ErrForbidden},
		{"studio", "output_1", "lock", "ON", ErrBadPayload},
		{"studio", "output_2", ActionSource, "Laptop", ErrForbidden}, // locked by another client
		{"studio", "output_3", ActionSource, "Cam", ErrForbidden},    // no sources configured
		{"studio", "output_9", ActionSource, "Cam", ErrUnknownOutput},
		{"other", "output_1", ActionSource, "Cam", ErrUnknownOutput},
	} {
		if err := c.Execute(t.Context(), tc.hub, tc.output, tc.action, tc.payload); !errors.Is(err, tc.want) {
			t.Errorf("%+v: err = %v", tc, err)
		}
	}
	if len(tg.calls) != 0 {
		t.Errorf("refused commands reached the hub: %v", tg.calls)
	}
	if len(*results) != 8 {
		t.Errorf("every refusal must be reported, got %d", len(*results))
	}
}

func TestNAK(t *testing.T) {
	c, tg, _ := setup()
	tg.err = videohub.ErrNAK
	if err := c.Execute(t.Context(), "studio", "output_1", ActionSource, "Laptop"); !errors.Is(err, videohub.ErrNAK) {
		t.Errorf("err = %v", err)
	}
}
