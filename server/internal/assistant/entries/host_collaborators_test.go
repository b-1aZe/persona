package entries

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestNilCollaboratorsFailClosed verifies that nil Component, zero Component, nil Host, typed-nil Host,
// omitted Options, explicit nil Options, explicit nil callbacks, callback returning nil filter, and
// callback returning typed-nil Hub never panic and strictly fail closed.
func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	var typedNilHost *fakeHost
	var typedNilHub *fakeHub

	entry := proto.AssistantEntry{ID: "entry-secret", OriginSpace: "health", Text: "sensitive"}
	params := proto.AssistantEntriesParams{Limit: 10}
	deliveriesRaw := json.RawMessage(`{"entry_ids":["entry-secret"]}`)

	variants := []struct {
		name string
		c    *Component
	}{
		{name: "nil_component", c: nil},
		{name: "zero_component", c: &Component{}},
		{name: "nil_host_omitted_options", c: New(nil)},
		{name: "typed_nil_host_omitted_options", c: New(typedNilHost)},
		{name: "live_host_omitted_options", c: New(platformtest.NewBase(t))},
		{name: "live_host_explicit_nil_option", c: New(platformtest.NewBase(t), nil)},
		{
			name: "live_host_all_nil_callbacks",
			c: New(
				platformtest.NewBase(t),
				WithOwnerMachine(nil),
				WithHub(nil),
				WithExtensionAccess(nil, nil),
			),
		},
		{
			name: "live_host_typed_nil_hub_and_nil_filter_return",
			c: New(
				platformtest.NewBase(t),
				WithOwnerMachine(func(context.Context) string { return "" }),
				WithHub(func() ports.Hub { return typedNilHub }),
				WithExtensionAccess(
					func(context.Context, string) context.Context { return nil },
					func(context.Context) func(proto.AssistantEntry) bool { return nil },
				),
			),
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.c

			// Host-backed helpers must be nil/typed-nil safe.
			if c.readyHost() == nil && c.store() != nil {
				t.Fatal("store() must be nil when host is nil or typed-nil")
			}
			c.logf("entries: ignored %s", "when unwired")
			c.handle("GET /api/v1/assistant/entries/ignored", func(http.ResponseWriter, *http.Request) {})
			c.SetNodeDialForTest(func(context.Context, any) ([]byte, error) {
				t.Fatal("localEntriesReader must not dial when OwnerMachine is unwired")
				return nil, nil
			})

			// OwnerMachine default fails closed to "" and rejects local personal read without dialing.
			if got := c.ownerMachine(ctx); got != "" {
				t.Fatalf("ownerMachine = %q, want empty", got)
			}
			if c.localEntriesReader(ctx) {
				t.Fatal("localEntriesReader must fail closed (false) when OwnerMachine is unwired")
			}

			// Hub default and typed-nil Hub return fail closed to nil and deny ReadAccess.
			if got := c.hub(); got != nil {
				t.Fatalf("hub() = %#v, want nil", got)
			}
			if allowed, personal := c.ReadAccess("example-reader"); allowed || personal {
				t.Fatalf("ReadAccess = (%v, %v), want (false, false)", allowed, personal)
			}

			// WithExtensionReader default preserves non-nil ctx and never returns nil.
			if got := c.withExtensionReader(ctx, "example-reader"); got != ctx {
				t.Fatalf("withExtensionReader(ctx) = %v, want original ctx", got)
			}
			if got := c.withExtensionReader(nil, "example-reader"); got == nil {
				t.Fatal("withExtensionReader(nil) must never return nil context")
			}

			// ExtensionHidesEntry default (unwired, nil callback, or nil returned filter) hides every entry.
			hides := c.extensionHidesEntry(ctx)
			if hides == nil || !hides(entry) || !hides(proto.AssistantEntry{}) {
				t.Fatal("extensionHidesEntry must fail closed (hide all entries)")
			}

			// Public API methods must never panic and fail closed when store/hub are unavailable.
			c.Routes()
			if c.DB() != nil {
				t.Fatal("DB() = non-nil on non-ledger store or nil host")
			}
			if _, err := c.List(ctx, params, true); err == nil {
				t.Fatal("List expected error without ledger store")
			}
			extCtx := assistantwire.WithEntriesReader(ctx, "example-reader")
			var re *rpc.Error
			if _, err := c.ExtensionEntries(extCtx, params); !errors.As(err, &re) || re.Code != "permission_denied" {
				t.Fatalf("ExtensionEntries(named reader) = %v, want permission_denied", err)
			}
			if _, err := c.ExtensionEntries(ctx, params); err == nil {
				t.Fatal("ExtensionEntries(unnamed reader) expected error without ledger store")
			}
			if _, err := c.MemoryDeliveries(extCtx, deliveriesRaw); err == nil {
				t.Fatal("MemoryDeliveries expected error without delivery store")
			}
		})
	}
}

