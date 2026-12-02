// Package vhtest is an in-process fake Blackmagic Videohub for tests. It
// sends a prelude, answers PING and routing commands with ACK/NAK and pushes
// changes to every connected client, like the real device.
package vhtest

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"

	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

// Server is a fake Videohub.
type Server struct {
	ln net.Listener

	mu      sync.Mutex
	inputs  []string
	outputs []string
	routing []int
	locks   []string // U, O (by the client that took it) or L
	clients map[net.Conn]bool
	// IgnorePings stops answering PING, to simulate a hung device.
	IgnorePings bool
	// Received collects every command block, in order.
	Received []videohub.Block
}

// New starts a fake hub with n inputs and m outputs, labelled "Input k" /
// "Output k" (1-based) and output k routed to input k mod n.
func New(n, m int) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, clients: map[net.Conn]bool{}}
	for i := range n {
		s.inputs = append(s.inputs, fmt.Sprintf("Input %d", i+1))
	}
	for o := range m {
		s.outputs = append(s.outputs, fmt.Sprintf("Output %d", o+1))
		s.routing = append(s.routing, o%n)
		s.locks = append(s.locks, "U")
	}
	go s.accept()
	return s, nil
}

// Host and Port are the listening address.
func (s *Server) Host() string { return s.ln.Addr().(*net.TCPAddr).IP.String() }
func (s *Server) Port() int    { return s.ln.Addr().(*net.TCPAddr).Port }

// Close stops the server and drops all clients.
func (s *Server) Close() {
	s.ln.Close()
	s.DropClients()
}

// DropClients closes every client connection.
func (s *Server) DropClients() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.clients {
		c.Close()
		delete(s.clients, c)
	}
}

// Route changes a route as if from the front panel and pushes it (0-based).
func (s *Server) Route(output, input int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routing[output] = input
	s.broadcast(videohub.RouteCommand(output, input))
}

// Routing returns the input feeding output (0-based).
func (s *Server) Routing(output int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routing[output]
}

// SetInputLabel renames an input (0-based) and pushes it.
func (s *Server) SetInputLabel(input int, label string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputs[input] = label
	s.broadcast(videohub.Block{Header: videohub.HeaderInputLabels, Lines: []string{fmt.Sprintf("%d %s", input, label)}})
}

// Lock marks output (0-based) as locked by another client and pushes it.
func (s *Server) Lock(output int, locked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.locks[output] = map[bool]string{true: "L", false: "U"}[locked]
	s.broadcast(videohub.Block{Header: videohub.HeaderLocks, Lines: []string{fmt.Sprintf("%d %s", output, s.locks[output])}})
}

// Commands returns the command blocks received so far.
func (s *Server) Commands() []videohub.Block {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]videohub.Block(nil), s.Received...)
}

// must be called with mu held
func (s *Server) broadcast(b videohub.Block) {
	for c := range s.clients {
		_, _ = c.Write([]byte(b.String()))
	}
}

func (s *Server) prelude() string {
	var sb strings.Builder
	block := func(h string, lines []string) {
		sb.WriteString(videohub.Block{Header: h, Lines: lines}.String())
	}
	block(videohub.HeaderPreamble, []string{"Version: 2.8"})
	block(videohub.HeaderDevice, []string{"Device present: true", "Model name: Fake Videohub",
		"Friendly name: Fake", "Unique ID: 7C2E0D000001",
		fmt.Sprintf("Video inputs: %d", len(s.inputs)), "Video processing units: 0",
		fmt.Sprintf("Video outputs: %d", len(s.outputs)), "Video monitoring outputs: 0", "Serial ports: 0"})
	indexed := func(vals []string) []string {
		out := make([]string, len(vals))
		for i, v := range vals {
			out[i] = fmt.Sprintf("%d %s", i, v)
		}
		return out
	}
	block(videohub.HeaderInputLabels, indexed(s.inputs))
	block(videohub.HeaderOutputLabel, indexed(s.outputs))
	block(videohub.HeaderLocks, indexed(s.locks))
	routes := make([]string, len(s.routing))
	for i, r := range s.routing {
		routes[i] = fmt.Sprintf("%d %d", i, r)
	}
	block(videohub.HeaderRouting, routes)
	block("CONFIGURATION", []string{"Take Mode: false"})
	block(videohub.HeaderEndPrelude, nil)
	return sb.String()
}

func (s *Server) accept() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.clients[c] = true
		_, _ = c.Write([]byte(s.prelude()))
		s.mu.Unlock()
		go s.handle(c)
	}
}

func (s *Server) handle(c net.Conn) {
	defer func() {
		s.mu.Lock()
		delete(s.clients, c)
		s.mu.Unlock()
		c.Close()
	}()
	r := bufio.NewReader(c)
	for {
		b, err := videohub.ReadBlock(r)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.Received = append(s.Received, b)
		reply := videohub.HeaderACK
		var push *videohub.Block
		switch b.Header {
		case videohub.HeaderPing:
			if s.IgnorePings {
				s.mu.Unlock()
				continue
			}
		case videohub.HeaderRouting:
			var changed []string
			for _, l := range b.Lines {
				var out, in int
				if _, err := fmt.Sscanf(l, "%d %d", &out, &in); err != nil || out >= len(s.routing) || in >= len(s.inputs) || s.locks[out] == "L" {
					reply = videohub.HeaderNAK
					break
				}
				s.routing[out] = in
				changed = append(changed, l)
			}
			if reply == videohub.HeaderACK {
				push = &videohub.Block{Header: videohub.HeaderRouting, Lines: changed}
			}
		default:
			reply = videohub.HeaderNAK
		}
		_, _ = c.Write([]byte(videohub.Block{Header: reply}.String()))
		if push != nil {
			s.broadcast(*push)
		}
		s.mu.Unlock()
	}
}
