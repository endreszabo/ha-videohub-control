// Package mqtt publishes Videohub output states to an MQTT broker using Home
// Assistant MQTT discovery, receives routing commands, and keeps working
// across broker outages.
package mqtt

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"

	"github.com/endreszabo/ha-videohub-control/internal/config"
	"github.com/endreszabo/ha-videohub-control/internal/store"
)

const (
	qos            = 1
	publishTimeout = 10 * time.Second
	commandTimeout = 15 * time.Second
	cleanupWindow  = 2 * time.Second
)

// Executor runs commands (control.Controller).
type Executor interface {
	Execute(ctx context.Context, hub, output, action, payload string) error
}

// Publisher owns the broker connection.
type Publisher struct {
	cfg      config.MQTTConfig
	topics   Topics
	store    *store.Store
	executor Executor
	version  string
	log      *slog.Logger
	client   paho.Client
	ctx      context.Context // for commands; set by Run

	connected   atomic.Bool
	cleanupOnce sync.Once
	republish   sync.Mutex

	// sent remembers discovery payloads already published, so discovery is
	// re-sent only when an output's entities change (e.g. an input was
	// renamed on the device). Cleared on reconnect.
	sentMu sync.Mutex
	sent   map[string][]byte
}

// New prepares a publisher; Run connects.
func New(cfg config.MQTTConfig, st *store.Store, ex Executor, version string, log *slog.Logger) (*Publisher, error) {
	p := &Publisher{
		cfg:      cfg,
		topics:   Topics{Base: cfg.BaseTopic, Node: cfg.NodeID, Prefix: cfg.DiscoveryPrefix},
		store:    st,
		executor: ex,
		version:  version,
		log:      log,
		ctx:      context.Background(),
		sent:     map[string][]byte{},
	}
	opts := paho.NewClientOptions().
		AddBroker(cfg.Broker).
		SetClientID(cfg.ClientID).
		SetUsername(cfg.Username).
		SetPassword(cfg.Password).
		SetCleanSession(true).
		SetOrderMatters(false).
		SetKeepAlive(cfg.Keepalive).
		SetConnectTimeout(cfg.ConnectTimeout).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(5*time.Second).
		SetMaxReconnectInterval(cfg.MaxReconnectInterval).
		SetWill(p.topics.Availability(), "offline", qos, true).
		SetOnConnectHandler(p.onConnect).
		SetConnectionLostHandler(func(_ paho.Client, err error) {
			p.connected.Store(false)
			p.log.Warn("lost connection to broker, reconnecting", "broker", cfg.Broker, "error", err)
		}).
		SetReconnectingHandler(func(_ paho.Client, _ *paho.ClientOptions) {
			p.log.Debug("reconnecting to broker", "broker", cfg.Broker)
		})
	tc, err := tlsConfig(cfg)
	if err != nil {
		return nil, err
	}
	if tc != nil {
		opts.SetTLSConfig(tc)
	}
	p.client = paho.NewClient(opts)
	return p, nil
}

func tlsConfig(cfg config.MQTTConfig) (*tls.Config, error) {
	u, err := url.Parse(cfg.Broker)
	if err != nil {
		return nil, fmt.Errorf("mqtt broker url: %w", err)
	}
	secure := map[string]bool{"ssl": true, "tls": true, "mqtts": true, "wss": true, "tcps": true}[u.Scheme]
	t := cfg.TLS
	if !secure && t.CAFile == "" && t.CertFile == "" && !t.InsecureSkipVerify {
		return nil, nil
	}
	tc := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         t.ServerName,
		InsecureSkipVerify: t.InsecureSkipVerify, //nolint:gosec // explicit opt-in
	}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("mqtt ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("mqtt ca_file %s: no certificates found", t.CAFile)
		}
		tc.RootCAs = pool
	}
	if t.CertFile != "" || t.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("mqtt client certificate: %w", err)
		}
		tc.Certificates = []tls.Certificate{cert}
	}
	return tc, nil
}

// Connected reports whether the broker connection is up.
func (p *Publisher) Connected() bool { return p.connected.Load() }

// Run connects (retrying in the background) and blocks until ctx is done.
func (p *Publisher) Run(ctx context.Context) error {
	p.ctx = ctx
	p.log.Info("connecting to broker", "broker", p.cfg.Broker, "client_id", p.cfg.ClientID)
	p.client.Connect()
	<-ctx.Done()
	if p.client.IsConnectionOpen() {
		p.client.Publish(p.topics.Availability(), qos, true, "offline").WaitTimeout(time.Second)
	}
	p.client.Disconnect(250)
	p.connected.Store(false)
	p.log.Info("disconnected from broker")
	return nil
}

func (p *Publisher) onConnect(c paho.Client) {
	p.connected.Store(true)
	p.log.Info("connected to broker", "broker", p.cfg.Broker)
	c.Subscribe(p.topics.HAStatus(), qos, func(_ paho.Client, m paho.Message) {
		if string(m.Payload()) == "online" {
			p.log.Info("home assistant (re)started, republishing discovery and states")
			go p.publishAll()
		}
	})
	c.Subscribe(p.topics.CommandWildcard(), qos, p.onCommand)
	p.publishAll()
}

