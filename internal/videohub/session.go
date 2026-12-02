package videohub

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/endreszabo/zorplogger/session"
)

var (
	ErrNAK          = errors.New("refused by the videohub (NAK)")
	ErrNotConnected = errors.New("videohub not connected")
)

// Options configures a Session.
type Options struct {
	Host string
	Port int
	// Timeout bounds connecting, receiving the prelude and every ACK/NAK.
	Timeout      time.Duration
	PingInterval time.Duration
	MaxBackoff   time.Duration
}

func (o Options) addr() string { return net.JoinHostPort(o.Host, strconv.Itoa(o.Port)) }

// Sink receives the device state.
type Sink interface {
	// Update is called with the full state after the prelude and after
	// every pushed change.
	Update(name string, st State)
	// Failed is called when a connection attempt fails or a connection drops.
	Failed(name string, err error)
}

// Events reported to OnReport listeners.
const (
	EventConnected    = "connected"
	EventDisconnected = "disconnected"
	EventCommand      = "command"
)

// Report describes a connection event or a completed command, for metrics.
type Report struct {
	Hub     string
	Event   string
	Err     error
	Latency time.Duration // EventCommand: time to ACK/NAK
}

type command struct {
	block Block
	ping  bool
	done  chan error
	sent  time.Time
}

// Session keeps one connection to a Videohub alive.
type Session struct {
	name string
	opts Options
	sink Sink
	log  *slog.Logger
	cmds chan *command

	connected atomic.Bool
	mu        sync.Mutex
	onReport  []func(Report)
}

// New creates a session; Run connects.
func New(name string, opts Options, sink Sink, log *slog.Logger) *Session {
	return &Session{name: name, opts: opts, sink: sink, log: log.With("videohub", name), cmds: make(chan *command)}
}

// OnReport registers a callback for connection events and command results.
func (s *Session) OnReport(f func(Report)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onReport = append(s.onReport, f)
}

func (s *Session) report(r Report) {
	r.Hub = s.name
	s.mu.Lock()
	reporters := slices.Clone(s.onReport)
	s.mu.Unlock()
	for _, f := range reporters {
		f(r)
	}
}

// Connected reports whether the prelude has been received on the current
// connection.
func (s *Session) Connected() bool { return s.connected.Load() }