// TestUnwiredCollaboratorsFailClosedWithLiveLedger verifies fail-closed enforcement end to end when
// a real ledger store is attached, ensuring unwired extension filters never leak entries and unwired
// hub/owner callbacks safely refuse reads and skip event publishing.
func TestUnwiredCollaboratorsFailClosedWithLiveLedger(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	publicEntry := proto.AssistantEntry{ID: "entry-public", OriginSpace: "work", Text: "work note"}
	personalEntry := proto.AssistantEntry{
		ID:          "entry-personal",
		OriginSpace: "health",
		Text:        "personal note",
		Scope:       proto.AssistantEntryScope{Personal: true},
	}
	store := &ledgerStore{MemStore: base.MemStore(), entries: []proto.AssistantEntry{publicEntry, personalEntry}}
	base.SetStore(store)

	t.Run("unwired ExtensionHidesEntry hides every entry on RPC and HTTP", func(t *testing.T) {
		hub := &fakeHub{reader: "example-reader", allowed: true, personal: true}
		c := New(
			base,
			WithHub(func() ports.Hub { return hub }),
		)
		// RPC path: reader is allowed by hub, but ExtensionHidesEntry is omitted -> hides all entries.
		extCtx := assistantwire.WithEntriesReader(ctx, "example-reader")
		out, err := c.ExtensionEntries(extCtx, proto.AssistantEntriesParams{Limit: 10})
		if err != nil {
			t.Fatalf("ExtensionEntries: %v", err)
		}
		if len(out.Entries) != 0 || out.HasMore {
			t.Fatalf("ExtensionEntries leaked entries when filter unwired: %+v", out)
		}

		// HTTP path with nil filter factory return -> hides all entries as well.
		base2 := platformtest.NewBase(t)
		base2.SetStore(store)
		c2 := New(
			base2,
			WithHub(func() ports.Hub { return hub }),
			WithExtensionAccess(nil, func(context.Context) func(proto.AssistantEntry) bool { return nil }),
		)
		c2.Routes()
		mux := http.NewServeMux()
		for _, pattern := range base2.Patterns() {
			mux.HandleFunc(pattern, base2.Route(pattern))
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/entries", nil)
		req.Header.Set(assistantwire.RoleHeader, "extension")
		req.Header.Set(assistantwire.ExtensionHeader, "example-reader")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/assistant/entries status = %d, body = %s", w.Code, w.Body.String())
		}
		got := decode[proto.AssistantEntriesResult](t, w)
		if len(got.Entries) != 0 || got.HasMore {
			t.Fatalf("HTTP extension read leaked entries when filter returned nil: %+v", got)
		}
	})

	t.Run("unwired OwnerMachine refuses personal access even when node ping would succeed", func(t *testing.T) {
		hub := &fakeHub{reader: "example-reader", allowed: true, personal: false}
		c := New(
			base,
			WithHub(func() ports.Hub { return hub }),
			WithExtensionAccess(nil, func(context.Context) func(proto.AssistantEntry) bool {
				return func(proto.AssistantEntry) bool { return false }
			}),
		)
		dialCalled := false
		c.dial = func(context.Context, any) ([]byte, error) {
			dialCalled = true
			return []byte(`{"ok":true,"machine_id":"computer-example"}`), nil
		}
		extCtx := assistantwire.WithEntriesReader(ctx, "example-reader")
		out, err := c.ExtensionEntries(extCtx, proto.AssistantEntriesParams{Limit: 10})
		if err != nil {
			t.Fatalf("ExtensionEntries: %v", err)
		}
		if dialCalled {
			t.Fatal("node dial must not run when OwnerMachine is unwired")
		}
		if !slices.Equal(idsOf(out.Entries), []string{"entry-public"}) {
			t.Fatalf("entries = %v, want only non-personal entry-public", idsOf(out.Entries))
		}
	})

	t.Run("typed-nil Hub refuses ReadAccess and safely skips EntriesEvent on markEntryWrong", func(t *testing.T) {
		var typedNilHub *fakeHub
		base3 := platformtest.NewBase(t)
		st3 := &ledgerStore{MemStore: base3.MemStore(), entries: []proto.AssistantEntry{publicEntry}}
		base3.SetStore(st3)
		c := New(base3, WithHub(func() ports.Hub { return typedNilHub }))
		if allowed, personal := c.ReadAccess("example-reader"); allowed || personal {
			t.Fatalf("ReadAccess(typed-nil hub) = (%v, %v), want (false, false)", allowed, personal)
		}
		marked, err := c.markEntryWrong(ctx, "entry-public")
		if err != nil {
			t.Fatalf("markEntryWrong with typed-nil hub: %v", err)
		}
		if marked.Status != "wrong" || marked.Supersedes != "entry-public" {
			t.Fatalf("marked = %+v, want wrong copy superseding entry-public", marked)
		}
		if len(base3.Logs()) != 0 {
			t.Fatalf("unexpected logs for typed-nil hub: %v", base3.Logs())
		}
	})
}

