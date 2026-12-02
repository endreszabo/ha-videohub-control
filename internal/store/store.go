// Package store keeps the last known state of every Videohub and its exposed
// outputs, resolves which sources each output may be routed to, and notifies
// listeners about changes.
package store

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/endreszabo/ha-videohub-control/internal/config"
	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

// Source is an input an output may be routed to.
type Source struct {
	Input int `json:"input"` // 1-based
	// Option is the label shown in the Home Assistant select.
	Option string `json:"option"`
}

// Output is an output as exposed to Home Assistant. Numbers are 1-based.
type Output struct {
	Hub    string `json:"hub"`
	Number int    `json:"output"`
	// Label is the configured label, else the device's output label.
	Label      string `json:"output_label"`
	Input      int    `json:"input"` // 0 while unknown
	InputLabel string `json:"input_label"`
	// Option is the select option of the current input, empty when the
	// current input is not among the allowed sources.
	Option  string `json:"option"`
	Allowed bool   `json:"allowed"`
	Lock    string `json:"lock"`

	Sources   []Source `json:"-"`
	CanRoute  bool     `json:"-"`
	LockAware bool     `json:"-"`
}

// Key is the stable identifier used in topics and object IDs.
func (o Output) Key() string { return OutputKey(o.Number) }

// OutputKey formats the key of a 1-based output number.
func OutputKey(n int) string { return "output_" + strconv.Itoa(n) }

// Options lists the select options, in input order.
func (o Output) Options() []string {
	out := make([]string, len(o.Sources))
	for i, s := range o.Sources {
		out[i] = s.Option
	}
	return out
}

// InputFor maps a select option, or "#<n>", back to an allowed 1-based input.
// ok is false if the payload names no allowed input; n is still set for a
// well-formed "#<n>" so callers can tell "not allowed" from "unknown".
func (o Output) InputFor(payload string) (n int, ok bool) {
	for _, s := range o.Sources {
		if s.Option == payload {
			return s.Input, true
		}
	}
	if num, found := strings.CutPrefix(payload, "#"); found {
		if v, err := strconv.Atoi(num); err == nil {
			return v, slices.ContainsFunc(o.Sources, func(s Source) bool { return s.Input == v })
		}
	}
	return 0, false
}

func (o Output) equal(p Output) bool {
	return o.Hub == p.Hub && o.Number == p.Number && o.Label == p.Label && o.Input == p.Input &&
		o.InputLabel == p.InputLabel && o.Option == p.Option && o.Allowed == p.Allowed && o.Lock == p.Lock &&
		o.CanRoute == p.CanRoute && o.LockAware == p.LockAware && slices.Equal(o.Sources, p.Sources)
}

// Hub is the state of one Videohub.
type Hub struct {
	Name            string    `json:"name"`
	Host            string    `json:"host"`
	Attempted       bool      `json:"attempted"`
	Connected       bool      `json:"connected"`
	LastConnected   time.Time `json:"last_connected,omitzero"`
	LastError       string    `json:"last_error,omitempty"`
	Model           string    `json:"model,omitempty"`
	FriendlyName    string    `json:"friendly_name,omitempty"`
	UniqueID        string    `json:"unique_id,omitempty"`
	ProtocolVersion string    `json:"protocol_version,omitempty"`
	Present         string    `json:"device_present,omitempty"`
	Inputs          int       `json:"video_inputs"`
	Outputs         int       `json:"video_outputs"`
	ExposedOutputs  []Output  `json:"outputs"`
}

func (h Hub) sameSummary(g Hub) bool {
	return h.Attempted == g.Attempted && h.Connected == g.Connected && h.LastError == g.LastError &&
		h.Model == g.Model && h.FriendlyName == g.FriendlyName && h.UniqueID == g.UniqueID &&
		h.ProtocolVersion == g.ProtocolVersion && h.Present == g.Present && h.Inputs == g.Inputs && h.Outputs == g.Outputs
}

type hubState struct {
	cfg     config.Hub
	state   Hub
	outputs map[int]Output // by 1-based number
	// warned remembers configured inputs beyond the device's range that were
	// already logged.
	warned map[string]bool
}

// Store is safe for concurrent use.
type Store struct {
	mu       sync.Mutex
	hubs     map[string]*hubState
	order    []string
	onOutput []func(Output)
	onHub    []func(Hub)
	clock    func() time.Time
	log      *slog.Logger
}

// New creates a store for the configured hubs.
func New(hubs []config.Hub, log *slog.Logger) *Store {
	s := &Store{hubs: map[string]*hubState{}, clock: time.Now, log: log}
	for _, c := range hubs {
		s.hubs[c.Name] = &hubState{cfg: c, state: Hub{Name: c.Name, Host: c.Host}, outputs: map[int]Output{}, warned: map[string]bool{}}
		s.order = append(s.order, c.Name)
	}
	return s
}

// OnOutput registers a listener for output changes (called outside the lock).
func (s *Store) OnOutput(f func(Output)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onOutput = append(s.onOutput, f)
}

// OnHub registers a listener for hub status changes.
func (s *Store) OnHub(f func(Hub)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onHub = append(s.onHub, f)
}

