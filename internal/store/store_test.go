package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/endreszabo/ha-videohub-control/internal/config"
	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

func hubConfig(expose string, outputs ...config.OutputConfig) config.Hub {
	lockAware := true
	return config.Hub{Name: "studio", Host: "h", HubSettings: config.HubSettings{Expose: expose, LockAware: &lockAware},
		Inputs: []config.InputConfig{{Input: 4, Label: "Apple TV"}}, Outputs: outputs}
}

func state() videohub.State {
	return videohub.State{
		Model:        "Smart Videohub",
		InputLabels:  []string{"Camera", "Camera", "Laptop", "", "Spare"},
		OutputLabels: []string{"Living room", "Office", "Output 3"},
		Routing:      []int{0, 4, 1},
		Locks:        []string{videohub.LockUnlocked, videohub.LockLocked, videohub.LockUnlocked},
	}
}

func TestUpdate(t *testing.T) {
	st := New([]config.Hub{hubConfig("listed",
		config.OutputConfig{Output: 1, Label: "TV", Allowed: []int{1, 2, 4, 9}},
		config.OutputConfig{Output: 2, Allowed: []int{1, 3}},
		config.OutputConfig{Output: 3, Hidden: true},
	)}, nil)
	var outs []Output
	var hubs []Hub
	st.OnOutput(func(o Output) { outs = append(outs, o) })
	st.OnHub(func(h Hub) { hubs = append(hubs, h) })

	st.Update("studio", state())
	if len(outs) != 2 || len(hubs) != 1 || !hubs[0].Connected || hubs[0].Inputs != 5 {
		t.Fatalf("outs=%d hubs=%+v", len(outs), hubs)
	}
	o1, _ := st.Output("studio", "output_1")
	// Duplicate device labels are disambiguated, the config label wins,
	// input 9 is beyond the device and dropped.
	if want := []string{"Camera (#1)", "Camera (#2)", "Apple TV"}; !slices.Equal(o1.Options(), want) {
		t.Errorf("options = %q, want %q", o1.Options(), want)
	}
	if o1.Label != "TV" || o1.Input != 1 || o1.InputLabel != "Camera" || o1.Option != "Camera (#1)" || !o1.Allowed || !o1.CanRoute {
		t.Errorf("output 1 = %+v", o1)
	}
	// Output 2 is on input 5, which it may not use: no option, not allowed.
	o2, _ := st.Output("studio", "2")
	if o2.Label != "Office" || o2.Input != 5 || o2.InputLabel != "Spare" || o2.Option != "" || o2.Allowed || o2.Lock != videohub.LockLocked {
		t.Errorf("output 2 = %+v", o2)
	}
	if _, ok := st.Output("studio", "output_3"); ok {
		t.Error("hidden output exposed")
	}

	// No change, no notifications.
	outs, hubs = nil, nil
	st.Update("studio", state())
	if len(outs) != 0 || len(hubs) != 0 {
		t.Errorf("unchanged update notified %d outputs, %d hubs", len(outs), len(hubs))
	}

	// A routing push touches only that output.
	s := state()
	s.Routing[1] = 2
	st.Update("studio", s)
	if len(outs) != 1 || outs[0].Number != 2 || outs[0].Option != "Laptop" || !outs[0].Allowed || len(hubs) != 0 {
		t.Errorf("after push: %+v, hubs %d", outs, len(hubs))
	}

	// Connection loss is announced once.
	hubs = nil
	st.Failed("studio", errors.New("eof"))
	st.Failed("studio", errors.New("refused"))
	if len(hubs) != 1 || hubs[0].Connected || hubs[0].LastError != "eof" {
		t.Errorf("failures: %+v", hubs)
	}
	if !st.AllConnected() {
		t.Error("hub was connected once")
	}
}

func TestExposeAll(t *testing.T) {
	st := New([]config.Hub{hubConfig("all", config.OutputConfig{Output: 2, AllowAll: true})}, nil)
	st.Update("studio", state())
	h := st.Hubs()[0]
	if len(h.ExposedOutputs) != 3 {
		t.Fatalf("exposed %d outputs, want 3", len(h.ExposedOutputs))
	}
	if h.ExposedOutputs[0].CanRoute || !h.ExposedOutputs[1].CanRoute || len(h.ExposedOutputs[1].Sources) != 5 {
		t.Errorf("outputs = %+v", h.ExposedOutputs)
	}
	if h.ExposedOutputs[1].Sources[3].Option != "Apple TV" {
		t.Errorf("empty device label must fall back to config: %+v", h.ExposedOutputs[1].Sources)
	}
	if st.AllConnected() != true {
		t.Error("AllConnected")
	}
}

func TestInputFor(t *testing.T) {
	o := Output{Sources: []Source{{Input: 1, Option: "Camera"}, {Input: 3, Option: "Laptop"}}}
	for _, tc := range []struct {
		payload string
		n       int
		ok      bool
	}{
		{"Laptop", 3, true},
		{"#1", 1, true},
		{"#2", 2, false},
		{"Nope", 0, false},
		{"#x", 0, false},
	} {
		if n, ok := o.InputFor(tc.payload); n != tc.n || ok != tc.ok {
			t.Errorf("InputFor(%q) = %d, %v", tc.payload, n, ok)
		}
	}
}

func TestUnknownHub(t *testing.T) {
	st := New(nil, nil)
	st.Update("x", state())
	st.Failed("x", errors.New("e"))
	if _, ok := st.Output("x", "output_1"); ok || len(st.Hubs()) != 0 {
		t.Error("unknown hub tracked")
	}
}
