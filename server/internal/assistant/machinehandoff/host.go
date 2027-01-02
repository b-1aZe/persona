// Package machinehandoff moves the owner's agents to another of the owner's computers as one background job (POST
// /api/v1/assistant/machine-handoffs, assistantwire.MachineHandoffRequest): it checks the request and the two
// computers, saves the job as a feed item of the main conversation, and its loop moves each agent with the owner's
// to-do handoff, keeping the item's summary up to date until every agent has moved, failed or is unconfirmed. It
// moved out of the root package as one component (docs/server/architecture.md "The assistant root package"): it
// reaches the rest of the assistant only through its Host and construction-time Options, and the root reaches it only
// through its exported names. The to-do book, the main conversation and the to-do handoff itself stay in the root.
//
//persona:layer application
package machinehandoff

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errMainChatUnavailable        = errors.New("machinehandoff: main conversation collaborator unavailable")
	errEnsureTodosUnavailable     = errors.New("machinehandoff: ensure todos collaborator unavailable")
	errAppendFeedItemUnavailable  = errors.New("machinehandoff: append feed item collaborator unavailable")
	errHandoffByOpUnavailable     = errors.New("machinehandoff: handoff lookup collaborator unavailable")
	errExecuteHandoffUnavailable  = errors.New("machinehandoff: execute handoff collaborator unavailable")
	executeHandoffUnavailableCode = "handoff_unavailable"
)

// Host is what the machine handoff takes from the assistant platform: its shared base, routes, and session lookup
// (docs/server/architecture.md "The assistant root package"). Machine equivalence, feed writing/broadcasting, and
// to-do handoff collaborators are wired at construction via explicit Options (failing closed when omitted or nil).
type Host interface {
	platform.Base
	platform.Routes
	platform.SessionLookup
}

// Option configures direct collaborators on Component at construction time.
type Option func(*Component)

// WithWake wires the Service's channel that wakes the background handoff loop.
func WithWake(ch chan struct{}) Option {
	return func(c *Component) { c.wake = ch }
}

// WithMainChat wires the main conversation owner directly (*mainchat.Chat) so handoff jobs reserve the main
// conversation without routing through Host.
func WithMainChat(fn func() *mainchat.Chat) Option {
	return func(c *Component) { c.mainChatOf = fn }
}

// WithMachineMatcher wires whether two machine IDs refer to the same computer.
// Omitting it or passing nil defaults strictly to a == b.
func WithMachineMatcher(same func(a, b string) bool) Option {
	return func(c *Component) { c.sameMachineFn = same }
}

// WithFeed wires the main-conversation feed writer and change broadcaster:
//   - appendItem: appends an item of kind to conversation's feed (omitted/nil fails closed with an error);
//   - broadcast: notifies clients that an item of conversation's feed changed (omitted/nil is a safe no-op).
func WithFeed(
	appendItem func(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error),
	broadcast func(ctx context.Context, conversation string, item assistantwire.FeedItem),
) Option {
	return func(c *Component) {
		c.appendFeedItemFn = appendItem
		c.broadcastFeedItemFn = broadcast
	}
}

// WithTodoHandoff wires the to-do book and owner to-do handoff collaborators:
//   - ensureLoaded: loads the to-do book (omitted/nil fails closed with an error);
//   - handoffTodo: resolves the open to-do owned by (machine, session) (omitted/nil fails closed as ("", "", false));
//   - byOp: looks up a to-do's handoff record by operation ID (omitted/nil fails closed with an error);
//   - execute: executes an owner to-do handoff (omitted/nil fails closed with a failure error code and non-nil error).
func WithTodoHandoff(
	ensureLoaded func(ctx context.Context) error,
	handoffTodo func(machine, session string) (id, title string, ok bool),
	byOp func(ctx context.Context, todoID, operationID string) (*assistantwire.TodoContextHandoff, error),
	execute func(ctx context.Context, todoID, opID, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error),
) Option {
	return func(c *Component) {
		c.ensureTodosLoadedFn = ensureLoaded
		c.handoffTodoFn = handoffTodo
		c.handoffByOpFn = byOp
		c.executeHandoffFn = execute
	}
}

