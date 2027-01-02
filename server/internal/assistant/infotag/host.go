// Package infotag tags the assistant's conversations with the information categories they carry (#13246,
// docs/assistant/health.md "Information categories"): a conversation's categories (its track's default categories and
// what was tagged since, which only the user takes away), the tagging of each turn after it ends by the info.tag use,
// with the answers kept and the failures capped (infotagcap), the wait a send settles (infotagwait), and the tagging of
// a text on its way out. It moved out of the root package as one component (docs/server/architecture.md "The
// assistant root package"): it reaches the rest of the assistant only through its Host and construction-time
// collaborators, and the root reaches it only through its exported names.
//
//persona:layer application
package infotag

import (
	"context"
	"errors"
	"reflect"

	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/infotagwait"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errHostUnavailable   = errors.New("infotag host unavailable")
	errModelsUnavailable = errors.New("infotag models unavailable")
)

// Host is what the tagging takes from the rest of the assistant beyond its construction-time collaborators: the
// platform's base and a session as the apps get it (SessionLookup's DecoratedSession, for the turn it reads)
// (docs/server/architecture.md "The assistant root package"). kernel/assembly implements it over platform.Base and
// platform.SessionLookup.
type Host interface {
	platform.Base
	platform.SessionLookup
}

// Option configures construction-time collaborators on a Component.
type Option func(*Component)

// Component is the information tagging. It holds no state of its own (the answers and the waits are the Service's,
// handed over at construction), so the root makes one on each use.
type Component struct {
	host Host

	answersBook *infotagcap.Cache
	waitingBook *infotagwait.Book

	categoriesFn        func() ([]string, int)
	conversationSpaceFn func(context.Context, string) (string, bool)
	trackFloorFn        func(context.Context, string) ([]string, bool)
	trackFocusFn        func(context.Context, string) ([]string, []string, bool)
	modelsFn            func() *models.Component
}

// New is the information tagging on h with optional construction-time collaborators. A typed-nil Host is normalized
// to nil, and any omitted or nil collaborator fails closed.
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

// WithBooks wires the tagging answer/failure cache and turn-wait book kept by the Service:
//   - answers: kept tagging answers and per-conversation failure book (nil skips caching/cap safely without panicking);
//   - waiting: conversations whose latest turn waits to be tagged (nil makes waits fail closed / no-op without panicking).
func WithBooks(answers *infotagcap.Cache, waiting *infotagwait.Book) Option {
	return func(c *Component) {
		c.answersBook = answers
		c.waitingBook = waiting
	}
}

// WithTracks wires the category catalogue and track/space lookup collaborators:
//   - categories: known information categories in order and their schema version (nil returns (nil, 0));
//   - conversationSpace: conversation sid's track and whether it could be told (nil fails closed to ("", false));
//   - trackFloor: track's default categories and whether the track is registered (nil fails closed to (nil, false),
//     which downstream callers treat as an unknown/sensitive track);
//   - trackFocus: track's default categories and effective tag_focus (nil returns (nil, nil, false)).
func WithTracks(
	categories func() ([]string, int),
	conversationSpace func(context.Context, string) (string, bool),
	trackFloor func(context.Context, string) ([]string, bool),
	trackFocus func(context.Context, string) ([]string, []string, bool),
) Option {
	return func(c *Component) {
		c.categoriesFn = categories
		c.conversationSpaceFn = conversationSpace
		c.trackFloorFn = trackFloor
		c.trackFocusFn = trackFocus
	}
}

// WithModels wires the models component lookup used for the info.tag purpose.
// When omitted, nil, or returning nil, model calls fail closed without issuing a request or panicking.
func WithModels(fn func() *models.Component) Option {
	return func(c *Component) {
		c.modelsFn = fn
	}
}

func (c *Component) hostBase() Host {
	if c == nil || isNilValue(c.host) {
		return nil
	}
	return c.host
}

func (c *Component) hostStore() platform.Store {
	h := c.hostBase()
	if h == nil {
		return nil
	}
	return h.Store()
}

func (c *Component) hostLogf(format string, args ...any) {
	if h := c.hostBase(); h != nil {
		h.Logf(format, args...)
	}
}

func (c *Component) hostCall(ctx context.Context, device, method string, params, out any) error {
	h := c.hostBase()
	if h == nil {
		return errHostUnavailable
	}
	return h.Call(ctx, device, method, params, out)
}

func (c *Component) hostDecoratedSession(machine, sid string) (proto.Session, bool) {
	h := c.hostBase()
	if h == nil {
		return proto.Session{}, false
	}
	return h.DecoratedSession(machine, sid)
}

func (c *Component) hostSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	h := c.hostBase()
	if h == nil {
		return proto.Session{}, false
	}
	return h.Session(ctx, machine, sid)
}

func (c *Component) answers() *infotagcap.Cache {
	if c == nil {
		return nil
	}
	return c.answersBook
}

func (c *Component) waiting() *infotagwait.Book {
	if c == nil {
		return nil
	}
	return c.waitingBook
}

func (c *Component) categories() ([]string, int) {
	if c == nil || c.categoriesFn == nil {
		return nil, 0
	}
	return c.categoriesFn()
}

func (c *Component) conversationSpace(ctx context.Context, sid string) (string, bool) {
	if c == nil || c.conversationSpaceFn == nil {
		return "", false
	}
	return c.conversationSpaceFn(ctx, sid)
}

func (c *Component) trackFloor(ctx context.Context, space string) ([]string, bool) {
	if c == nil || c.trackFloorFn == nil {
		return nil, false
	}
	return c.trackFloorFn(ctx, space)
}

func (c *Component) trackFocus(ctx context.Context, space string) ([]string, []string, bool) {
	if c == nil || c.trackFocusFn == nil {
		return nil, nil, false
	}
	return c.trackFocusFn(ctx, space)
}

func (c *Component) models() *models.Component {
	if c == nil || c.modelsFn == nil {
		return nil
	}
	return c.modelsFn()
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
