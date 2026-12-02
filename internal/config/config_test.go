package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const example = `
mqtt:
  broker: tcp://[::1]:1883
  password: secret
defaults:
  timeout: 3s
videohubs:
  - name: studio
    host: 2001:db8::20
    ping_interval: 10s
    source_groups:
      cameras: ["1-4"]
      players: [10, 11]
    inputs:
      - {input: 10, label: Apple TV}
    outputs:
      - output: 1
        label: Living room TV
        sources: ["@cameras", "@players", 7, 3]
      - {output: 2, sources: all}
      - {output: 5}
      - {output: 6, hidden: true}
`

func TestLoad(t *testing.T) {
	cfg, err := Load(write(t, example))
	if err != nil {
		t.Fatal(err)
	}
	h := cfg.Videohubs[0]
	if h.Port != 9990 || h.Timeout != 3*time.Second || h.PingInterval != 10*time.Second ||
		h.Expose != "listed" || h.LockAware == nil || !*h.LockAware {
		t.Errorf("settings not merged: %+v", h.HubSettings)
	}
	o1, _ := h.OutputConfig(1)
	if want := []int{1, 2, 3, 4, 7, 10, 11}; !slices.Equal(o1.Allowed, want) || o1.AllowAll {
		t.Errorf("output 1 allowed = %v, want %v", o1.Allowed, want)
	}
	if o2, _ := h.OutputConfig(2); !o2.AllowAll || !o2.Routable() {
		t.Errorf("output 2 = %+v", o2)
	}
	if o5, _ := h.OutputConfig(5); o5.Routable() {
		t.Errorf("output 5 must be read-only: %+v", o5)
	}
	if h.InputLabel(10) != "Apple TV" || h.InputLabel(1) != "" {
		t.Error("input labels")
	}
	if cfg.MQTT.ClientID != "videohub-control-videohub_control" {
		t.Errorf("client id %q", cfg.MQTT.ClientID)
	}
	red := cfg.Redacted()
	if strings.Contains(red, "secret") || !strings.Contains(red, "***") {
		t.Errorf("password not masked:\n%s", red)
	}
}

func TestEnvOverlay(t *testing.T) {
	t.Setenv("VHC_VIDEOHUBS_0_OUTPUTS_0_SOURCES", "5-6, 9")
	t.Setenv("VHC_DEFAULTS_LOCK_AWARE", "false")
	t.Setenv("VHC_MQTT_BROKER", "ssl://broker:8883")
	cfg, err := Load(write(t, example))
	if err != nil {
		t.Fatal(err)
	}
	h := cfg.Videohubs[0]
	if o1, _ := h.OutputConfig(1); !slices.Equal(o1.Allowed, []int{5, 6, 9}) {
		t.Errorf("env sources = %v", o1.Allowed)
	}
	if *h.LockAware || cfg.MQTT.Broker != "ssl://broker:8883" {
		t.Errorf("env overlay not applied: %+v %s", h.HubSettings, cfg.MQTT.Broker)
	}
}

func TestEnvOnly(t *testing.T) {
	t.Setenv("VHC_VIDEOHUBS_0_NAME", "hub")
	t.Setenv("VHC_VIDEOHUBS_0_HOST", "10.0.0.5")
	t.Setenv("VHC_VIDEOHUBS_0_OUTPUTS_0_OUTPUT", "3")
	t.Setenv("VHC_VIDEOHUBS_0_OUTPUTS_0_SOURCES", "all")
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if o, ok := cfg.Videohubs[0].OutputConfig(3); !ok || !o.AllowAll {
		t.Errorf("output = %+v", o)
	}
}

func TestInvalid(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"unknown key":   {"videohubs: [{name: a, host: h, bogus: 1}]", "bogus"},
		"no hubs":       {"log: {level: info}", "no videohubs"},
		"bad name":      {"videohubs: [{name: A B, host: h}]", "must match"},
		"bracket host":  {"videohubs: [{name: a, host: '[::1]'}]", "bare address"},
		"zero output":   {"videohubs: [{name: a, host: h, outputs: [{output: 0}]}]", "1-based"},
		"dup output":    {"videohubs: [{name: a, host: h, outputs: [{output: 1}, {output: 1}]}]", "duplicate output 1"},
		"bad range":     {"videohubs: [{name: a, host: h, outputs: [{output: 1, sources: ['4-2']}]}]", `"4-2"`},
		"zero input":    {"videohubs: [{name: a, host: h, outputs: [{output: 1, sources: [0]}]}]", `"0"`},
		"unknown group": {"videohubs: [{name: a, host: h, outputs: [{output: 1, sources: ['@x']}]}]", "unknown source group"},
		"all mixed":     {"videohubs: [{name: a, host: h, outputs: [{output: 1, sources: [all, 2]}]}]", "only source"},
		"nested group":  {"videohubs: [{name: a, host: h, source_groups: {x: ['@y'], y: [1]}, outputs: [{output: 1, sources: ['@x']}]}]", "other groups"},
		"hidden routed": {"videohubs: [{name: a, host: h, outputs: [{output: 1, hidden: true, sources: all}]}]", "hidden"},
		"bad expose":    {"videohubs: [{name: a, host: h, expose: some}]", "expose"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(write(t, tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}
