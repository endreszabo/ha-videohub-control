package videohub_test

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/endreszabo/ha-videohub-control/internal/videohub"
	"github.com/endreszabo/ha-videohub-control/internal/videohub/vhtest"
)

// prelude as sent by a Smart Videohub 12x12 (trimmed), with CRLF endings in
// one block and the monitoring/serial blocks that must be ignored.
const prelude = "PROTOCOL PREAMBLE:\nVersion: 2.8\n\n" +
	"VIDEOHUB DEVICE:\nDevice present: true\nModel name: Blackmagic Smart Videohub 12x12\n" +
	"Friendly name: Studio\nUnique ID: 7C2E0D0A1B2C\nVideo inputs: 4\nVideo processing units: 0\n" +
	"Video outputs: 3\nVideo monitoring outputs: 0\nSerial ports: 0\n\n" +
	"INPUT LABELS:\r\n0 Camera 1\r\n1 Camera 2\r\n2 Apple TV\r\n3 \r\n\r\n" +
	"OUTPUT LABELS:\n0 Living room\n1 Office\n2 Output 3\n\n" +
	"VIDEO OUTPUT LOCKS:\n0 U\n1 L\n2 O\n\n" +
	"VIDEO OUTPUT ROUTING:\n0 2\n1 0\n2 3\n\n" +
	"SERIAL PORT ROUTING:\n\n" +
	"CONFIGURATION:\nTake Mode: true\n\n" +
	"END PRELUDE:\n\n"

func TestParsePrelude(t *testing.T) {
	r := bufio.NewReader(strings.NewReader(prelude + "ACK\n\n"))
	var st videohub.State
	var headers []string
	for {
		b, err := videohub.ReadBlock(r)
		if err != nil {
			break
		}
		headers = append(headers, b.Header)
		if _, err := st.Apply(b); err != nil {
			t.Fatalf("%s: %v", b.Header, err)
		}
	}
	if headers[len(headers)-1] != "ACK" || headers[len(headers)-2] != videohub.HeaderEndPrelude {
		t.Errorf("headers = %v", headers)
	}
	if st.Model != "Blackmagic Smart Videohub 12x12" || st.ProtocolVersion != "2.8" || st.UniqueID != "7C2E0D0A1B2C" || st.Present != "true" {
		t.Errorf("device = %+v", st)
	}
	if want := []string{"Camera 1", "Camera 2", "Apple TV", ""}; !slices.Equal(st.InputLabels, want) {
		t.Errorf("inputs = %q", st.InputLabels)
	}
	if !slices.Equal(st.Routing, []int{2, 0, 3}) {
		t.Errorf("routing = %v", st.Routing)
	}
	if !slices.Equal(st.Locks, []string{videohub.LockUnlocked, videohub.LockLocked, videohub.LockOwned}) {
		t.Errorf("locks = %v", st.Locks)
	}

	// A pushed change reports changed only when something differs.
	if ch, _ := st.Apply(videohub.RouteCommand(0, 2)); ch {
		t.Error("same route reported as change")
	}
	if ch, _ := st.Apply(videohub.RouteCommand(0, 1)); !ch || st.Routing[0] != 1 {
		t.Error("route change not applied")
	}
	if _, err := st.Apply(videohub.RouteCommand(7, 1)); err == nil {
		t.Error("out-of-range output accepted")
	}
	if _, err := st.Apply(videohub.RouteCommand(0, 9)); err == nil {
		t.Error("out-of-range input accepted")
	}
}

func TestBlockString(t *testing.T) {
	if s := videohub.RouteCommand(3, 5).String(); s != "VIDEO OUTPUT ROUTING:\n3 5\n\n" {
		t.Errorf("%q", s)
	}
	if s := (videohub.Block{Header: videohub.HeaderPing}).String(); s != "PING:\n\n" {
		t.Errorf("%q", s)
	}
}

type sink struct {
	mu     sync.Mutex
	states []videohub.State
	fails  []error
	update chan struct{}
}

func newSink() *sink { return &sink{update: make(chan struct{}, 100)} }

func (s *sink) Update(_ string, st videohub.State) {
	s.mu.Lock()
	s.states = append(s.states, st)
	s.mu.Unlock()
	s.update <- struct{}{}
}

func (s *sink) Failed(_ string, err error) {
	s.mu.Lock()
	s.fails = append(s.fails, err)
	s.mu.Unlock()
	s.update <- struct{}{}
}

func (s *sink) last() videohub.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.states[len(s.states)-1]
}