// SetRoute routes input to output (both 0-based) and waits for the ACK. The
// resulting routing change arrives as a push and reaches the sink.
func (s *Session) SetRoute(ctx context.Context, output, input int) error {
	if !s.connected.Load() {
		return ErrNotConnected
	}
	c := &command{block: RouteCommand(output, input), done: make(chan error, 1)}
	select {
	case s.cmds <- c:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-c.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run connects and reconnects with exponential backoff until ctx is done.
func (s *Session) Run(ctx context.Context) error {
	failures := 0
	for {
		cctx := session.NewContext(ctx)
		established, err := s.serve(cctx)
		s.connected.Store(false)
		if ctx.Err() != nil {
			return nil
		}
		if established {
			failures = 0
			s.report(Report{Event: EventDisconnected, Err: err})
		}
		failures++
		backoff := min(s.opts.MaxBackoff, time.Second<<min(failures-1, 6))
		s.sink.Failed(s.name, err)
		// Report an outage once; the retries are only interesting when
		// debugging. "connected" (info) marks the end of the outage.
		log := s.log.DebugContext
		msg := "connection attempt failed"
		if failures == 1 {
			log, msg = s.log.WarnContext, "videohub unreachable, retrying in the background"
			if established {
				msg = "connection lost, reconnecting in the background"
			}
		}
		log(cctx, msg, "addr", s.opts.addr(), "error", err, "failures", failures, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
	}
}

// serve runs one connection. established reports whether the prelude was
// received, i.e. whether the connection was ever usable.
func (s *Session) serve(ctx context.Context) (established bool, err error) {
	s.log.DebugContext(ctx, "connecting", "addr", s.opts.addr())
	d := net.Dialer{Timeout: s.opts.Timeout}
	conn, err := d.DialContext(ctx, "tcp", s.opts.addr())
	if err != nil {
		return false, err
	}
	defer conn.Close()

	done := make(chan struct{})
	defer close(done)
	blocks, readErr := make(chan Block), make(chan error, 1)
	go func() {
		r := bufio.NewReader(conn)
		for {
			b, err := ReadBlock(r)
			if err != nil {
				readErr <- err
				return
			}
			select {
			case blocks <- b:
			case <-done:
				return
			}
		}
	}()

	write := func(b Block) error {
		_ = conn.SetWriteDeadline(time.Now().Add(s.opts.Timeout))
		_, err := conn.Write([]byte(b.String()))
		return err
	}

	var (
		st       State
		inflight *command
		prelude  = time.NewTimer(s.opts.Timeout)
		deadline = time.NewTimer(time.Hour)
		ping     = time.NewTicker(s.opts.PingInterval)
	)
	defer prelude.Stop()
	defer deadline.Stop()
	defer ping.Stop()
	deadline.Stop()
	// Whatever is in flight when the connection ends fails with its error.
	defer func() {
		if inflight != nil && !inflight.ping {
			inflight.done <- fmt.Errorf("connection lost: %w", err)
		}
	}()

	for {
		var cmds chan *command
		if established && inflight == nil {
			cmds = s.cmds
		}
		select {
		case <-ctx.Done():
			return established, ctx.Err()
		case err := <-readErr:
			return established, fmt.Errorf("reading: %w", err)
		case <-prelude.C:
			if !established {
				return false, fmt.Errorf("no complete prelude within %s", s.opts.Timeout)
			}
		case b := <-blocks:
			switch b.Header {
			case HeaderACK, HeaderNAK:
				if inflight == nil {
					s.log.DebugContext(ctx, "unsolicited reply", "reply", b.Header)
					continue
				}
				deadline.Stop()
				if !inflight.ping {
					var err error
					if b.Header == HeaderNAK {
						err = ErrNAK
					}
					s.report(Report{Event: EventCommand, Err: err, Latency: time.Since(inflight.sent)})
					inflight.done <- err
				}
				inflight = nil
			case HeaderEndPrelude:
				if established {
					continue
				}
				established = true
				prelude.Stop()
				s.connected.Store(true)
				s.log.InfoContext(ctx, "connected", "addr", s.opts.addr(), "model", st.Model, "protocol", st.ProtocolVersion,
					"inputs", len(st.InputLabels), "outputs", len(st.OutputLabels))
				s.report(Report{Event: EventConnected})
				s.sink.Update(s.name, st.Clone())
			default:
				changed, err := st.Apply(b)
				if err != nil {
					s.log.WarnContext(ctx, "malformed block", "header", b.Header, "error", err)
				}
				if changed && established {
					s.log.DebugContext(ctx, "state pushed", "header", b.Header, "lines", strings.Join(b.Lines, "; "))
					s.sink.Update(s.name, st.Clone())
				}
			}
		case c := <-cmds:
			c.sent = time.Now()
			if err := write(c.block); err != nil {
				c.done <- err
				return established, fmt.Errorf("writing: %w", err)
			}
			inflight = c
			deadline.Reset(s.opts.Timeout)
		case <-ping.C:
			if !established || inflight != nil {
				continue
			}
			inflight = &command{block: Block{Header: HeaderPing}, ping: true, sent: time.Now()}
			if err := write(inflight.block); err != nil {
				return established, fmt.Errorf("writing: %w", err)
			}
			deadline.Reset(s.opts.Timeout)
		case <-deadline.C:
			what := "command"
			if inflight.ping {
				what = "ping"
			}
			return established, fmt.Errorf("no reply to %s within %s", what, s.opts.Timeout)
		}
	}
}

// ReadPrelude connects once, reads the prelude and returns it verbatim
// together with the parsed state. It sends nothing.
func ReadPrelude(ctx context.Context, opts Options) (raw string, st State, err error) {
	d := net.Dialer{Timeout: opts.Timeout}
	conn, err := d.DialContext(ctx, "tcp", opts.addr())
	if err != nil {
		return "", st, err
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(opts.Timeout))
	r := bufio.NewReader(conn)
	var sb strings.Builder
	for {
		b, err := ReadBlock(r)
		if err != nil {
			return sb.String(), st, fmt.Errorf("reading prelude: %w", err)
		}
		sb.WriteString(b.String())
		if b.Header == HeaderEndPrelude {
			return sb.String(), st, nil
		}
		if _, err := st.Apply(b); err != nil {
			return sb.String(), st, err
		}
	}
}
