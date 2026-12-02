// Package videohub speaks the Blackmagic Videohub Ethernet Protocol: a plain
// text TCP protocol (port 9990) of blank-line terminated blocks. On connect
// the device dumps its whole state (the prelude); afterwards it pushes every
// change to all clients. Commands are blocks too and are answered by ACK or
// NAK. Numbers are 0-based on the wire.
package videohub

import (
	"bufio"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Block headers used by this package.
const (
	HeaderPreamble    = "PROTOCOL PREAMBLE"
	HeaderDevice      = "VIDEOHUB DEVICE"
	HeaderInputLabels = "INPUT LABELS"
	HeaderOutputLabel = "OUTPUT LABELS"
	HeaderLocks       = "VIDEO OUTPUT LOCKS"
	HeaderRouting     = "VIDEO OUTPUT ROUTING"
	HeaderEndPrelude  = "END PRELUDE"
	HeaderPing        = "PING"
	HeaderACK         = "ACK"
	HeaderNAK         = "NAK"
)

// Lock states as published (the wire uses U, O and L).
const (
	LockUnlocked = "unlocked" // U
	LockOwned    = "owned"    // O: locked by this client
	LockLocked   = "locked"   // L: locked by another client
)

// Block is one protocol message: "HEADER:" followed by lines. ACK and NAK
// have no colon and no lines.
type Block struct {
	Header string
	Lines  []string
}

// String renders the block in wire format.
func (b Block) String() string {
	var sb strings.Builder
	sb.WriteString(b.Header)
	if b.Header != HeaderACK && b.Header != HeaderNAK {
		sb.WriteByte(':')
	}
	sb.WriteByte('\n')
	for _, l := range b.Lines {
		sb.WriteString(l)
		sb.WriteByte('\n')
	}
	sb.WriteByte('\n')
	return sb.String()
}

// ReadBlock reads the next block, skipping stray blank lines. CRLF line
// endings are accepted.
func ReadBlock(r *bufio.Reader) (Block, error) {
	var b Block
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return Block{}, err
		}
		line = strings.TrimRight(line, "\r\n")
		if b.Header == "" {
			if line == "" {
				continue
			}
			b.Header = strings.TrimSuffix(line, ":")
			continue
		}
		if line == "" {
			return b, nil
		}
		b.Lines = append(b.Lines, line)
	}
}

// State is everything this package tracks about a Videohub. Slices are
// indexed by the 0-based output or input number.
type State struct {
	ProtocolVersion string   `json:"protocol_version,omitempty"`
	Present         string   `json:"device_present,omitempty"` // true, false or needs_update
	Model           string   `json:"model,omitempty"`
	FriendlyName    string   `json:"friendly_name,omitempty"`
	UniqueID        string   `json:"unique_id,omitempty"`
	InputLabels     []string `json:"input_labels"`
	OutputLabels    []string `json:"output_labels"`
	// Routing holds the input feeding each output, -1 if not yet known.
	Routing []int    `json:"routing"`
	Locks   []string `json:"locks"`
}

// Clone returns a deep copy.
func (s State) Clone() State {
	s.InputLabels = slices.Clone(s.InputLabels)
	s.OutputLabels = slices.Clone(s.OutputLabels)
	s.Routing = slices.Clone(s.Routing)
	s.Locks = slices.Clone(s.Locks)
	return s
}

func resize[T any](s []T, n int, fill T) []T {
	if len(s) >= n {
		return s[:n]
	}
	for len(s) < n {
		s = append(s, fill)
	}
	return s
}

// Apply folds a block into the state and reports whether anything changed.
// Unknown blocks (monitoring outputs, serial ports, …) are ignored.
func (s *State) Apply(b Block) (changed bool, err error) {
	set := func(dst *string, v string) {
		if *dst != v {
			*dst, changed = v, true
		}
	}
	switch b.Header {
	case HeaderPreamble, HeaderDevice:
		for _, l := range b.Lines {
			k, v, _ := strings.Cut(l, ":")
			v = strings.TrimSpace(v)
			switch k {
			case "Version":
				set(&s.ProtocolVersion, v)
			case "Device present":
				set(&s.Present, v)
			case "Model name":
				set(&s.Model, v)
			case "Friendly name":
				set(&s.FriendlyName, v)
			case "Unique ID":
				set(&s.UniqueID, v)
			case "Video inputs":
				n, err := strconv.Atoi(v)
				if err != nil {
					return changed, fmt.Errorf("video inputs %q: %w", v, err)
				}
				if n != len(s.InputLabels) {
					s.InputLabels, changed = resize(s.InputLabels, n, ""), true
				}
			case "Video outputs":
				n, err := strconv.Atoi(v)
				if err != nil {
					return changed, fmt.Errorf("video outputs %q: %w", v, err)
				}
				if n != len(s.OutputLabels) {
					s.OutputLabels, changed = resize(s.OutputLabels, n, ""), true
					s.Routing = resize(s.Routing, n, -1)
					s.Locks = resize(s.Locks, n, LockUnlocked)
				}
			}
		}
	case HeaderInputLabels, HeaderOutputLabel:
		labels := &s.InputLabels
		if b.Header == HeaderOutputLabel {
			labels = &s.OutputLabels
		}
		for _, l := range b.Lines {
			idx, label, _ := strings.Cut(l, " ")
			i, err := strconv.Atoi(idx)
			if err != nil || i < 0 || i >= len(*labels) {
				return changed, fmt.Errorf("%s: bad line %q", b.Header, l)
			}
			set(&(*labels)[i], label)
		}
	case HeaderLocks:
		for _, l := range b.Lines {
			idx, v, ok := strings.Cut(l, " ")
			i, err := strconv.Atoi(idx)
			if !ok || err != nil || i < 0 || i >= len(s.Locks) {
				return changed, fmt.Errorf("%s: bad line %q", b.Header, l)
			}
			lock, known := map[string]string{"U": LockUnlocked, "O": LockOwned, "L": LockLocked}[v]
			if !known {
				return changed, fmt.Errorf("%s: unknown lock state %q", b.Header, v)
			}
			set(&s.Locks[i], lock)
		}
	case HeaderRouting:
		for _, l := range b.Lines {
			var out, in int
			if _, err := fmt.Sscanf(l, "%d %d", &out, &in); err != nil || out < 0 || out >= len(s.Routing) || in < 0 || in >= len(s.InputLabels) {
				return changed, fmt.Errorf("%s: bad line %q", b.Header, l)
			}
			if s.Routing[out] != in {
				s.Routing[out], changed = in, true
			}
		}
	}
	return changed, nil
}

// RouteCommand is the block that routes input to output (0-based).
func RouteCommand(output, input int) Block {
	return Block{Header: HeaderRouting, Lines: []string{fmt.Sprintf("%d %d", output, input)}}
}
