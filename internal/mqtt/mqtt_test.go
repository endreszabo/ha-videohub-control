package mqtt

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"

	"github.com/endreszabo/ha-videohub-control/internal/config"
	"github.com/endreszabo/ha-videohub-control/internal/store"
	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

var tt = Topics{Base: "vhc", Node: "n", Prefix: "homeassistant"}

func decode(t *testing.T, msgs []Message) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, m := range msgs {
		var v map[string]any
		if err := json.Unmarshal(m.Payload, &v); err != nil {
			t.Fatalf("%s: %v", m.Topic, err)
		}
		out[m.Topic] = v
	}
	return out
}

func TestOutputDiscovery(t *testing.T) {
	tv := store.Output{Hub: "studio", Number: 3, Label: "Living room TV", CanRoute: true, LockAware: true,
		Sources: []store.Source{{Input: 1, Option: "Camera"}, {Input: 4, Option: "Apple TV"}}}
	d := decode(t, OutputDiscovery(tt, tv, "1.0"))
	sensorTopic, selectTopic := "homeassistant/sensor/n/studio_output_3_current_source/config", "homeassistant/select/n/studio_output_3_source/config"
	if len(d) != 2 || d[sensorTopic] == nil || d[selectTopic] == nil {
		t.Fatalf("entities = %v", d)
	}
	sel := d[selectTopic]
	if sel["command_topic"] != "vhc/n/studio/output_3/source/set" || sel["state_topic"] != "vhc/n/studio/output_3/state" ||
		sel["availability_mode"] != "all" {
		t.Errorf("select = %v", sel)
	}
	if opts := sel["options"].([]any); len(opts) != 2 || opts[0] != "Camera" || opts[1] != "Apple TV" {
		t.Errorf("options = %v, want only the allowed inputs", opts)
	}
	avail := sel["availability"].([]any)
	if len(avail) != 3 || !strings.Contains(avail[2].(map[string]any)["value_template"].(string), "locked") {
		t.Errorf("select availability = %v, want bridge + hub + lock", avail)
	}
	if a := d[sensorTopic]["availability"].([]any); len(a) != 2 {
		t.Errorf("sensor availability = %v (lock must not hide the current source)", a)
	}
	dev := d[sensorTopic]["device"].(map[string]any)
	if dev["name"] != "studio Output 3 (Living room TV)" || dev["via_device"] != "n_studio" {
		t.Errorf("device = %v", dev)
	}

	// Without lock awareness the select only follows bridge and hub.
	tv.LockAware = false
	if a := decode(t, OutputDiscovery(tt, tv, "1.0"))[selectTopic]["availability"].([]any); len(a) != 2 {
		t.Errorf("availability = %v", a)
	}

	// A read-only output: just the sensor, default label not repeated.
	ro := store.Output{Hub: "studio", Number: 5, Label: "Output 5"}
	d = decode(t, OutputDiscovery(tt, ro, "1.0"))
	if len(d) != 1 {
		t.Errorf("read-only output has %d entities, want 1", len(d))
	}
	if n := d["homeassistant/sensor/n/studio_output_5_current_source/config"]["device"].(map[string]any)["name"]; n != "studio Output 5" {
		t.Errorf("device name = %v", n)
	}
}

func TestHubDiscovery(t *testing.T) {
	d := decode(t, HubDiscovery(tt, store.Hub{Name: "studio", Model: "Smart Videohub 12x12", UniqueID: "7C2E", ProtocolVersion: "2.8"}, "1.0"))
	c := d["homeassistant/binary_sensor/n/studio_connected/config"]
	dev := c["device"].(map[string]any)
	if c["state_topic"] != "vhc/n/studio/availability" || dev["model"] != "Smart Videohub 12x12" || dev["serial_number"] != "7C2E" {
		t.Errorf("hub = %v", c)
	}
}

func TestParseCommand(t *testing.T) {
	hub, key, action, ok := tt.ParseCommand("vhc/n/studio/output_3/source/set")
	if !ok || hub != "studio" || key != "output_3" || action != "source" {
		t.Errorf("parse = %q %q %q %v", hub, key, action, ok)
	}
	for _, bad := range []string{"vhc/n/studio/output_3/state", "other/n/studio/output_3/source/set", "vhc/n/studio/source/set"} {
		if _, _, _, ok := tt.ParseCommand(bad); ok {
			t.Errorf("parsed %q", bad)
		}
	}
}

type recExec struct {
	mu   sync.Mutex
	cmds []string
}

func (r *recExec) Execute(_ context.Context, hub, output, action, payload string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, strings.Join([]string{hub, output, action, payload}, " "))
	return nil
}

// TestBroker runs against a real broker when VHC_TEST_BROKER is set.
func TestBroker(t *testing.T) {
	broker := os.Getenv("VHC_TEST_BROKER")
	if broker == "" {
		t.Skip("VHC_TEST_BROKER not set")
	}
	lockAware := true
	st := store.New([]config.Hub{{Name: "studio", HubSettings: config.HubSettings{Expose: "listed", LockAware: &lockAware},
		Outputs: []config.OutputConfig{{Output: 1, AllowAll: true}}}}, nil)
	st.Update("studio", videohub.State{InputLabels: []string{"Cam", "Laptop"}, OutputLabels: []string{"TV"},
		Routing: []int{1}, Locks: []string{videohub.LockUnlocked}})
	cfg := config.Default().MQTT
	cfg.Broker, cfg.ClientID, cfg.NodeID, cfg.BaseTopic = broker, "vhc-test", "vhc_test", "vhc-test"
	ex := &recExec{}
	p, err := New(cfg, st, ex, "test", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	got := map[string]string{}
	sub := paho.NewClient(paho.NewClientOptions().AddBroker(broker).SetClientID("vhc-test-sub"))
	if tok := sub.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatalf("subscriber connect: %v", tok.Error())
	}
	defer sub.Disconnect(100)
	sub.Subscribe("#", 1, func(_ paho.Client, m paho.Message) {
		if strings.HasPrefix(m.Topic(), "vhc-test/") || strings.Contains(m.Topic(), "/vhc_test/") {
			mu.Lock()
			got[m.Topic()] = string(m.Payload())
			mu.Unlock()
		}
	}).Wait()

	// A stale retained command, as left behind by a misbehaving client. It
	// is replayed when the publisher subscribes and must be ignored.
	sub.Publish("vhc-test/vhc_test/studio/output_1/source/set", 1, true, "Cam").Wait()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = p.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Contains(got["vhc-test/vhc_test/studio/output_1/state"], `"option":"Laptop"`) &&
			got["vhc-test/vhc_test/studio/availability"] == "online" &&
			got["homeassistant/select/vhc_test/studio_output_1_source/config"] != ""
	})

	sub.Publish("vhc-test/vhc_test/studio/output_1/source/set", 1, false, "Cam").Wait()
	waitFor(t, func() bool {
		ex.mu.Lock()
		defer ex.mu.Unlock()
		return len(ex.cmds) == 1
	})
	time.Sleep(200 * time.Millisecond)
	ex.mu.Lock()
	if len(ex.cmds) != 1 || ex.cmds[0] != "studio output_1 source Cam" {
		t.Errorf("commands = %q", ex.cmds)
	}
	ex.mu.Unlock()

	sub.Unsubscribe("#").Wait()
	mu.Lock()
	defer mu.Unlock()
	for topic := range got {
		sub.Publish(topic, 1, true, []byte{}).Wait()
	}
	sub.Publish("vhc-test/vhc_test/studio/output_1/source/set", 1, true, []byte{}).Wait()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
