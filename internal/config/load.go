package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/caarlos0/env/v11"
	"github.com/goccy/go-yaml"
)

// Load builds the effective configuration: built-in defaults, then the YAML
// file at path (if not empty), then VHC_* environment variables. Hub
// settings are merged with the defaults block, secret files are read, source
// lists are resolved and the result is validated.
func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading config: %w", err)
		}
		if err := yaml.UnmarshalWithOptions(raw, &cfg, yaml.Strict()); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", path, err)
		}
	}
	if err := env.ParseWithOptions(&cfg, env.Options{Prefix: EnvPrefix}); err != nil {
		return nil, fmt.Errorf("parsing environment: %w", err)
	}
	if err := cfg.finalize(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) finalize() error {
	var errs []error
	if c.MQTT.PasswordFile != "" {
		b, err := os.ReadFile(c.MQTT.PasswordFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("mqtt.password_file: %w", err))
		} else {
			c.MQTT.Password = strings.TrimRight(string(b), "\r\n")
		}
	}
	if c.MQTT.ClientID == "" {
		c.MQTT.ClientID = "videohub-control-" + c.MQTT.NodeID
	}
	for i := range c.Videohubs {
		h := &c.Videohubs[i]
		h.HubSettings = mergeSettings(h.HubSettings, c.Defaults)
		for j := range h.Outputs {
			o := &h.Outputs[j]
			var err error
			if o.Allowed, o.AllowAll, err = o.Sources.resolve(h.SourceGroups, false); err != nil {
				errs = append(errs, fmt.Errorf("videohub %q: output %d: sources: %w", h.Name, o.Output, err))
			}
		}
	}
	return errors.Join(errs...)
}

func mergeSettings(s, def HubSettings) HubSettings {
	if s.Port == 0 {
		s.Port = def.Port
	}
	if s.Timeout == 0 {
		s.Timeout = def.Timeout
	}
	if s.PingInterval == 0 {
		s.PingInterval = def.PingInterval
	}
	if s.MaxReconnectInterval == 0 {
		s.MaxReconnectInterval = def.MaxReconnectInterval
	}
	if s.Expose == "" {
		s.Expose = def.Expose
	}
	if s.LockAware == nil {
		s.LockAware = def.LockAware
	}
	return s
}

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// Validate checks the finalized configuration for consistency.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if c.Log.Format != "zorp" && c.Log.Format != "json" {
		add("log.format must be zorp or json, got %q", c.Log.Format)
	}
	if c.MQTT.Broker == "" {
		add("mqtt.broker is required")
	}
	if !idRe.MatchString(c.MQTT.NodeID) {
		add("mqtt.node_id %q must match %s", c.MQTT.NodeID, idRe)
	}
	if len(c.Videohubs) == 0 {
		add("no videohubs configured")
	}
	names := map[string]bool{}
	for i, h := range c.Videohubs {
		if !idRe.MatchString(h.Name) {
			add("videohubs[%d]: name %q must match %s", i, h.Name, idRe)
		} else if names[h.Name] {
			add("videohubs[%d]: duplicate name %q", i, h.Name)
		}
		names[h.Name] = true
		where := fmt.Sprintf("videohub %q", h.Name)
		if h.Host == "" {
			add("%s: host is required", where)
		} else if strings.ContainsAny(h.Host, "[]/") {
			add("%s: host %q must be a bare address or name (no brackets, no URL)", where, h.Host)
		}
		if h.Port < 1 || h.Port > 65535 {
			add("%s: port %d out of range", where, h.Port)
		}
		if h.Timeout <= 0 {
			add("%s: timeout must be positive", where)
		}
		if h.PingInterval <= 0 {
			add("%s: ping_interval must be positive", where)
		}
		if h.MaxReconnectInterval <= 0 {
			add("%s: max_reconnect_interval must be positive", where)
		}
		if h.Expose != "all" && h.Expose != "listed" {
			add("%s: expose must be all or listed, got %q", where, h.Expose)
		}
		for _, g := range slices.Sorted(maps.Keys(h.SourceGroups)) {
			if !idRe.MatchString(g) {
				add("%s: source group name %q must match %s", where, g, idRe)
			}
		}
		inputs := map[int]bool{}
		for j, in := range h.Inputs {
			if in.Input < 1 {
				add("%s: inputs[%d]: input must be >= 1 (numbers are 1-based)", where, j)
			} else if inputs[in.Input] {
				add("%s: duplicate input %d", where, in.Input)
			}
			inputs[in.Input] = true
		}
		outputs := map[int]bool{}
		for j, o := range h.Outputs {
			if o.Output < 1 {
				add("%s: outputs[%d]: output must be >= 1 (numbers are 1-based)", where, j)
			} else if outputs[o.Output] {
				add("%s: duplicate output %d", where, o.Output)
			}
			outputs[o.Output] = true
			if o.Hidden && len(o.Sources) > 0 {
				add("%s: output %d: hidden outputs cannot have sources", where, o.Output)
			}
		}
	}
	return errors.Join(errs...)
}

// Routable reports whether Home Assistant may route this output.
func (o OutputConfig) Routable() bool { return o.AllowAll || len(o.Allowed) > 0 }

// OutputConfig returns the configuration entry for a 1-based output number.
func (h Hub) OutputConfig(n int) (OutputConfig, bool) {
	for _, o := range h.Outputs {
		if o.Output == n {
			return o, true
		}
	}
	return OutputConfig{}, false
}

// InputLabel returns the configured label of a 1-based input, if any.
func (h Hub) InputLabel(n int) string {
	for _, in := range h.Inputs {
		if in.Input == n {
			return in.Label
		}
	}
	return ""
}

// Redacted returns the configuration as YAML with secrets masked.
func (c *Config) Redacted() string {
	cp := *c
	if cp.MQTT.Password != "" {
		cp.MQTT.Password = "***"
	}
	out, err := yaml.Marshal(cp)
	if err != nil {
		return err.Error()
	}
	return string(out)
}