// Component is the machine handoff. It holds no state of its own (the loop's wake channel is the Service's, wired via
// WithWake), so the root makes one on each use.
type Component struct {
	host       Host
	wake       chan struct{}
	mainChatOf func() *mainchat.Chat

	sameMachineFn       func(a, b string) bool
	appendFeedItemFn    func(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error)
	broadcastFeedItemFn func(ctx context.Context, conversation string, item assistantwire.FeedItem)
	ensureTodosLoadedFn func(ctx context.Context) error
	handoffTodoFn       func(machine, session string) (id, title string, ok bool)
	handoffByOpFn       func(ctx context.Context, todoID, operationID string) (*assistantwire.TodoContextHandoff, error)
	executeHandoffFn    func(ctx context.Context, todoID, opID, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error)

	// Package-internal test hook for main conversation reservation; nil in production.
	reserveMainHook func(ctx context.Context) (string, error)
}

// New is the machine handoff on h with its construction-time collaborators.
// Typed-nil Hosts are normalized to nil, and any omitted or nil collaborator fails closed.
func New(h Host, opts ...Option) *Component {
	if isNilValue(h) {
		h = nil
	}
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) hasHost() bool {
	return c != nil && !isNilValue(c.host)
}

func (c *Component) hostStore() platform.Store {
	if !c.hasHost() {
		return nil
	}
	st := c.host.Store()
	if isNilValue(st) {
		return nil
	}
	return st
}

func (c *Component) hostHandle(pattern string, fn http.HandlerFunc) {
	if !c.hasHost() {
		return
	}
	c.host.Handle(pattern, fn)
}

func (c *Component) hostLogf(format string, args ...any) {
	if !c.hasHost() {
		return
	}
	c.host.Logf(format, args...)
}

func (c *Component) hostDeviceList(ctx context.Context) []assistantwire.Device {
	if !c.hasHost() {
		return nil
	}
	return c.host.DeviceList(ctx)
}

func (c *Component) hostDevice(ctx context.Context, id string) (assistantwire.Device, bool) {
	if !c.hasHost() {
		return assistantwire.Device{}, false
	}
	return c.host.Device(ctx, id)
}

func (c *Component) hostDecoratedSession(machine, sid string) (proto.Session, bool) {
	if !c.hasHost() {
		return proto.Session{}, false
	}
	return c.host.DecoratedSession(machine, sid)
}

func (c *Component) sameMachine(a, b string) bool {
	if c == nil || c.sameMachineFn == nil {
		return a == b
	}
	return c.sameMachineFn(a, b)
}

func (c *Component) ensureTodosLoaded(ctx context.Context) error {
	if c == nil || c.ensureTodosLoadedFn == nil {
		return errEnsureTodosUnavailable
	}
	return c.ensureTodosLoadedFn(ctx)
}

func (c *Component) handoffTodo(machine, session string) (string, string, bool) {
	if c == nil || c.handoffTodoFn == nil {
		return "", "", false
	}
	return c.handoffTodoFn(machine, session)
}

func (c *Component) appendFeedItem(ctx context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error) {
	if c == nil || c.appendFeedItemFn == nil {
		return assistantwire.FeedItem{}, false, errAppendFeedItemUnavailable
	}
	return c.appendFeedItemFn(ctx, id, once, conversation, kind, ref, body, at)
}

func (c *Component) broadcastFeedItem(ctx context.Context, conversation string, item assistantwire.FeedItem) {
	if c == nil || c.broadcastFeedItemFn == nil {
		return
	}
	c.broadcastFeedItemFn(ctx, conversation, item)
}

func (c *Component) handoffByOp(ctx context.Context, todoID, operationID string) (*assistantwire.TodoContextHandoff, error) {
	if c == nil || c.handoffByOpFn == nil {
		return nil, errHandoffByOpUnavailable
	}
	return c.handoffByOpFn(ctx, todoID, operationID)
}

func (c *Component) executeHandoff(ctx context.Context, todoID, opID, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error) {
	if c == nil || c.executeHandoffFn == nil {
		return nil, executeHandoffUnavailableCode, errExecuteHandoffUnavailable
	}
	return c.executeHandoffFn(ctx, todoID, opID, target, source)
}

func (c *Component) reserveMain(ctx context.Context) (string, error) {
	if c == nil {
		return "", errMainChatUnavailable
	}
	if c.reserveMainHook != nil {
		return c.reserveMainHook(ctx)
	}
	if c.mainChatOf == nil {
		return "", errMainChatUnavailable
	}
	mc := c.mainChatOf()
	if mc == nil {
		return "", errMainChatUnavailable
	}
	return mc.ReserveMain(ctx)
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