func (p *Publisher) onCommand(_ paho.Client, m paho.Message) {
	// Never act on retained commands: a broker restart or a stray retained
	// message must not replay a routing change.
	if m.Retained() {
		p.log.Warn("ignoring retained command", "topic", m.Topic())
		return
	}
	hub, key, action, ok := p.topics.ParseCommand(m.Topic())
	if !ok {
		return
	}
	payload := string(m.Payload())
	go func() {
		ctx, cancel := context.WithTimeout(p.ctx, commandTimeout)
		defer cancel()
		if err := p.executor.Execute(ctx, hub, key, action, payload); err != nil {
			p.log.Warn("command rejected or failed", "videohub", hub, "output", key, "action", action, "payload", payload, "error", err)
			// Re-publish the actual state so HA reverts its UI.
			if o, ok := p.store.Output(hub, key); ok {
				p.publishOutputState(o)
			}
		}
	}()
}

// publishAll sends availability, discovery and every current state.
func (p *Publisher) publishAll() {
	p.republish.Lock()
	defer p.republish.Unlock()
	p.sentMu.Lock()
	p.sent = map[string][]byte{}
	p.sentMu.Unlock()
	p.publish(p.topics.Availability(), []byte("online"))
	for _, h := range p.store.Hubs() {
		p.PublishHub(h)
		for _, o := range h.ExposedOutputs {
			p.PublishOutput(o)
		}
	}
}

// PublishOutput publishes discovery (when new or changed) and state of an
// output.
func (p *Publisher) PublishOutput(o store.Output) {
	p.publishDiscovery(OutputDiscovery(p.topics, o, p.version))
	p.publishOutputState(o)
}

func (p *Publisher) publishOutputState(o store.Output) {
	p.publishJSON(p.topics.OutputState(o.Hub, o.Key()), o)
}

// PublishHub publishes a hub's availability, summary and discovery.
func (p *Publisher) PublishHub(h store.Hub) {
	if !h.Attempted {
		return
	}
	p.publishDiscovery(HubDiscovery(p.topics, h, p.version))
	avail := "offline"
	if h.Connected {
		avail = "online"
	}
	summary := h
	summary.ExposedOutputs = nil
	p.publishJSON(p.topics.HubState(h.Name), summary)
	p.publish(p.topics.HubAvailability(h.Name), []byte(avail))
	if p.connected.Load() && p.store.AllConnected() {
		p.cleanupOnce.Do(func() { go p.cleanupStale() })
	}
}

func (p *Publisher) publishDiscovery(msgs []Message) {
	if !p.connected.Load() {
		return
	}
	for _, m := range msgs {
		p.sentMu.Lock()
		same := bytes.Equal(p.sent[m.Topic], m.Payload)
		if !same {
			p.sent[m.Topic] = m.Payload
		}
		p.sentMu.Unlock()
		if !same {
			p.publish(m.Topic, m.Payload)
		}
	}
}

// cleanupStale deletes retained discovery configs of this node that are not
// produced any more (outputs removed, hidden or made read-only). It runs
// once, after every hub has been connected, so outputs are never deleted
// merely because their hub was unreachable at startup.
func (p *Publisher) cleanupStale() {
	want := map[string]bool{}
	for _, h := range p.store.Hubs() {
		for _, m := range HubDiscovery(p.topics, h, p.version) {
			want[m.Topic] = true
		}
		for _, o := range h.ExposedOutputs {
			for _, m := range OutputDiscovery(p.topics, o, p.version) {
				want[m.Topic] = true
			}
		}
	}
	var mu sync.Mutex
	var stale []string
	tok := p.client.Subscribe(p.topics.DiscoveryWildcard(), qos, func(_ paho.Client, m paho.Message) {
		if m.Retained() && len(m.Payload()) > 0 && !want[m.Topic()] {
			mu.Lock()
			stale = append(stale, m.Topic())
			mu.Unlock()
		}
	})
	if !tok.WaitTimeout(publishTimeout) || tok.Error() != nil {
		p.log.Warn("could not scan for stale discovery entries", "error", tok.Error())
		return
	}
	time.Sleep(cleanupWindow)
	p.client.Unsubscribe(p.topics.DiscoveryWildcard()).WaitTimeout(publishTimeout)
	mu.Lock()
	defer mu.Unlock()
	for _, topic := range slices.Compact(slices.Sorted(slices.Values(stale))) {
		p.log.Info("removing stale discovery entry", "topic", topic)
		p.publish(topic, nil)
	}
}

func (p *Publisher) publish(topic string, payload []byte) {
	if !p.connected.Load() {
		return // everything is republished on reconnect
	}
	tok := p.client.Publish(topic, qos, true, payload)
	go func() {
		if !tok.WaitTimeout(publishTimeout) {
			p.log.Warn("publish timed out", "topic", topic)
		} else if err := tok.Error(); err != nil {
			p.log.Warn("publish failed", "topic", topic, "error", err)
		}
	}()
}

func (p *Publisher) publishJSON(topic string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		p.log.Error("encoding payload", "topic", topic, "error", err)
		return
	}
	p.publish(topic, b)
}