// waitFor waits until cond holds after some sink callback.
func (s *sink) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		s.mu.Lock()
		ok := cond()
		s.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-s.update:
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func start(t *testing.T, srv *vhtest.Server, opts videohub.Options) (*videohub.Session, *sink) {
	t.Helper()
	opts.Host, opts.Port = srv.Host(), srv.Port()
	if opts.Timeout == 0 {
		opts.Timeout = time.Second
	}
	if opts.PingInterval == 0 {
		opts.PingInterval = time.Minute
	}
	opts.MaxBackoff = 100 * time.Millisecond
	sk := newSink()
	s := videohub.New("hub", opts, sk, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	sk.waitFor(t, "prelude", func() bool { return len(sk.states) > 0 })
	return s, sk
}

func TestSession(t *testing.T) {
	srv, err := vhtest.New(4, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	s, sk := start(t, srv, videohub.Options{})
	if st := sk.last(); st.Model != "Fake Videohub" || !slices.Equal(st.Routing, []int{0, 1, 2}) {
		t.Fatalf("initial state %+v", st)
	}

	// Routing from us: ACK, then the pushed change reaches the sink.
	if err := s.SetRoute(t.Context(), 2, 3); err != nil {
		t.Fatal(err)
	}
	sk.waitFor(t, "routed push", func() bool { return sk.states[len(sk.states)-1].Routing[2] == 3 })

	// Front panel change and label rename are pushed.
	srv.Route(0, 1)
	sk.waitFor(t, "panel push", func() bool { return sk.states[len(sk.states)-1].Routing[0] == 1 })
	srv.SetInputLabel(1, "Camera B")
	sk.waitFor(t, "label push", func() bool { return sk.states[len(sk.states)-1].InputLabels[1] == "Camera B" })

	// Locked by another client: NAK.
	srv.Lock(1, true)
	sk.waitFor(t, "lock push", func() bool { return sk.states[len(sk.states)-1].Locks[1] == videohub.LockLocked })
	if err := s.SetRoute(t.Context(), 1, 0); !errors.Is(err, videohub.ErrNAK) {
		t.Errorf("locked route err = %v, want NAK", err)
	}

	// Dropped connection: Failed, then reconnect and a fresh prelude.
	n := len(sk.states)
	srv.DropClients()
	sk.waitFor(t, "failure", func() bool { return len(sk.fails) > 0 })
	sk.waitFor(t, "reconnect", func() bool { return len(sk.states) > n })
	if st := sk.last(); st.Routing[0] != 1 || st.InputLabels[1] != "Camera B" {
		t.Errorf("state after reconnect %+v", st)
	}
}

func TestPingTimeout(t *testing.T) {
	srv, err := vhtest.New(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.IgnorePings = true
	_, sk := start(t, srv, videohub.Options{PingInterval: 50 * time.Millisecond, Timeout: 200 * time.Millisecond})
	sk.waitFor(t, "ping timeout", func() bool {
		return len(sk.fails) > 0 && strings.Contains(sk.fails[0].Error(), "no reply to ping")
	})
}

func TestNotConnected(t *testing.T) {
	s := videohub.New("hub", videohub.Options{Host: "127.0.0.1", Port: 1}, newSink(), slog.New(slog.DiscardHandler))
	if err := s.SetRoute(t.Context(), 0, 0); !errors.Is(err, videohub.ErrNotConnected) {
		t.Errorf("err = %v", err)
	}
}

func TestReadPrelude(t *testing.T) {
	srv, err := vhtest.New(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	raw, st, err := videohub.ReadPrelude(t.Context(), videohub.Options{Host: srv.Host(), Port: srv.Port(), Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(raw, "PROTOCOL PREAMBLE:") || !strings.HasSuffix(raw, "END PRELUDE:\n\n") || len(st.OutputLabels) != 2 {
		t.Errorf("raw=%q st=%+v", raw, st)
	}
	if len(srv.Commands()) != 0 {
		t.Error("probe sent commands")
	}
}

// records collects log records for assertions.
type records struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (r *records) Enabled(context.Context, slog.Level) bool { return true }
func (r *records) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recs = append(r.recs, rec)
	return nil
}
func (r *records) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *records) WithGroup(string) slog.Handler      { return r }

func (r *records) count(level slog.Level, msg string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, rec := range r.recs {
		if rec.Level == level && rec.Message == msg {
			n++
		}
	}
	return n
}

func TestOutageLoggedOnce(t *testing.T) {
	srv, err := vhtest.New(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	host, port := srv.Host(), srv.Port()
	srv.Close() // nothing listens: every attempt fails
	rec := &records{}
	sk := newSink()
	s := videohub.New("hub", videohub.Options{Host: host, Port: port, Timeout: time.Second, PingInterval: time.Minute, MaxBackoff: 20 * time.Millisecond}, sk, slog.New(rec))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx); close(done) }()
	sk.waitFor(t, "several failures", func() bool { return len(sk.fails) >= 4 })
	cancel()
	<-done
	if n := rec.count(slog.LevelWarn, "videohub unreachable, retrying in the background"); n != 1 {
		t.Errorf("outage reported %d times at warn, want once", n)
	}
	if n := rec.count(slog.LevelDebug, "connection attempt failed"); n < 3 {
		t.Errorf("retries logged %d times at debug, want every one", n)
	}
	if n := rec.count(slog.LevelDebug, "connecting"); n < 4 {
		t.Errorf("connection attempts logged %d times at debug", n)
	}
}

func TestConnectionLostLoggedOnce(t *testing.T) {
	srv, err := vhtest.New(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	rec := &records{}
	sk := newSink()
	s := videohub.New("hub", videohub.Options{Host: srv.Host(), Port: srv.Port(), Timeout: time.Second, PingInterval: time.Minute, MaxBackoff: 20 * time.Millisecond}, sk, slog.New(rec))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	sk.waitFor(t, "connect", func() bool { return len(sk.states) > 0 })
	srv.Close()
	sk.waitFor(t, "several failures", func() bool { return len(sk.fails) >= 4 })
	if n := rec.count(slog.LevelWarn, "connection lost, reconnecting in the background"); n != 1 {
		t.Errorf("connection loss reported %d times, want once", n)
	}
	if n := rec.count(slog.LevelWarn, "videohub unreachable, retrying in the background"); n != 0 {
		t.Errorf("failed reconnects reported at warn %d times", n)
	}
}
