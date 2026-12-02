// Package metrics exposes Prometheus metrics about Videohubs, output routing,
// connections and commands.
package metrics

import (
	"errors"
	"net/http"
	"runtime"
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/endreszabo/ha-videohub-control/internal/control"
	"github.com/endreszabo/ha-videohub-control/internal/store"
	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

const namespace = "videohub_control"

var ackBuckets = []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5}

// Metrics holds all collectors in a private registry.
type Metrics struct {
	reg *prometheus.Registry

	connects    *prometheus.CounterVec
	disconnects *prometheus.CounterVec
	ackDuration *prometheus.HistogramVec
	commands    *prometheus.CounterVec
}

// New creates the metrics; hub and output gauges are read from st on scrape.
func New(version string, st *store.Store, mqttConnected func() bool) *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry()}
	m.reg.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Namespace: namespace, Name: "build_info", Help: "Build information; always 1.",
			ConstLabels: prometheus.Labels{"version": version, "goversion": runtime.Version()}}, func() float64 { return 1 }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Namespace: namespace, Name: "mqtt_connected", Help: "1 while the MQTT broker connection is up."},
			func() float64 { return b2f(mqttConnected()) }),
		&stateCollector{st: st},
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	m.connects = counterVec(m.reg, "connects_total", "Successful connections (prelude received).", "videohub")
	m.disconnects = counterVec(m.reg, "disconnects_total", "Established connections that were lost.", "videohub")
	m.ackDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: namespace, Name: "command_reply_seconds",
		Help: "Time from sending a routing command to its ACK/NAK.", Buckets: ackBuckets}, []string{"videohub", "reply"})
	m.reg.MustRegister(m.ackDuration)
	m.commands = counterVec(m.reg, "commands_total", "Commands from Home Assistant by action and result (ok, refused, nak, error).", "videohub", "action", "result")
	return m
}

// Handler serves the registry.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{Registry: m.reg})
}

// ObserveSession records a connection event or command reply
// (videohub.Session.OnReport).
func (m *Metrics) ObserveSession(r videohub.Report) {
	switch r.Event {
	case videohub.EventConnected:
		m.connects.WithLabelValues(r.Hub).Inc()
	case videohub.EventDisconnected:
		m.disconnects.WithLabelValues(r.Hub).Inc()
	case videohub.EventCommand:
		reply := "ack"
		if r.Err != nil {
			reply = "nak"
		}
		m.ackDuration.WithLabelValues(r.Hub, reply).Observe(r.Latency.Seconds())
	}
}

// ObserveCommand records a command result (control.Controller.OnResult).
func (m *Metrics) ObserveCommand(hub, action string, err error) {
	result := "ok"
	switch {
	case errors.Is(err, control.ErrForbidden), errors.Is(err, control.ErrBadPayload), errors.Is(err, control.ErrUnknownOutput):
		result = "refused"
	case errors.Is(err, videohub.ErrNAK):
		result = "nak"
	case err != nil:
		result = "error"
	}
	m.commands.WithLabelValues(hub, action, result).Inc()
}

var (
	descHubUp     = prometheus.NewDesc(namespace+"_hub_connected", "1 while the Videohub connection is established.", []string{"videohub"}, nil)
	descLastConn  = prometheus.NewDesc(namespace+"_hub_last_connected_timestamp_seconds", "Unix time the current or last connection was established.", []string{"videohub"}, nil)
	descHubInfo   = prometheus.NewDesc(namespace+"_hub_info", "Device information; always 1.", []string{"videohub", "model", "unique_id", "protocol_version"}, nil)
	descInputs    = prometheus.NewDesc(namespace+"_hub_video_inputs", "Number of video inputs.", []string{"videohub"}, nil)
	descOutputs   = prometheus.NewDesc(namespace+"_hub_video_outputs", "Number of video outputs.", []string{"videohub"}, nil)
	descRoute     = prometheus.NewDesc(namespace+"_output_input", "1-based input currently routed to the output.", []string{"videohub", "output", "label"}, nil)
	descAllowed   = prometheus.NewDesc(namespace+"_output_route_allowed", "1 if the current input is among the output's allowed sources.", []string{"videohub", "output", "label"}, nil)
	descRoutable  = prometheus.NewDesc(namespace+"_output_routable", "1 if Home Assistant may route the output.", []string{"videohub", "output", "label"}, nil)
	descOutLocked = prometheus.NewDesc(namespace+"_output_lock", "Output lock state (1 for the current state).", []string{"videohub", "output", "label", "lock"}, nil)
)

type stateCollector struct{ st *store.Store }

func (c *stateCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{descHubUp, descLastConn, descHubInfo, descInputs, descOutputs, descRoute, descAllowed, descRoutable, descOutLocked} {
		ch <- d
	}
}

func (c *stateCollector) Collect(ch chan<- prometheus.Metric) {
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	for _, h := range c.st.Hubs() {
		if !h.Attempted {
			continue
		}
		gauge(descHubUp, b2f(h.Connected), h.Name)
		if h.LastConnected.IsZero() {
			continue
		}
		gauge(descLastConn, float64(h.LastConnected.UnixMilli())/1e3, h.Name)
		gauge(descHubInfo, 1, h.Name, h.Model, h.UniqueID, h.ProtocolVersion)
		gauge(descInputs, float64(h.Inputs), h.Name)
		gauge(descOutputs, float64(h.Outputs), h.Name)
		for _, o := range h.ExposedOutputs {
			l := []string{h.Name, strconv.Itoa(o.Number), o.Label}
			if o.Input > 0 {
				gauge(descRoute, float64(o.Input), l...)
			}
			gauge(descRoutable, b2f(o.CanRoute), l...)
			if o.CanRoute {
				gauge(descAllowed, b2f(o.Allowed), l...)
			}
			gauge(descOutLocked, 1, append(l, o.Lock)...)
		}
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func counterVec(reg *prometheus.Registry, name, help string, labels ...string) *prometheus.CounterVec {
	v := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: namespace, Name: name, Help: help}, labels)
	reg.MustRegister(v)
	return v
}
