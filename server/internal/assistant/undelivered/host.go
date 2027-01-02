// Package undelivered is the assistant's kept owner messages (docs/assistant/assistant.md "Messages that could not go
// in", #10194): the owner's messages to an assistant conversation that the hub could not deliver
// (assistant.keep_undelivered), kept in the manager's settings, shown on their conversation's row, sent again in order
// with backoff, looked for in the conversation after a try in doubt, and the owner's Retry, Delete and
// stop-background-and-send routes. It moved out of the root package as one component (docs/server/architecture.md
// "The assistant root package"): it reaches the rest of the assistant only through its Host and wired collaborators,
// and the root reaches it only through its exported methods. The refusal parsing, the wording and the route handlers
// it uses are internal/assistant/undeliveredbg's; a file or function a comment here names without a package is the
// root's unless this package declares it.
//
//persona:layer application
package undelivered

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var (
	errHostUnavailable                     = errors.New("undelivered: host unavailable")
	errConversationAvailabilityUnavailable = errors.New("undelivered: conversation availability collaborator unavailable")
	errMessageParamsUnavailable            = errors.New("undelivered: message params collaborator unavailable")
	errOwnerRelayLaterUnavailable          = errors.New("undelivered: owner relay later collaborator unavailable")
	errComponentUnavailable                = errors.New("undelivered: component unavailable")
)

// Host is what the kept messages take from the assistant platform: its shared base and routes
// (docs/server/architecture.md "The assistant root package"). Delivery, supervisor-settle, conversation-gate, and
// reaction-settle collaborators are wired at construction via explicit Options (failing closed when omitted or nil).
// The root's quiet_messages.go supplies the narrow ports and collaborators; kernel/assembly implements the Host and
// registers the routes and loop.
type Host interface {
	platform.Base
	platform.Routes
}

// Option configures direct construction-time collaborators on a Component.
type Option func(*Component)

// WithSupervisorSettle wires the supervisor settle-book callbacks:
//   - claimLocked: claims the supervisor's exact choice waiting on kept message k while the shared book lock is held,
//     returning what settles that choice after unlock (omitted/nil or returning a nil func yields a safe no-op func);
//   - markKept: marks an exact supervisor choice waiting on clientMsgID as waiting on the kept message (omitted/nil is
//     a no-op);
//   - reap: drops supervisor choices whose kept messages failed meanwhile (omitted/nil is a no-op).
func WithSupervisorSettle(
	claimLocked func(k KeptMessage) func(context.Context),
	markKept func(r assistantwire.SessionRef, clientMsgID string, keepBy time.Time),
	reap func(now time.Time),
) Option {
	return func(c *Component) {
		c.host.claimSupervisorSettleLockedFn = claimLocked
		c.host.markSupervisorSettleKeptFn = markKept
		c.host.reapSupervisorSettlesFn = reap
	}
}

// WithDelivery wires message preparation, owner-relay attachment, and post-drain queue waking:
//   - messageParams: prepares SendParams for the owner's own message as it would go now (omitted/nil fails closed with
//     an error so an unvalidated send is never dispatched);
//   - withOwnerRelayLater: prepends waiting relays onto p and returns a settle callback (omitted/nil fails closed with
//     an error; a nil settle func with nil error is normalized to a safe no-op);
//   - drainQueued: drains conversation id's queued messages on machine once nothing is kept ahead of them (omitted/nil
//     is a no-op).
func WithDelivery(
	messageParams func(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error),
	withOwnerRelayLater func(ctx context.Context, machine, sid, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error),
	drainQueued func(machine, id string),
) Option {
	return func(c *Component) {
		c.host.messageParamsFn = messageParams
		c.host.withOwnerRelayLaterFn = withOwnerRelayLater
		c.host.drainQueuedFn = drainQueued
	}
}

// WithConversationHooks wires conversation availability, optional health-disabled gating, and reaction settlement:
//   - available: returns a non-nil error when a conversation was deleted or its id is invalid (omitted/nil fails closed
//     with an error so kept messages are never accepted without validating the conversation);
//   - disabled: optional Health-module gate reporting whether a conversation is disabled (omitted/nil returns false);
//   - settleReaction: settles any pending delivery reaction for a kept message (omitted/nil is a no-op).
func WithConversationHooks(
	available func(ctx context.Context, machine, id string) error,
	disabled func(ctx context.Context, machine, session string) bool,
	settleReaction func(ctx context.Context, r assistantwire.ConversationSent),
) Option {
	return func(c *Component) {
		c.host.conversationAvailableFn = available
		c.host.conversationDisabledFn = disabled
		c.host.settleReactionFn = settleReaction
	}
}

// Component is the kept owner messages: the book a Service gets at their first use through the root's
// keptMessages entry (quiet_messages.go), constructed by kernel/assembly.
type Component struct {
	host        hostDeps
	undelivered undeliveredBook
}

// New is the kept messages on h, under lock mu, with its construction-time collaborators. The lock is the Service's:
// the supervisor's settle book (decision_supervisor_reply.go) holds it over its look at a kept message, so a choice
// waiting on the message is claimed in the same step as the message's drop. A nil mu is a lock of the book's own.
// Typed-nil Hosts are normalized to nil, and omitted or nil collaborators fail closed.
func New(h Host, mu *sync.Mutex, opts ...Option) *Component {
	if isNilValue(h) {
		h = nil
	}
	if mu == nil {
		mu = new(sync.Mutex)
	}
	c := &Component{host: hostDeps{Host: h}, undelivered: undeliveredBook{mu: mu}}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}
