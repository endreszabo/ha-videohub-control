// Package config defines the configuration tree. Every field carries both a
// yaml tag and an env tag so that one struct is filled from a YAML file first
// and then overlaid by VHC_* environment variables (caarlos0/env).
package config

import "time"

// EnvPrefix is prepended to every environment variable name.
const EnvPrefix = "VHC_"

type Config struct {
	Log       LogConfig    `yaml:"log" envPrefix:"LOG_"`
	Health    HealthConfig `yaml:"health" envPrefix:"HEALTH_"`
	MQTT      MQTTConfig   `yaml:"mqtt" envPrefix:"MQTT_"`
	Defaults  HubSettings  `yaml:"defaults" envPrefix:"DEFAULTS_"`
	Videohubs []Hub        `yaml:"videohubs" envPrefix:"VIDEOHUBS"`
}

type LogConfig struct {
	// Format is "zorp" (default) or "json".
	Format string `yaml:"format" env:"FORMAT"`
	Level  string `yaml:"level" env:"LEVEL"`
}

type HealthConfig struct {
	Listen string `yaml:"listen" env:"LISTEN"`
	// RequireMQTT makes /healthz fail while the broker connection is down.
	RequireMQTT bool `yaml:"require_mqtt" env:"REQUIRE_MQTT"`
	// Metrics serves Prometheus metrics on /metrics of the same listener.
	Metrics bool `yaml:"metrics" env:"METRICS"`
}

type MQTTConfig struct {
	// Broker URL, e.g. tcp://[2001:db8::10]:1883, ssl://broker.lan:8883, ws://…
	Broker               string        `yaml:"broker" env:"BROKER"`
	Username             string        `yaml:"username" env:"USERNAME"`
	Password             string        `yaml:"password" env:"PASSWORD"`
	PasswordFile         string        `yaml:"password_file" env:"PASSWORD_FILE"`
	ClientID             string        `yaml:"client_id" env:"CLIENT_ID"`
	BaseTopic            string        `yaml:"base_topic" env:"BASE_TOPIC"`
	DiscoveryPrefix      string        `yaml:"discovery_prefix" env:"DISCOVERY_PREFIX"`
	NodeID               string        `yaml:"node_id" env:"NODE_ID"`
	Keepalive            time.Duration `yaml:"keepalive" env:"KEEPALIVE"`
	ConnectTimeout       time.Duration `yaml:"connect_timeout" env:"CONNECT_TIMEOUT"`
	MaxReconnectInterval time.Duration `yaml:"max_reconnect_interval" env:"MAX_RECONNECT_INTERVAL"`
	TLS                  TLSConfig     `yaml:"tls" envPrefix:"TLS_"`
}

type TLSConfig struct {
	CAFile             string `yaml:"ca_file" env:"CA_FILE"`
	CertFile           string `yaml:"cert_file" env:"CERT_FILE"`
	KeyFile            string `yaml:"key_file" env:"KEY_FILE"`
	InsecureSkipVerify bool   `yaml:"insecure_skip_verify" env:"INSECURE_SKIP_VERIFY"`
	ServerName         string `yaml:"server_name" env:"SERVER_NAME"`
}

// HubSettings are per-Videohub knobs; the top level "defaults" block uses the
// same type and fills in whatever a hub leaves unset.
type HubSettings struct {
	// Port is the Videohub Ethernet Protocol TCP port (9990).
	Port int `yaml:"port" env:"PORT"`
	// Timeout bounds connecting and waiting for a command's ACK/NAK.
	Timeout time.Duration `yaml:"timeout" env:"TIMEOUT"`
	// PingInterval is how often an idle connection is checked with PING.
	PingInterval time.Duration `yaml:"ping_interval" env:"PING_INTERVAL"`
	// MaxReconnectInterval caps the exponential reconnect backoff.
	MaxReconnectInterval time.Duration `yaml:"max_reconnect_interval" env:"MAX_RECONNECT_INTERVAL"`
	// Expose is "listed" (only outputs under outputs:) or "all" (every
	// output gets a read-only current source sensor).
	Expose string `yaml:"expose" env:"EXPOSE"`
	// LockAware makes an output's source select unavailable while another
	// client holds the output lock.
	LockAware *bool `yaml:"lock_aware" env:"LOCK_AWARE"`
}

type Hub struct {
	// Name is used in entity IDs and topics: [a-z0-9_-].
	Name string `yaml:"name" env:"NAME"`
	// Host is an IPv6/IPv4 literal or a DNS name.
	Host        string `yaml:"host" env:"HOST"`
	HubSettings `yaml:",inline"`
	// SourceGroups are named input sets that outputs refer to as "@name".
	// YAML only.
	SourceGroups map[string]SourceList `yaml:"source_groups"`
	Inputs       []InputConfig         `yaml:"inputs" envPrefix:"INPUTS"`
	Outputs      []OutputConfig        `yaml:"outputs" envPrefix:"OUTPUTS"`
}

// InputConfig overrides how an input is shown in Home Assistant.
type InputConfig struct {
	// Input is the 1-based input number, as on the front panel.
	Input int    `yaml:"input" env:"INPUT"`
	Label string `yaml:"label" env:"LABEL"`
}

// OutputConfig customizes one output. An entry is needed to label an output,
// hide it, or allow routing it from Home Assistant.
type OutputConfig struct {
	// Output is the 1-based output number, as on the front panel.
	Output int    `yaml:"output" env:"OUTPUT"`
	Label  string `yaml:"label" env:"LABEL"`
	// Sources lists the inputs Home Assistant may route to this output:
	// numbers, "a-b" ranges, "@group" references, or "all". Without it the
	// output is read-only.
	Sources SourceList `yaml:"sources" env:"SOURCES"`
	// Hidden suppresses all entities for the output.
	Hidden bool `yaml:"hidden" env:"HIDDEN"`

	// AllowAll and Allowed are Sources resolved by Load (1-based, sorted).
	AllowAll bool  `yaml:"-"`
	Allowed  []int `yaml:"-"`
}

// Default returns the built-in defaults, applied before the YAML file and the
// environment. The health port differs from mikrotik-presence-sensor (8080)
// and mikrotik-port-control (8081) so all can share host networking.
func Default() Config {
	return Config{
		Log:    LogConfig{Format: "zorp", Level: "info"},
		Health: HealthConfig{Listen: "[::]:8082", RequireMQTT: true, Metrics: true},
		MQTT: MQTTConfig{
			Broker:               "tcp://[::1]:1883",
			BaseTopic:            "videohub-control",
			DiscoveryPrefix:      "homeassistant",
			NodeID:               "videohub_control",
			Keepalive:            30 * time.Second,
			ConnectTimeout:       10 * time.Second,
			MaxReconnectInterval: time.Minute,
		},
		Defaults: HubSettings{
			Port:                 9990,
			Timeout:              5 * time.Second,
			PingInterval:         30 * time.Second,
			MaxReconnectInterval: 30 * time.Second,
			Expose:               "listed",
			LockAware:            ptr(true),
		},
	}
}

func ptr[T any](v T) *T { return &v }
