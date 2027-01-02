package undelivered

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type hostDeps struct {
	Host
	computersOf       func() ports.Devices
	hubOf             func() ports.Hub
	relaysOf          func() *relay.Ledger
	humanSends        *sharedelegation.HumanSends
	shareTurns        *sharedelegation.Book
	logicalOf         func() *logicalhistory.Component
	logicalResolveFn  func(ctx context.Context, machine, session string) (*db.LogicalConversation, error)
	logicalOwnerActFn func(w http.ResponseWriter, r *http.Request, sid, mid string, retry bool) bool
	logicalSwitchFn   func(ctx context.Context, machine, id string) bool

	claimSupervisorSettleLockedFn func(k KeptMessage) func(context.Context)
	markSupervisorSettleKeptFn    func(r assistantwire.SessionRef, clientMsgID string, keepBy time.Time)
	reapSupervisorSettlesFn       func(now time.Time)
	messageParamsFn               func(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error)
	withOwnerRelayLaterFn         func(ctx context.Context, machine, sid, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error)
	drainQueuedFn                 func(machine, id string)
	conversationAvailableFn       func(ctx context.Context, machine, id string) error
	conversationDisabledFn        func(ctx context.Context, machine, session string) bool
	settleReactionFn              func(ctx context.Context, r assistantwire.ConversationSent)
}

// WithCollaborators wires independent Core collaborators directly onto Component. Any nil or nil-returning
// collaborator fails closed (nil computers/relays/logicalhistory/humanSends degrade safely without panicking, and a
// nil hub fails closed on credential-revocation checks so kept messages with a CredentialID are not delivered without
// verifying revocation).
func WithCollaborators(
	computers func() ports.Devices,
	hub func() ports.Hub,
	relays func() *relay.Ledger,
	humanSends *sharedelegation.HumanSends,
	shareTurns *sharedelegation.Book,
	logical func() *logicalhistory.Component,
) Option {
	return func(c *Component) {
		c.host.computersOf = computers
		c.host.hubOf = hub
		c.host.relaysOf = relays
		c.host.humanSends = humanSends
		c.host.shareTurns = shareTurns
		c.host.logicalOf = logical
	}
}

// bookLock returns the book's mutex, falling back to an embedded mutex on a zero-value Component.
func (c *Component) bookLock() *sync.Mutex {
	if c.undelivered.mu != nil {
		return c.undelivered.mu
	}
	return &c.undelivered.fallbackMu
}

func (c *Component) hostStore() platform.Store {
	if c == nil || isNilValue(c.host.Host) {
		return nil
	}
	st := c.host.Host.Store()
	if isNilValue(st) {
		return nil
	}
	return st
}

func (c *Component) hostLogf(format string, args ...any) {
	if c == nil || isNilValue(c.host.Host) {
		return
	}
	c.host.Host.Logf(format, args...)
}

func (c *Component) hostLang(ctx context.Context) i18n.Lang {
	if c == nil || isNilValue(c.host.Host) {
		return i18n.Default
	}
	return c.host.Host.Lang(ctx)
}

func (c *Component) hostPublish(ctx context.Context) {
	if c == nil || isNilValue(c.host.Host) {
		return
	}
	c.host.Host.Publish(ctx)
}

func (c *Component) hostCall(ctx context.Context, device, method string, params, out any) error {
	if c == nil || isNilValue(c.host.Host) {
		return errHostUnavailable
	}
	return c.host.Host.Call(ctx, device, method, params, out)
}

func (c *Component) claimSupervisorSettleLocked(k KeptMessage) func(context.Context) {
	if c == nil || c.host.claimSupervisorSettleLockedFn == nil {
		return func(context.Context) {}
	}
	if fn := c.host.claimSupervisorSettleLockedFn(k); fn != nil {
		return fn
	}
	return func(context.Context) {}
}

func (c *Component) markSupervisorSettleKept(r assistantwire.SessionRef, clientMsgID string, keepBy time.Time) {
	if c == nil || c.host.markSupervisorSettleKeptFn == nil {
		return
	}
	c.host.markSupervisorSettleKeptFn(r, clientMsgID, keepBy)
}

func (c *Component) reapSupervisorSettles(now time.Time) {
	if c == nil || c.host.reapSupervisorSettlesFn == nil {
		return
	}
	c.host.reapSupervisorSettlesFn(now)
}

func (c *Component) messageParams(ctx context.Context, p assistantwire.SendParams, owner bool) (map[string]any, error) {
	if c == nil || c.host.messageParamsFn == nil {
		return nil, errMessageParamsUnavailable
	}
	params, err := c.host.messageParamsFn(ctx, p, owner)
	if err != nil {
		return nil, err
	}
	if params == nil {
		params = map[string]any{}
	}
	return params, nil
}

