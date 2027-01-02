package captures

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

type typedNilStoreHost struct {
	*platformtest.FakeBase
	st platform.Store
}

func (h *typedNilStoreHost) Store() platform.Store { return h.st }

type ptrTrack struct {
	slug  string
	title string
}

func (p *ptrTrack) Slug() string  { return p.slug }
func (p *ptrTrack) Title() string { return p.title }

type customLangLocHost struct {
	*platformtest.FakeBase
	lang i18n.Lang
	loc  *time.Location
}

func (h *customLangLocHost) Lang(context.Context) i18n.Lang          { return h.lang }
func (h *customLangLocHost) Location(context.Context) *time.Location { return h.loc }

// TestNilAndTypedNilCollaboratorsFailClosed verifies that nil Component, zero Component, struct-literal
// typed-nil Host, New(nil), New(typedNil), typed-nil Store, omitted Options, explicit nil Option, nil callbacks,
// and callbacks returning a typed-nil Track never panic and strictly fail closed.
func TestNilAndTypedNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	var typedNilHost *platformtest.FakeBase
	var typedNilStore *readerOnlyStore
	var typedNilTrack *ptrTrack
	var typedNilWriter *httptest.ResponseRecorder

	variants := []struct {
		name string
		c    *Component
	}{
		{name: "nil_component", c: nil},
		{name: "zero_component", c: &Component{}},
		{name: "struct_literal_typed_nil_host", c: &Component{host: typedNilHost}},
		{name: "new_nil_host", c: New(nil)},
		{name: "new_typed_nil_host", c: New(typedNilHost)},
		{name: "typed_nil_store_omitted_options", c: New(&typedNilStoreHost{FakeBase: platformtest.NewBase(t), st: typedNilStore})},
		{name: "live_host_omitted_options", c: New(platformtest.NewBase(t))},
		{name: "live_host_nil_option", c: New(platformtest.NewBase(t), nil)},
		{
			name: "live_host_all_nil_callbacks",
			c: New(
				platformtest.NewBase(t),
				WithTrack(nil),
				WithNormalCategories(nil),
				WithUserOnly(nil),
			),
		},
		{
			name: "live_host_typed_nil_track_return",
			c: New(
				platformtest.NewBase(t),
				WithTrack(func(context.Context, string) (Track, bool) { return typedNilTrack, true }),
				WithNormalCategories(nil),
				WithUserOnly(nil),
			),
		},
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.c

			if !c.hasHost() {
				if c.hostStore() != nil {
					t.Fatal("hostStore() must be nil when host is nil or typed-nil")
				}
				if got := c.hostLang(ctx); got != i18n.En {
					t.Fatalf("hostLang() = %q, want %q", got, i18n.En)
				}
				if got := c.hostLocation(ctx); got != time.UTC {
					t.Fatalf("hostLocation() = %v, want UTC", got)
				}
			}
			if tc.name == "typed_nil_store_omitted_options" && c.hostStore() != nil {
				t.Fatal("hostStore() must normalize typed-nil platform.Store to nil")
			}

			// Nil-safe logging and route registration.
			c.hostLogf("captures: ignored %s", tc.name)
			c.hostHandle("GET /api/v1/assistant/captures/ignored", func(http.ResponseWriter, *http.Request) {})
			c.Routes()

			// Track fails closed to (nil, false), including when callback returns a typed-nil Track.
			if tr, ok := c.track(ctx, "qa-plain"); ok || tr != nil {
				t.Fatalf("track() = (%#v, %v), want (nil, false)", tr, ok)
			}

			// NormalCategories fails closed to (nil, false).
			if cats, ok := c.normalCategories([]string{"finance"}); ok || cats != nil {
				t.Fatalf("normalCategories() = (%v, %v), want (nil, false)", cats, ok)
			}

			// UserOnly fails closed to false and writes 403 when w is non-nil (and never panics on nil/typed-nil w).
			req := httptest.NewRequest(http.MethodGet, "/api/v1/assistant/captures", nil)
			if c.userOnly(nil, req) {
				t.Fatal("userOnly(nil, req) must fail closed (false)")
			}
			if c.userOnly(typedNilWriter, req) {
				t.Fatal("userOnly(typedNilWriter, req) must fail closed (false)")
			}
			rec := httptest.NewRecorder()
			if c.userOnly(rec, req) {
				t.Fatal("userOnly(rec, req) must fail closed (false)")
			}
			if rec.Code != http.StatusForbidden {
				t.Fatalf("userOnly(rec, req) status = %d, want 403", rec.Code)
			}

			// HTTP list and export fail closed with 403 Forbidden.
			listRec := httptest.NewRecorder()
			c.captureList(listRec, req)
			if listRec.Code != http.StatusForbidden {
				t.Fatalf("captureList status = %d, want 403", listRec.Code)
			}
			exportRec := httptest.NewRecorder()
			c.captureExport(exportRec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/captures/export", nil))
			if exportRec.Code != http.StatusForbidden {
				t.Fatalf("captureExport status = %d, want 403", exportRec.Code)
			}

			// BriefLines safely returns nil without a reader store.
			if lines := c.BriefLines(ctx, i18n.En, now.Add(-time.Hour)); len(lines) != 0 {
				t.Fatalf("BriefLines = %q, want empty", lines)
			}
		})
	}
}

