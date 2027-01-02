// Package entries is the memory ledger's API (#7891, docs/assistant/health.md "Memory by scene"): the owner's list of
// the ledger's entries and an extension's list, filtered by its trust and category grants (scene 6, #13548), on GET
// /api/v1/assistant/entries and in the assistant.entries.list RPC answer; the owner's wrong mark on POST
// /api/v1/assistant/entries/{id}/wrong and its change notice to the hub; an extension's memory deliveries
// (assistant.memory_deliveries.list); the hub's live read grant; and the same-machine proof a personal read takes. It
// moved out of the root package as one component (docs/server/architecture.md "The assistant root package"): it
// reaches the rest of the assistant only through its Host, and the root reaches it only through its exported names.
// The extension trust and its rules stay in the root (extension_trust.go); the card decisions and the entries tool
// are internal/assistant/entrysources.
//
//persona:layer application
package entries

import (
	"context"
	"net/http"
	"reflect"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the ledger's API takes from the rest of the assistant (docs/server/architecture.md "The assistant root
// package"): the shared platform base and HTTP route mux. The root *Service satisfies Host directly; owner-machine,
// hub, and extension-access callbacks are wired at construction time via Options.
type Host interface {
	platform.Base
	platform.Routes
}

// Option configures construction-time collaborators on a Component.
type Option func(*Component)

// WithOwnerMachine wires the owner-machine lookup callback used by local co-location proofs.
// Omitting it or passing a nil callback fails closed: ownerMachine returns "" so personal reads are denied.
func WithOwnerMachine(fn func(ctx context.Context) string) Option {
	return func(c *Component) {
		c.ownerMachineFn = fn
	}
}

// WithHub wires the live hub lookup callback used for live read-grant checks and change notifications.
// Omitting it or passing a nil callback (or returning a nil/typed-nil Hub) fails closed: hub returns nil.
func WithHub(fn func() ports.Hub) Option {
	return func(c *Component) {
		c.hubFn = fn
	}
}

// WithExtensionAccess wires the reading-extension context decorator and per-listing entry-hiding filter factory.
// Omitting it or passing nil callbacks fails closed: withExtensionReader returns ctx unchanged (or context.Background()
// if ctx is nil), and extensionHidesEntry returns a filter that hides every entry.
func WithExtensionAccess(
	withExtensionReader func(ctx context.Context, ext string) context.Context,
	extensionHidesEntry func(ctx context.Context) func(proto.AssistantEntry) bool,
) Option {
	return func(c *Component) {
		c.withExtensionReaderFn = withExtensionReader
		c.extensionHidesEntryFn = extensionHidesEntry
	}
}

// Component is the ledger's API on its Host.
type Component struct {
	host Host
	// dial reaches the node on this machine through the same user's socket; nil is nodeclient.DialInterruptible.
	dial                  func(context.Context, any) ([]byte, error)
	ownerMachineFn        func(ctx context.Context) string
	hubFn                 func() ports.Hub
	withExtensionReaderFn func(ctx context.Context, ext string) context.Context
	extensionHidesEntryFn func(ctx context.Context) func(proto.AssistantEntry) bool
}

// New is the ledger's API on h.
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

func (c *Component) readyHost() Host {
	if c == nil || isNilValue(c.host) {
		return nil
	}
	return c.host
}

func (c *Component) store() platform.Store {
	h := c.readyHost()
	if h == nil {
		return nil
	}
	return h.Store()
}

func (c *Component) logf(format string, args ...any) {
	if h := c.readyHost(); h != nil {
		h.Logf(format, args...)
	}
}

func (c *Component) handle(pattern string, fn http.HandlerFunc) {
	if h := c.readyHost(); h != nil {
		h.Handle(pattern, fn)
	}
}

func (c *Component) ownerMachine(ctx context.Context) string {
	if c == nil || c.ownerMachineFn == nil {
		return ""
	}
	return c.ownerMachineFn(ctx)
}

func (c *Component) hub() ports.Hub {
	if c == nil || c.hubFn == nil {
		return nil
	}
	h := c.hubFn()
	if isNilValue(h) {
		return nil
	}
	return h
}

func (c *Component) withExtensionReader(ctx context.Context, ext string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if c == nil || c.withExtensionReaderFn == nil {
		return ctx
	}
	if next := c.withExtensionReaderFn(ctx, ext); next != nil {
		return next
	}
	return ctx
}

func hideAllEntries(proto.AssistantEntry) bool { return true }

func (c *Component) extensionHidesEntry(ctx context.Context) func(proto.AssistantEntry) bool {
	if c == nil || c.extensionHidesEntryFn == nil {
		return hideAllEntries
	}
	hides := c.extensionHidesEntryFn(ctx)
	if hides == nil {
		return hideAllEntries
	}
	return hides
}