func (c *Component) withOwnerRelayLater(ctx context.Context, machine, sid, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error) {
	if c == nil || c.host.withOwnerRelayLaterFn == nil {
		return nil, errOwnerRelayLaterUnavailable
	}
	done, err := c.host.withOwnerRelayLaterFn(ctx, machine, sid, clientMsgID, p, allowNewCarry)
	if err != nil {
		return nil, err
	}
	if done == nil {
		done = func(bool) {}
	}
	return done, nil
}

func (c *Component) drainQueued(machine, id string) {
	if c == nil || c.host.drainQueuedFn == nil {
		return
	}
	c.host.drainQueuedFn(machine, id)
}

func (c *Component) conversationAvailable(ctx context.Context, machine, id string) error {
	if c == nil || c.host.conversationAvailableFn == nil {
		return errConversationAvailabilityUnavailable
	}
	return c.host.conversationAvailableFn(ctx, machine, id)
}

func (c *Component) conversationDisabled(ctx context.Context, machine, session string) bool {
	if c == nil || c.host.conversationDisabledFn == nil {
		return false
	}
	return c.host.conversationDisabledFn(ctx, machine, session)
}

func (c *Component) appLang(ctx context.Context, lang string) i18n.Lang {
	return i18n.Lang(lang).Or(c.hostLang(ctx))
}

func (c *Component) computers() ports.Devices {
	if c == nil || c.host.computersOf == nil {
		return nil
	}
	v := c.host.computersOf()
	if isNilValue(v) {
		return nil
	}
	return v
}

func (c *Component) hub() ports.Hub {
	if c == nil || c.host.hubOf == nil {
		return nil
	}
	v := c.host.hubOf()
	if isNilValue(v) {
		return nil
	}
	return v
}

func (c *Component) forgetOwnerRelayLater(ctx context.Context, sid, clientMsgID string) {
	if c == nil || c.host.relaysOf == nil {
		return
	}
	if r := c.host.relaysOf(); r != nil {
		r.ForgetOwner(ctx, sid, clientMsgID)
	}
}

func (c *Component) relayLaterOwnerOutcome(ctx context.Context, sid, clientMsgID string, delivered bool) {
	if c == nil || c.host.relaysOf == nil {
		return
	}
	if r := c.host.relaysOf(); r != nil {
		r.OwnerOutcome(ctx, sid, clientMsgID, delivered)
	}
}

func (c *Component) voidHumanSend(session, id string) {
	if c == nil || session == "" || id == "" {
		return
	}
	if c.host.shareTurns != nil {
		c.host.shareTurns.Clear(session, id)
	}
	if c.host.humanSends != nil {
		c.host.humanSends.VoidSend(session, id)
	}
}

func (c *Component) logicalOwnerAction(w http.ResponseWriter, r *http.Request, sid, mid string, retry bool) bool {
	if c == nil {
		return false
	}
	if c.host.logicalOwnerActFn != nil {
		return c.host.logicalOwnerActFn(w, r, sid, mid, retry)
	}
	if c.host.logicalOf == nil {
		return false
	}
	if lh := c.host.logicalOf(); lh != nil {
		return lh.LogicalOwnerAction(w, r, sid, mid, retry)
	}
	return false
}

func (c *Component) logicalInputConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, bool, error) {
	if c == nil {
		return nil, false, nil
	}
	if c.host.logicalResolveFn != nil {
		conv, err := c.host.logicalResolveFn(ctx, machine, session)
		return conv, true, err
	}
	if c.host.logicalOf != nil {
		if lh := c.host.logicalOf(); lh != nil {
			conv, err := lh.LogicalInputConversation(ctx, machine, session)
			return conv, true, err
		}
	}
	return nil, false, nil
}

func (c *Component) logicalSwitchUnderWay(ctx context.Context, machine, id string) bool {
	if c == nil {
		return false
	}
	if c.host.logicalSwitchFn != nil {
		return c.host.logicalSwitchFn(ctx, machine, id)
	}
	st, ok := c.hostStore().(logicalhistory.LogicalConversationStore)
	if !ok {
		return false
	}
	var physical conversationhistory.Computers
	if c.host.logicalOf != nil {
		if lh := c.host.logicalOf(); lh != nil {
			physical = lh.PhysicalDevices()
		}
	}
	conv, err := conversationhistory.PhysicalConversation(ctx, st.LogicalConversation, conversationhistory.PhysicalAliases(physical, machine), id)
	return err == nil && conv != nil && !conv.Deleted && conv.Switch != nil && conv.Switch.Phase != "active"
}
