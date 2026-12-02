package metrics

import (
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/endreszabo/ha-videohub-control/internal/config"
	"github.com/endreszabo/ha-videohub-control/internal/control"
	"github.com/endreszabo/ha-videohub-control/internal/store"
	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

func TestMetrics(t *testing.T) {
	lockAware := true
	settings := config.HubSettings{Expose: "all", LockAware: &lockAware}
	st := store.New([]config.Hub{
		{Name: "studio", HubSettings: settings, Outputs: []config.OutputConfig{{Output: 1, Label: "TV", Allowed: []int{1}}}},
		{Name: "never", HubSettings: settings},
	}, nil)
	st.Update("studio", videohub.State{Model: "Smart Videohub", UniqueID: "7C2E", ProtocolVersion: "2.8",
		InputLabels: []string{"Cam", "Laptop"}, OutputLabels: []string{"Out A", "Out B"},
		Routing: []int{1, 0}, Locks: []string{videohub.LockUnlocked, videohub.LockLocked}})
	m := New("1.0", st, func() bool { return true })
	m.ObserveSession(videohub.Report{Hub: "studio", Event: videohub.EventConnected})
	m.ObserveSession(videohub.Report{Hub: "studio", Event: videohub.EventCommand, Latency: 3 * time.Millisecond})
	m.ObserveSession(videohub.Report{Hub: "studio", Event: videohub.EventCommand, Err: videohub.ErrNAK})
	m.ObserveCommand("studio", "source", nil)
	m.ObserveCommand("studio", "source", fmt.Errorf("x: %w", control.ErrForbidden))
	m.ObserveCommand("studio", "source", videohub.ErrNAK)
	m.ObserveCommand("studio", "source", errors.New("connection lost"))

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	text := string(body)
	for _, want := range []string{
		`videohub_control_hub_connected{videohub="studio"} 1`,
		`videohub_control_hub_info{model="Smart Videohub",protocol_version="2.8",unique_id="7C2E",videohub="studio"} 1`,
		`videohub_control_hub_video_inputs{videohub="studio"} 2`,
		`videohub_control_output_input{label="TV",output="1",videohub="studio"} 2`,
		`videohub_control_output_route_allowed{label="TV",output="1",videohub="studio"} 0`,
		`videohub_control_output_routable{label="Out B",output="2",videohub="studio"} 0`,
		`videohub_control_output_lock{label="Out B",lock="locked",output="2",videohub="studio"} 1`,
		`videohub_control_connects_total{videohub="studio"} 1`,
		`videohub_control_command_reply_seconds_count{reply="nak",videohub="studio"} 1`,
		`videohub_control_commands_total{action="source",result="ok",videohub="studio"} 1`,
		`videohub_control_commands_total{action="source",result="refused",videohub="studio"} 1`,
		`videohub_control_commands_total{action="source",result="nak",videohub="studio"} 1`,
		`videohub_control_commands_total{action="source",result="error",videohub="studio"} 1`,
		`videohub_control_mqtt_connected 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, unwanted := range []string{`videohub="never"`, `output_route_allowed{label="Out B"`} {
		if strings.Contains(text, unwanted) {
			t.Errorf("unexpected %s", unwanted)
		}
	}
}
