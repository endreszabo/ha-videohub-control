package main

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
	"github.com/endreszabo/ha-videohub-control/internal/videohub/vhtest"
)

// TestEndToEnd runs the whole service against a fake Videohub and a real
// broker when VHC_TEST_BROKER is set.
func TestEndToEnd(t *testing.T) {
	broker := os.Getenv("VHC_TEST_BROKER")
	if broker == "" {
		t.Skip("VHC_TEST_BROKER not set")
	}
	hub, err := vhtest.New(4, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	hub.SetInputLabel(2, "Apple TV")

	cfg := config.Default()
	cfg.Health.Listen = "127.0.0.1:0"
	cfg.MQTT.Broker, cfg.MQTT.NodeID, cfg.MQTT.BaseTopic, cfg.MQTT.ClientID = broker, "vhc_e2e", "vhc-e2e", "vhc-e2e"
	h := config.Hub{Name: "fake", Host: hub.Host(), HubSettings: cfg.Defaults,
		Outputs: []config.OutputConfig{{Output: 1, Label: "TV", Allowed: []int{1, 3}}, {Output: 2}}}
	h.Port = hub.Port()
	cfg.Videohubs = []config.Hub{h}

	var mu sync.Mutex
	got := map[string]string{}
	sub := paho.NewClient(paho.NewClientOptions().AddBroker(broker).SetClientID("vhc-e2e-sub"))
	if tok := sub.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatalf("subscriber connect: %v", tok.Error())
	}
	defer sub.Disconnect(100)
	sub.Subscribe("#", 1, func(_ paho.Client, m paho.Message) {
		if strings.HasPrefix(m.Topic(), "vhc-e2e/") || strings.Contains(m.Topic(), "/vhc_e2e/") {
			mu.Lock()
			got[m.Topic()] = string(m.Payload())
			mu.Unlock()
		}
	}).Wait()
	topic := func(k string) string {
		mu.Lock()
		defer mu.Unlock()
		return got[k]
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = serve(ctx, &cfg, slog.New(slog.DiscardHandler)); close(done) }()
	defer func() { cancel(); <-done }()

	const (
		state1  = "vhc-e2e/vhc_e2e/fake/output_1/state"
		select1 = "homeassistant/select/vhc_e2e/fake_output_1_source/config"
		cmd1    = "vhc-e2e/vhc_e2e/fake/output_1/source/set"
	)
	waitFor(t, "discovery", func() bool { return topic(select1) != "" && topic("vhc-e2e/vhc_e2e/fake/availability") == "online" })
	var sel struct{ Options []string }
	_ = json.Unmarshal([]byte(topic(select1)), &sel)
	if strings.Join(sel.Options, "|") != "Input 1|Apple TV" {
		t.Errorf("select options = %q", sel.Options)
	}
	if topic("homeassistant/select/vhc_e2e/fake_output_2_source/config") != "" {
		t.Error("read-only output got a select")
	}

	// HA picks an allowed option: the hub is routed and the push comes back.
	sub.Publish(cmd1, 1, false, "Apple TV").Wait()
	waitFor(t, "route applied", func() bool { return hub.Routing(0) == 2 && strings.Contains(topic(state1), `"option":"Apple TV"`) })

	// A disallowed input published by hand never reaches the hub.
	sub.Publish(cmd1, 1, false, "#2").Wait()
	time.Sleep(300 * time.Millisecond)
	if hub.Routing(0) != 2 {
		t.Errorf("forbidden route applied: output 1 <- input %d", hub.Routing(0)+1)
	}

	// Front panel routes output 1 to a source HA may not pick: the select
	// goes unknown, the sensor still shows the truth.
	hub.Route(0, 3)
	waitFor(t, "panel route", func() bool {
		s := topic(state1)
		return strings.Contains(s, `"input":4`) && strings.Contains(s, `"option":""`) && strings.Contains(s, `"allowed":false`)
	})

	sub.Unsubscribe("#").Wait()
	mu.Lock()
	defer mu.Unlock()
	for k := range got {
		sub.Publish(k, 1, true, []byte{}).Wait()
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRoutingSummary(t *testing.T) {
	cfg := &config.Config{Videohubs: []config.Hub{{Name: "s", Outputs: []config.OutputConfig{
		{Output: 1, Allowed: []int{1, 3}}, {Output: 2, AllowAll: true}, {Output: 3}, {Output: 4, Hidden: true},
	}}}}
	want := "# resolved routing permissions\n# s output 1: inputs 1, 3\n# s output 2: all inputs\n# s output 3: read-only\n# s output 4: hidden\n"
	if got := routingSummary(cfg); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
