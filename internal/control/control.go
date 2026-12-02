// Package control executes routing commands from Home Assistant. It is the
// single place where permissions are enforced: an output is only routed to
// a source its configuration allows, regardless of which entities happen to
// exist in Home Assistant.
package control

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/endreszabo/zorplogger/session"

	"github.com/endreszabo/ha-videohub-control/internal/store"
	"github.com/endreszabo/ha-videohub-control/internal/videohub"
)

// ActionSource routes an output; it is also the command topic segment. The
// payload is a select option, or "#<n>" for a 1-based input number.
const ActionSource = "source"

// Target performs routing on a hub (videohub.Session). Numbers are 0-based.
type Target interface {
	SetRoute(ctx context.Context, output, input int) error
}

var (
	ErrUnknownOutput = errors.New("unknown output")
	ErrForbidden     = errors.New("routing not allowed")
	ErrBadPayload    = errors.New("invalid payload")
)

// Controller executes commands.
type Controller struct {
	store    *store.Store
	targets  map[string]Target
	log      *slog.Logger
	onResult []func(hub, action string, err error)
}

// New creates a controller.
func New(st *store.Store, targets map[string]Target, log *slog.Logger) *Controller {
	return &Controller{store: st, targets: targets, log: log}
}

// OnResult registers a callback for every executed (or refused) command.
func (c *Controller) OnResult(f func(hub, action string, err error)) {
	c.onResult = append(c.onResult, f)
}

// Execute runs action with payload on the output identified by its key.
func (c *Controller) Execute(ctx context.Context, hub, outputKey, action, payload string) (err error) {
	ctx = session.NewContext(ctx)
	defer func() {
		for _, f := range c.onResult {
			f(hub, action, err)
		}
	}()
	target, ok := c.targets[hub]
	if !ok {
		return fmt.Errorf("%w: videohub %q", ErrUnknownOutput, hub)
	}
	o, ok := c.store.Output(hub, outputKey)
	if !ok {
		return fmt.Errorf("%w: %s/%s", ErrUnknownOutput, hub, outputKey)
	}
	if action != ActionSource {
		return fmt.Errorf("%w: unknown action %q", ErrBadPayload, action)
	}
	payload = strings.TrimSpace(payload)
	log := c.log.With("videohub", hub, "output", o.Number, "output_label", o.Label, "payload", payload)
	if !o.CanRoute {
		return fmt.Errorf("%w: %s output %d has no sources configured", ErrForbidden, hub, o.Number)
	}
	input, ok := o.InputFor(payload)
	switch {
	case !ok && input > 0:
		return fmt.Errorf("%w: input %d on %s output %d (allowed: %s)", ErrForbidden, input, hub, o.Number, strings.Join(o.Options(), ", "))
	case !ok:
		return fmt.Errorf("%w: %q (allowed: %s)", ErrBadPayload, payload, strings.Join(o.Options(), ", "))
	}
	if o.Lock == videohub.LockLocked {
		return fmt.Errorf("%w: %s output %d is locked by another client", ErrForbidden, hub, o.Number)
	}
	if err = target.SetRoute(ctx, o.Number-1, input-1); err != nil {
		log.ErrorContext(ctx, "routing failed", "input", input, "error", err)
		return err
	}
	log.InfoContext(ctx, "routed", "input", input, "from", o.Input)
	return nil
}