// Update applies the device state (videohub.Sink).
func (s *Store) Update(name string, st videohub.State) {
	s.mu.Lock()
	h := s.hubs[name]
	if h == nil {
		s.mu.Unlock()
		return
	}
	prev := h.state
	h.state.Attempted, h.state.Connected, h.state.LastError = true, true, ""
	if !prev.Connected {
		h.state.LastConnected = s.clock()
	}
	h.state.Model, h.state.FriendlyName, h.state.UniqueID = st.Model, st.FriendlyName, st.UniqueID
	h.state.ProtocolVersion, h.state.Present = st.ProtocolVersion, st.Present
	h.state.Inputs, h.state.Outputs = len(st.InputLabels), len(st.OutputLabels)

	inputLabel := func(n int) string { // 1-based
		if l := h.cfg.InputLabel(n); l != "" {
			return l
		}
		if l := strings.TrimSpace(st.InputLabels[n-1]); l != "" {
			return l
		}
		return fmt.Sprintf("Input %d", n)
	}
	var changed []Output
	seen := map[int]bool{}
	for i := range st.OutputLabels {
		n := i + 1
		oc, listed := h.cfg.OutputConfig(n)
		if oc.Hidden || (!listed && h.cfg.Expose == "listed") {
			continue
		}
		o := Output{Hub: name, Number: n, Label: oc.Label, Lock: st.Locks[i], LockAware: *h.cfg.LockAware}
		if o.Label == "" {
			o.Label = strings.TrimSpace(st.OutputLabels[i])
		}
		o.Sources = s.sources(h, oc, len(st.InputLabels), inputLabel)
		o.CanRoute = len(o.Sources) > 0
		if in := st.Routing[i]; in >= 0 {
			o.Input, o.InputLabel = in+1, inputLabel(in+1)
			for _, src := range o.Sources {
				if src.Input == o.Input {
					o.Option, o.Allowed = src.Option, true
				}
			}
		}
		seen[n] = true
		if old, ok := h.outputs[n]; !ok || !old.equal(o) {
			changed = append(changed, o)
		}
		h.outputs[n] = o
	}
	for n := range h.outputs {
		if !seen[n] {
			delete(h.outputs, n)
		}
	}
	s.notify(changed, h, !prev.sameSummary(h.state))
}

// sources resolves an output's allowed inputs against the device's input
// count and builds unique option labels. Must be called with mu held.
func (s *Store) sources(h *hubState, oc config.OutputConfig, inputs int, label func(int) string) []Source {
	var nums []int
	if oc.AllowAll {
		for n := 1; n <= inputs; n++ {
			nums = append(nums, n)
		}
	}
	for _, n := range oc.Allowed {
		if n <= inputs {
			nums = append(nums, n)
			continue
		}
		key := fmt.Sprintf("%d/%d", oc.Output, n)
		if !h.warned[key] && s.log != nil {
			s.log.Warn("allowed source is beyond the device's inputs, ignoring", "videohub", h.cfg.Name, "output", oc.Output, "input", n, "inputs", inputs)
		}
		h.warned[key] = true
	}
	count := map[string]int{}
	for _, n := range nums {
		count[label(n)]++
	}
	out := make([]Source, len(nums))
	for i, n := range nums {
		opt := label(n)
		if count[opt] > 1 {
			opt = fmt.Sprintf("%s (#%d)", opt, n)
		}
		out[i] = Source{Input: n, Option: opt}
	}
	return out
}

// Failed records a failed connection attempt or a dropped connection
// (videohub.Sink). Outputs keep their last known state; the hub's
// availability tells Home Assistant it is stale.
func (s *Store) Failed(name string, err error) {
	s.mu.Lock()
	h := s.hubs[name]
	if h == nil {
		s.mu.Unlock()
		return
	}
	prev := h.state
	h.state.Attempted, h.state.Connected, h.state.LastError = true, false, err.Error()
	// Announce going down or the first failure; repeated retries are quiet.
	s.notify(nil, h, prev.Connected || !prev.Attempted)
}

// Output returns an exposed output by key ("output_3") or number ("3").
func (s *Store) Output(hub, key string) (Output, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hubs[hub]
	if h == nil {
		return Output{}, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(key, "output_"))
	if err != nil {
		return Output{}, false
	}
	o, ok := h.outputs[n]
	return o, ok
}

// Hubs returns all hubs with their outputs, in configuration order.
func (s *Store) Hubs() []Hub {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Hub, 0, len(s.order))
	for _, n := range s.order {
		out = append(out, s.snapshot(s.hubs[n]))
	}
	return out
}

// AllConnected reports whether every hub has been connected at least once.
func (s *Store) AllConnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.hubs {
		if h.state.LastConnected.IsZero() {
			return false
		}
	}
	return true
}

func (s *Store) snapshot(h *hubState) Hub {
	st := h.state
	st.ExposedOutputs = make([]Output, 0, len(h.outputs))
	for _, o := range h.outputs {
		st.ExposedOutputs = append(st.ExposedOutputs, o)
	}
	slices.SortFunc(st.ExposedOutputs, func(a, b Output) int { return a.Number - b.Number })
	return st
}

// notify must be called with the lock held; it releases it.
func (s *Store) notify(outputs []Output, h *hubState, hubChanged bool) {
	onOutput, onHub := slices.Clone(s.onOutput), slices.Clone(s.onHub)
	var st Hub
	if hubChanged {
		st = s.snapshot(h)
	}
	s.mu.Unlock()
	for _, o := range outputs {
		for _, f := range onOutput {
			f(o)
		}
	}
	if hubChanged {
		for _, f := range onHub {
			f(st)
		}
	}
}