// TestWiredCollaboratorsDelegateDirectly verifies dynamic late-bound delegation for OwnerMachine, Hub,
// WithExtensionReader, and ExtensionHidesEntry, including post-New hub/owner mutation.
func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	e1 := proto.AssistantEntry{ID: "e1", OriginSpace: "work", Text: "first"}
	e2 := proto.AssistantEntry{ID: "e2", OriginSpace: "health", Text: "second", Scope: proto.AssistantEntryScope{Personal: true}}
	store := &ledgerStore{MemStore: base.MemStore(), entries: []proto.AssistantEntry{e1, e2}}
	base.SetStore(store)

	// Start with nil hub and empty owner to verify lazy per-call evaluation (matching Service.hub set after New).
	var liveOwner string
	var liveHub ports.Hub
	type tagKey struct{}
	var seenReaders []string
	var filterCalls []string

	c := New(
		base,
		WithOwnerMachine(func(context.Context) string { return liveOwner }),
		WithHub(func() ports.Hub { return liveHub }),
		WithExtensionAccess(
			func(ctx context.Context, ext string) context.Context {
				seenReaders = append(seenReaders, ext)
				return context.WithValue(ctx, tagKey{}, ext)
			},
			func(ctx context.Context) func(proto.AssistantEntry) bool {
				reader, _ := ctx.Value(tagKey{}).(string)
				return func(e proto.AssistantEntry) bool {
					filterCalls = append(filterCalls, reader+":"+string(e.ID))
					return e.ID == "e1"
				}
			},
		),
	)
	c.dial = func(context.Context, any) ([]byte, error) {
		return []byte(`{"ok":true,"machine_id":"machine-after-new"}`), nil
	}

	// Before hub/owner are set, ReadAccess and localEntriesReader fail closed.
	if allowed, personal := c.ReadAccess("ext-a"); allowed || personal {
		t.Fatalf("ReadAccess before hub set = (%v, %v), want (false, false)", allowed, personal)
	}
	if c.localEntriesReader(ctx) {
		t.Fatal("localEntriesReader before owner set = true, want false")
	}

	// Mutate hub and owner after New; the component must observe the new values on subsequent calls.
	hub := &fakeHub{reader: "ext-a", allowed: true, personal: false}
	liveHub = hub
	liveOwner = "machine-after-new"

	if allowed, personal := c.ReadAccess("ext-a"); !allowed || personal {
		t.Fatalf("ReadAccess after hub set = (%v, %v), want (true, false)", allowed, personal)
	}
	if !c.localEntriesReader(ctx) {
		t.Fatal("localEntriesReader after owner set = false, want true")
	}

	extCtx := assistantwire.WithEntriesReader(ctx, "ext-a")
	out, err := c.ExtensionEntries(extCtx, proto.AssistantEntriesParams{Limit: 10})
	if err != nil {
		t.Fatalf("ExtensionEntries: %v", err)
	}
	if !slices.Equal(idsOf(out.Entries), []string{"e2"}) {
		t.Fatalf("ExtensionEntries ids = %v, want [e2]", idsOf(out.Entries))
	}
	if !slices.Equal(seenReaders, []string{"ext-a"}) {
		t.Fatalf("WithExtensionReader calls = %v, want [ext-a]", seenReaders)
	}
	if !slices.Equal(filterCalls, []string{"ext-a:e1", "ext-a:e2"}) {
		t.Fatalf("ExtensionHidesEntry calls = %v, want [ext-a:e1 ext-a:e2]", filterCalls)
	}

	// markEntryWrong publishes through the late-bound hub.
	marked, err := c.markEntryWrong(ctx, "e1")
	if err != nil {
		t.Fatalf("markEntryWrong: %v", err)
	}
	wantEvent := hubEvent{
		name: assistantwire.EventAssistantEntriesChanged,
		params: assistantwire.AssistantEntriesChanged{
			ID:       "e1",
			RecordID: string(marked.ID),
			Status:   "wrong",
			Personal: false,
		},
	}
	if !reflect.DeepEqual(hub.events, []hubEvent{wantEvent}) {
		t.Fatalf("hub events = %+v, want [%+v]", hub.events, wantEvent)
	}
}