// TestUnwiredCollaboratorsFailClosedEndToEnd verifies end-to-end behavior with a live reader store
// when individual collaborator options are omitted or nil:
//   - Without WithUserOnly, GET /api/v1/assistant/captures and /export strictly answer 403 Forbidden without leaking rows.
//   - Without WithTrack, BriefLines falls back to the track slug rather than panicking.
//   - Without WithNormalCategories, captureCategories fails closed (treating rows as untagged/sensitive so Briefing never leaks sensitive rows).
func TestUnwiredCollaboratorsFailClosedEndToEnd(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	st := &readerOnlyStore{
		caps: []captureswire.Capture{
			{
				ID: "cap_plain", ClientID: "c1", Source: assistantwire.CaptureSourceShareIOS,
				Kind: assistantwire.CaptureKindText, Text: "Reading list", Status: assistantwire.CaptureFiled,
				CreatedAt: now, UpdatedAt: now,
				Sort:    []byte(`{"title":"Reading list"}`),
				FiledTo: []byte(`{"kind":"space_file","track":"qa-plain","ref":"inbox/read.md"}`),
			},
			{
				ID: "cap_money", ClientID: "c2", Source: assistantwire.CaptureSourceShareIOS,
				Kind: assistantwire.CaptureKindText, Text: "Budget", Status: assistantwire.CaptureFiled,
				CreatedAt: now, UpdatedAt: now,
				Sort:    []byte(`{"title":"Budget"}`),
				FiledTo: []byte(`{"kind":"space_file","track":"qa-plain","ref":"inbox/budget.md"}`),
			},
		},
		tags: map[string][]db.InfoCategory{
			"cap_plain": {{Category: infotag.NoneTagged}},
			"cap_money": {{Category: "finance"}},
		},
	}

	t.Run("omitted WithUserOnly refuses list and export with 403", func(t *testing.T) {
		mux := http.NewServeMux()
		c := New(muxHost{readerOnlyHost: readerOnlyHost{st: st}, mux: mux},
			WithTrack(testTrack),
			WithNormalCategories(testNormalCategories),
		)
		c.Routes()

		for _, path := range []string{"/api/v1/assistant/captures", "/api/v1/assistant/captures/export"} {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("GET %s without WithUserOnly = %d, want 403; body=%s", path, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "cap_plain") || strings.Contains(rec.Body.String(), "Reading list") {
				t.Fatalf("GET %s leaked capture rows on 403: %s", path, rec.Body.String())
			}
		}
	})

	t.Run("omitted WithTrack falls back to track slug in BriefLines", func(t *testing.T) {
		c := New(readerOnlyHost{st: st}, WithNormalCategories(testNormalCategories), WithUserOnly(testAllowUserOnly))
		lines := c.BriefLines(ctx, i18n.En, now.Add(-time.Hour))
		want := []string{
			i18n.T(i18n.En, "assistant-captures.filed", i18n.Args{"track": "qa-plain", "title": "Reading list"}),
			i18n.T(i18n.En, "assistant-captures.count", i18n.Args{"count": 1}),
		}
		if !slices.Equal(lines, want) {
			t.Fatalf("BriefLines without Track = %q, want %q", lines, want)
		}
	})

	t.Run("omitted WithNormalCategories fails closed as sensitive in BriefLines", func(t *testing.T) {
		mux := http.NewServeMux()
		c := New(muxHost{readerOnlyHost: readerOnlyHost{st: st}, mux: mux}, WithTrack(testTrack), WithUserOnly(testAllowUserOnly))
		c.Routes()

		// Without a category normalizer, sensitivity cannot be verified, so BriefLines counts both rows without naming titles/tracks.
		lines := c.BriefLines(ctx, i18n.En, now.Add(-time.Hour))
		want := []string{
			i18n.T(i18n.En, "assistant-captures.count", i18n.Args{"count": 2}),
		}
		if !slices.Equal(lines, want) {
			t.Fatalf("BriefLines without NormalCategories = %q, want %q", lines, want)
		}

		// List and export still succeed when WithUserOnly allows the request, with rows marked untagged.
		listRec := httptest.NewRecorder()
		mux.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/captures", nil))
		if listRec.Code != http.StatusOK {
			t.Fatalf("GET list = %d %s, want 200", listRec.Code, listRec.Body.String())
		}
		var list assistantwire.Captures
		if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil || len(list.Captures) != 2 {
			t.Fatalf("GET list decode: err=%v len=%d", err, len(list.Captures))
		}
		for _, row := range list.Captures {
			if row.Tagged || len(row.Categories) != 0 {
				t.Fatalf("row %s without NormalCategories: tagged=%v cats=%v, want false and []", row.ID, row.Tagged, row.Categories)
			}
		}
		exportRec := httptest.NewRecorder()
		mux.ServeHTTP(exportRec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/captures/export", nil))
		if exportRec.Code != http.StatusOK || strings.Count(exportRec.Body.String(), "\n") != 2 {
			t.Fatalf("GET export = %d lines=%d", exportRec.Code, strings.Count(exportRec.Body.String(), "\n"))
		}
	})
}

// TestWiredCollaboratorsDelegateDirectly verifies that all construction-time collaborator Options and
// platform.Base/platform.Routes host helpers delegate directly without losing arguments or results.
func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	tokyo := time.FixedZone("JST", 9*3600)

	// Verify hostLang and hostLocation fallback and delegation.
	emptyLangLoc := New(&customLangLocHost{FakeBase: platformtest.NewBase(t), lang: "", loc: nil})
	if got := emptyLangLoc.hostLang(ctx); got != i18n.En {
		t.Fatalf("empty hostLang = %q, want %q", got, i18n.En)
	}
	if got := emptyLangLoc.hostLocation(ctx); got != time.UTC {
		t.Fatalf("nil hostLocation = %v, want UTC", got)
	}
	customHost := New(&customLangLocHost{FakeBase: platformtest.NewBase(t), lang: i18n.Ja, loc: tokyo})
	if got := customHost.hostLang(ctx); got != i18n.Ja {
		t.Fatalf("delegated hostLang = %q, want %q", got, i18n.Ja)
	}
	if got := customHost.hostLocation(ctx); got != tokyo {
		t.Fatalf("delegated hostLocation = %v, want %v", got, tokyo)
	}

	// Verify Track, NormalCategories, and UserOnly delegate end-to-end across HTTP and BriefLines.
	st := &readerOnlyStore{
		caps: []captureswire.Capture{
			{
				ID: "cap_plain", ClientID: "c1", Source: assistantwire.CaptureSourceShareIOS,
				Kind: assistantwire.CaptureKindText, Text: "Reading list", Status: assistantwire.CaptureFiled,
				CreatedAt: now, UpdatedAt: now,
				Sort:    []byte(`{"title":"Reading list"}`),
				FiledTo: []byte(`{"kind":"space_file","track":"qa-plain","ref":"inbox/read.md"}`),
			},
			{
				ID: "cap_money", ClientID: "c2", Source: assistantwire.CaptureSourceShareIOS,
				Kind: assistantwire.CaptureKindText, Text: "Budget", Status: assistantwire.CaptureFiled,
				CreatedAt: now, UpdatedAt: now,
				Sort:    []byte(`{"title":"Budget"}`),
				FiledTo: []byte(`{"kind":"space_file","track":"qa-plain","ref":"inbox/budget.md"}`),
			},
		},
		tags: map[string][]db.InfoCategory{
			"cap_plain": {{Category: infotag.NoneTagged}},
			"cap_money": {{Category: "finance"}, {Category: "unknown"}},
		},
	}

	var trackSlugs []string
	var normCalls int
	var userOnlyCalls int

	mux := http.NewServeMux()
	c := New(
		muxHost{readerOnlyHost: readerOnlyHost{st: st}, mux: mux},
		WithTrack(func(_ context.Context, slug string) (Track, bool) {
			trackSlugs = append(trackSlugs, slug)
			return &ptrTrack{slug: slug, title: "QA plain"}, slug == "qa-plain"
		}),
		WithNormalCategories(func(cats []string) ([]string, bool) {
			normCalls++
			return testNormalCategories(cats)
		}),
		WithUserOnly(func(w http.ResponseWriter, r *http.Request) bool {
			userOnlyCalls++
			return true
		}),
	)
	c.Routes()

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/assistant/captures", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET list = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var list assistantwire.Captures
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	byID := map[string]assistantwire.Capture{}
	for _, row := range list.Captures {
		byID[string(row.ID)] = row
	}
	if !slices.Equal(byID["cap_money"].Categories, []string{"finance"}) {
		t.Fatalf("cap_money categories = %v, want [finance]", byID["cap_money"].Categories)
	}

	lines := c.BriefLines(ctx, i18n.En, now.Add(-time.Hour))
	wantLines := []string{
		i18n.T(i18n.En, "assistant-captures.filed", i18n.Args{"track": "QA plain", "title": "Reading list"}),
		i18n.T(i18n.En, "assistant-captures.count", i18n.Args{"count": 1}),
	}
	if !slices.Equal(lines, wantLines) {
		t.Fatalf("BriefLines = %q, want %q", lines, wantLines)
	}
	if !slices.Equal(trackSlugs, []string{"qa-plain"}) {
		t.Fatalf("trackSlugs = %v, want [qa-plain]", trackSlugs)
	}
	if normCalls < 2 {
		t.Fatalf("normalCategories calls = %d, want >= 2", normCalls)
	}
	if userOnlyCalls != 1 {
		t.Fatalf("userOnly calls = %d, want 1", userOnlyCalls)
	}
}
