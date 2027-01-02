package captures

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host is what the Core READ plane of quick capture takes from the rest of the assistant: the shared platform base
// (durable store for the neutral Reader and info-category projection, log, user's language and time zone) and HTTP
// route registration. The root *Service satisfies Host directly; track lookup, category normalization, and full-access
// admission are wired at construction time via Options.
//
// This is the historical read plane (#13502): GET /api/v1/assistant/captures and BriefLines stay in Core so that
// when the optional captures module (internal/modules/captures) is switched off or built out, existing
// assistant_captures rows remain readable with byte-for-byte the same redaction. The write/sort plane's wider Host
// lives in internal/captureshost.
type Host interface {
	platform.Base
	platform.Routes
}

// Track is a registered track as the read plane reads it (only the briefing names its title).
type Track interface {
	Slug() string
	Title() string
}

// Option configures construction-time collaborators on a Component.
type Option func(*Component)

// WithTrack wires the registered-track lookup used when rendering briefing lines.
// Omitting it or passing nil fails closed to (nil, false).
func WithTrack(fn func(ctx context.Context, slug string) (Track, bool)) Option {
	return func(c *Component) {
		c.trackFn = fn
	}
}

// WithNormalCategories wires the information-category normalizer used for list and briefing projections.
// Omitting it or passing nil fails closed to (nil, false).
func WithNormalCategories(fn func(cats []string) (out []string, ok bool)) Option {
	return func(c *Component) {
		c.normalCategoriesFn = fn
	}
}

// WithUserOnly wires the full-access admission gate for HTTP history and export routes.
// Omitting it or passing nil fails closed: returns false and writes 403 Forbidden when w is non-nil.
func WithUserOnly(fn func(w http.ResponseWriter, r *http.Request) bool) Option {
	return func(c *Component) {
		c.userOnlyFn = fn
	}
}

// Component is the Core read plane on a Host. It is stateless: the root makes one on each use.
type Component struct {
	host               Host
	trackFn            func(ctx context.Context, slug string) (Track, bool)
	normalCategoriesFn func(cats []string) (out []string, ok bool)
	userOnlyFn         func(w http.ResponseWriter, r *http.Request) bool
}

// New is the Core read plane on h with its construction-time collaborators.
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

// Device is re-exported for the root adapter's read-side signatures if needed.
type Device = assistantwire.Device

var errUserOnlyUnavailable = errors.New("only the user changes this, in the app")

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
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

func (c *Component) hostLogf(format string, args ...any) {
	if !c.hasHost() {
		return
	}
	c.host.Logf(format, args...)
}

func (c *Component) hostLang(ctx context.Context) i18n.Lang {
	if !c.hasHost() {
		return i18n.En
	}
	if lang := c.host.Lang(ctx); lang != "" {
		return lang
	}
	return i18n.En
}

func (c *Component) hostLocation(ctx context.Context) *time.Location {
	if !c.hasHost() {
		return time.UTC
	}
	if loc := c.host.Location(ctx); loc != nil {
		return loc
	}
	return time.UTC
}

func (c *Component) hostHandle(pattern string, fn http.HandlerFunc) {
	if !c.hasHost() {
		return
	}
	c.host.Handle(pattern, fn)
}

func (c *Component) track(ctx context.Context, slug string) (Track, bool) {
	if c == nil || c.trackFn == nil {
		return nil, false
	}
	tr, ok := c.trackFn(ctx, slug)
	if !ok || isNilValue(tr) {
		return nil, false
	}
	return tr, true
}

func (c *Component) normalCategories(cats []string) ([]string, bool) {
	if c == nil || c.normalCategoriesFn == nil {
		return nil, false
	}
	return c.normalCategoriesFn(cats)
}

func (c *Component) userOnly(w http.ResponseWriter, r *http.Request) bool {
	if c == nil || c.userOnlyFn == nil {
		if !isNilValue(w) {
			apierr.Write(w, http.StatusForbidden, errUserOnlyUnavailable)
		}
		return false
	}
	return c.userOnlyFn(w, r)
}
