package infotag

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/infotagcap"
	"github.com/nwverse/persona/server/internal/assistant/infotagwait"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	var typedNilHost *platformtest.FakeBase
	var nilComp *Component
	zeroComp := &Component{}
	nilHostComp := New(nil)
	typedNilHostComp := New(typedNilHost)
	omittedOptsComp := New(platformtest.NewBase(t))
	explicitNilOptsComp := New(
		platformtest.NewBase(t),
		nil,
		WithBooks(nil, nil),
		WithTracks(nil, nil, nil, nil),
		WithModels(nil),
	)
	nilModelsReturnComp := New(
		platformtest.NewBase(t),
		WithModels(func() *models.Component { return nil }),
	)

	cases := []struct {
		name    string
		comp    *Component
		nilHost bool
	}{
		{name: "nil_component", comp: nilComp, nilHost: true},
		{name: "zero_component", comp: zeroComp, nilHost: true},
		{name: "nil_host", comp: nilHostComp, nilHost: true},
		{name: "typed_nil_host", comp: typedNilHostComp, nilHost: true},
		{name: "omitted_options", comp: omittedOptsComp},
		{name: "explicit_nil_options_and_callbacks", comp: explicitNilOptsComp},
		{name: "nil_models_getter", comp: nilModelsReturnComp},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.comp

			if known, version := c.categories(); known != nil || version != 0 {
				t.Fatalf("categories() = (%v, %d), want (nil, 0)", known, version)
			}
			if space, known := c.conversationSpace(ctx, "c-main"); space != "" || known {
				t.Fatalf("conversationSpace() = (%q, %v), want (\"\", false)", space, known)
			}
			if floor, registered := c.trackFloor(ctx, ""); floor != nil || registered {
				t.Fatalf("trackFloor(\"\") = (%v, %v), want (nil, false)", floor, registered)
			}
			if floor, registered := c.trackFloor(ctx, "health"); floor != nil || registered {
				t.Fatalf("trackFloor(\"health\") = (%v, %v), want (nil, false)", floor, registered)
			}
			if defs, focus, ok := c.trackFocus(ctx, "health"); defs != nil || focus != nil || ok {
				t.Fatalf("trackFocus() = (%v, %v, %v), want (nil, nil, false)", defs, focus, ok)
			}
			if got := c.models(); got != nil {
				t.Fatalf("models() = %v, want nil", got)
			}
			if got := c.answers(); got != nil {
				t.Fatalf("answers() = %v, want nil", got)
			}
			if got := c.waiting(); got != nil {
				t.Fatalf("waiting() = %v, want nil", got)
			}

			if tc.nilHost {
				if got := c.hostStore(); got != nil {
					t.Fatalf("hostStore() = %v, want nil", got)
				}
				c.hostLogf("safe no-op %s", "log")
				if err := c.hostCall(ctx, "m1", assistantwire.DeviceSessionItems, nil, nil); err == nil {
					t.Fatal("hostCall() = nil, want non-nil error")
				}
				if sess, ok := c.hostDecoratedSession("m1", "s1"); ok || sess.SessionID != "" {
					t.Fatalf("hostDecoratedSession() = (%+v, %v), want zero/false", sess, ok)
				}
				if sess, ok := c.hostSession(ctx, "m1", "s1"); ok || sess.SessionID != "" {
					t.Fatalf("hostSession() = (%+v, %v), want zero/false", sess, ok)
				}
			}

			if cats, tagged, ok := c.CategoryState(ctx, "c-main"); len(cats) != 0 || tagged || ok {
				t.Fatalf("CategoryState = (%v, %v, %v), want (empty, false, false)", cats, tagged, ok)
			}
			if cats, tagged, ok := c.CategoryStateIn(ctx, "c-main", "", true); len(cats) != 0 || tagged || ok {
				t.Fatalf("CategoryStateIn = (%v, %v, %v), want (empty, false, false)", cats, tagged, ok)
			}
			if c.PendingClear(ctx, "c-main") {
				t.Fatal("PendingClear = true, want false")
			}
			if c.ConfirmedClear(ctx, "c-main") {
				t.Fatal("ConfirmedClear = true, want false")
			}
			if got := c.Focus(ctx, "health"); got != nil {
				t.Fatalf("Focus = %v, want nil", got)
			}
			if floor, covered := c.covers(ctx, "c-main", nil); floor != nil || covered {
				t.Fatalf("covers = (%v, %v), want (nil, false)", floor, covered)
			}
			if err := c.TagConversation(ctx, "c-main", []string{"health"}, ByModel, "m"); err != nil {
				t.Fatalf("TagConversation = %v, want nil", err)
			}
			if err := c.keepTurnTags(ctx, "c-main", []string{"health"}); err != nil {
				t.Fatalf("keepTurnTags = %v, want nil", err)
			}
			if _, err := c.Tag(ctx, "hello", []string{"health"}, time.Second); err == nil {
				t.Fatal("Tag = nil error, want non-nil error")
			}
			if cats, known, cliSkipped, err := c.ExitTag(ctx, "hello", "c-main", "", time.Second, true); len(cats) != 0 || known || cliSkipped || err != nil {
				t.Fatalf("ExitTag = (%v, %v, %v, %v), want (empty, false, false, nil)", cats, known, cliSkipped, err)
			}
			if cats, known, err := c.KBWriteTag(ctx, "hello", "c-main", "", time.Second, true); len(cats) != 0 || known || err != nil {
				t.Fatalf("KBWriteTag = (%v, %v, %v), want (empty, false, nil)", cats, known, err)
			}
			c.TurnStart(ctx, "m1", "c-main")
			c.TurnSettled(ctx, "m1", "c-main")
			_ = c.Latest("m1", "c-main", time.Second)(ctx)
		})
	}
}

func TestPartialWiringFailsClosedWithoutPanic(t *testing.T) {
	ctx := t.Context()

	t.Run("registered_track_without_models_fails_closed", func(t *testing.T) {
		base := platformtest.NewBase(t)
		store := &fakeStore{MemStore: &platformtest.MemStore{}, rows: map[string][]db.InfoCategory{}}
		base.SetStore(store)
		base.SetSessions("m1", proto.Session{SessionID: "c-main", Assistant: true, Status: proto.StatusIdle})
		base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceSessionItems {
				return map[string]any{"items": []proto.Item{
					{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Bank invoice due."},
					{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Noted."},
					{ID: "d1", Role: "system", Kind: "turn_duration"},
				}}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})

		c := New(
			base,
			WithTracks(
				func() ([]string, int) { return fakeCategories, 1 },
				func(context.Context, string) (string, bool) { return "", true },
				func(_ context.Context, space string) ([]string, bool) { return nil, space == "" },
				nil,
			),
		)

		if settled := c.Latest("m1", "c-main", time.Second)(ctx); settled {
			t.Fatal("Latest without Models collaborator must fail closed (settled=false)")
		}
		if _, err := c.Tag(ctx, "Bank invoice due.", nil, time.Second); err == nil {
			t.Fatal("Tag without Models collaborator must return a non-nil error")
		}
		if _, known, cliSkipped, err := c.ExitTag(ctx, "Bank invoice due.", "c-main", "", time.Second, true); err == nil || !known || cliSkipped {
			t.Fatalf("ExitTag without Models collaborator = (known=%v, cliSkipped=%v, err=%v), want (true, false, non-nil)", known, cliSkipped, err)
		}
		if _, known, err := c.KBWriteTag(ctx, "Bank invoice due.", "c-main", "", time.Second, true); known || err == nil {
			t.Fatalf("KBWriteTag without Models collaborator = (known=%v, err=%v), want (false, non-nil)", known, err)
		}
	})

	t.Run("waiting_only_without_tracks_or_answers_fails_closed", func(t *testing.T) {
		base := platformtest.NewBase(t)
		store := &fakeStore{
			MemStore: &platformtest.MemStore{},
			rows: map[string][]db.InfoCategory{
				"c-main": {{Ref: "c-main", Category: NoneTagged, By: ByModel}},
			},
		}
		base.SetStore(store)
		waiting := &infotagwait.Book{}
		waiting.Set("c-main", true)

		c := New(base, WithBooks(nil, waiting))
		if c.PendingClear(ctx, "c-main") {
			t.Fatal("PendingClear without track collaborators must fail closed (false)")
		}
		if c.ConfirmedClear(ctx, "c-main") {
			t.Fatal("ConfirmedClear without track collaborators must fail closed (false)")
		}
	})

	t.Run("models_wired_without_answers_cache_still_tags_without_panic", func(t *testing.T) {
		base := platformtest.NewBase(t)
		store := &fakeStore{MemStore: &platformtest.MemStore{}, rows: map[string][]db.InfoCategory{}}
		base.SetStore(store)
		base.SetSessions("m1", proto.Session{SessionID: "c-main", Assistant: true, Status: proto.StatusIdle})
		base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceSessionItems {
				return map[string]any{"items": []proto.Item{
					{ID: "u1", Role: "user", Kind: proto.KindText, Text: "My bank invoice is due."},
					{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Noted."},
					{ID: "d1", Role: "system", Kind: "turn_duration"},
				}}, nil
			}
			return nil, assistantwire.ErrNoDevice
		})
		model := &countingModel{}
		srv := httptest.NewServer(model)
		t.Cleanup(srv.Close)
		hello := base.Hello(ctx)
		hello.Models.AI.BaseURL, hello.Models.AI.APIKey, hello.Models.AI.Model = srv.URL, "fixture-key", "qa-tagger"
		base.SetHello(hello)
		mc := models.New(&infoCoolModelsHost{base: base})

		c := New(
			base,
			WithBooks(nil, nil),
			WithTracks(
				func() ([]string, int) { return fakeCategories, 1 },
				func(context.Context, string) (string, bool) { return "", true },
				func(_ context.Context, space string) ([]string, bool) { return nil, space == "" },
				nil,
			),
			WithModels(func() *models.Component { return mc }),
		)

		if settled := c.Latest("m1", "c-main", time.Second)(ctx); !settled {
			t.Fatal("Latest with wired Models and nil Answers cache must settle without panicking")
		}
		if cats, tagged, ok := c.CategoryState(ctx, "c-main"); !ok || !tagged || !slices.Equal(cats, []string{"finance"}) {
			t.Fatalf("CategoryState after nil-cache Latest = (%v, tagged=%v, ok=%v), want ([finance], true, true)", cats, tagged, ok)
		}
	})

	t.Run("typed_nil_host_with_wired_collaborators_does_not_panic", func(t *testing.T) {
		var typedNilHost *platformtest.FakeBase
		var spaceCalls, floorCalls, focusCalls, catCalls, modelCalls atomic.Int32
		answers := &infotagcap.Cache{}
		waiting := &infotagwait.Book{}
		waiting.Set("c-health", true)

		c := New(
			typedNilHost,
			WithBooks(answers, waiting),
			WithTracks(
				func() ([]string, int) {
					catCalls.Add(1)
					return fakeCategories, 3
				},
				func(_ context.Context, sid string) (string, bool) {
					spaceCalls.Add(1)
					return "health", sid == "c-health"
				},
				func(_ context.Context, space string) ([]string, bool) {
					floorCalls.Add(1)
					if space == "health" {
						return []string{"health"}, true
					}
					return nil, false
				},
				func(_ context.Context, space string) ([]string, []string, bool) {
					focusCalls.Add(1)
					if space == "health" {
						return []string{"health"}, []string{"finance"}, true
					}
					return nil, nil, false
				},
			),
			WithModels(func() *models.Component {
				modelCalls.Add(1)
				return nil
			}),
		)

		if cats, tagged, ok := c.CategoryState(ctx, "c-health"); !ok || tagged || !slices.Equal(cats, []string{"health"}) {
			t.Fatalf("CategoryState on typed-nil host = (%v, %v, %v), want ([health], false, true)", cats, tagged, ok)
		}
		if focus := c.Focus(ctx, "health"); !slices.Equal(focus, []string{"finance", "health"}) {
			t.Fatalf("Focus on typed-nil host = %v, want [finance health]", focus)
		}
		if _, err := c.Tag(ctx, "hello", nil, time.Second); err == nil {
			t.Fatal("Tag with nil model return must fail closed")
		}
		c.TurnSettled(ctx, "m1", "c-health")
		if spaceCalls.Load() == 0 || floorCalls.Load() == 0 || focusCalls.Load() == 0 || catCalls.Load() == 0 || modelCalls.Load() == 0 {
			t.Fatalf("expected all collaborators called: space=%d floor=%d focus=%d cat=%d model=%d",
				spaceCalls.Load(), floorCalls.Load(), focusCalls.Load(), catCalls.Load(), modelCalls.Load())
		}
	})
}

func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	base := platformtest.NewBase(t)
	store := &fakeStore{
		MemStore: &platformtest.MemStore{},
		rows: map[string][]db.InfoCategory{
			"c-main": {{Ref: "c-main", Category: NoneTagged, By: ByModel}},
		},
	}
	base.SetStore(store)

	var (
		gotSpaceSid   string
		gotFloorSpace string
		gotFocusSpace string
		catCalls      int
		modelCalls    int
	)
	answers := &infotagcap.Cache{}
	waiting := &infotagwait.Book{}
	waiting.Set("c-main", true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"categories\":[\"work\"]}"}]}`))
	}))
	t.Cleanup(srv.Close)
	hello := base.Hello(ctx)
	hello.Models.AI.BaseURL, hello.Models.AI.APIKey, hello.Models.AI.Model = srv.URL, "fixture-key", "qa-tagger"
	base.SetHello(hello)
	mc := models.New(&infoCoolModelsHost{base: base})

	c := New(
		base,
		WithBooks(answers, waiting),
		WithTracks(
			func() ([]string, int) {
				catCalls++
				return fakeCategories, 42
			},
			func(_ context.Context, sid string) (string, bool) {
				gotSpaceSid = sid
				if sid == "c-main" {
					return "", true
				}
				return "health", true
			},
			func(_ context.Context, space string) ([]string, bool) {
				gotFloorSpace = space
				if space == "" {
					return nil, true
				}
				return []string{"health"}, space == "health"
			},
			func(_ context.Context, space string) ([]string, []string, bool) {
				gotFocusSpace = space
				if space == "health" {
					return []string{"health"}, []string{"finance"}, true
				}
				return nil, nil, false
			},
		),
		WithModels(func() *models.Component {
			modelCalls++
			return mc
		}),
	)

	if !c.PendingClear(ctx, "c-main") {
		t.Fatal("PendingClear(c-main) = false, want true")
	}
	if gotSpaceSid != "c-main" || gotFloorSpace != "" {
		t.Fatalf("ConversationSpace/TrackFloor args = (%q, %q), want (\"c-main\", \"\")", gotSpaceSid, gotFloorSpace)
	}
	if focus := c.Focus(ctx, "health"); !slices.Equal(focus, []string{"finance", "health"}) || gotFocusSpace != "health" {
		t.Fatalf("Focus(health) = %v (arg %q), want [finance health]", focus, gotFocusSpace)
	}
	cats, err := c.Tag(ctx, "Deploy the release.", []string{"work"}, time.Second)
	if err != nil || !slices.Equal(cats, []string{"work"}) {
		t.Fatalf("Tag = (%v, %v), want ([work], nil)", cats, err)
	}
	if catCalls == 0 || modelCalls == 0 {
		t.Fatalf("expected categories and models delegated: catCalls=%d modelCalls=%d", catCalls, modelCalls)
	}
	// Second Tag call should hit the wired answers cache without invoking the HTTP server again.
	srv.Close()
	cached, err := c.Tag(ctx, "Deploy the release.", []string{"work"}, time.Second)
	if err != nil || !slices.Equal(cached, []string{"work"}) {
		t.Fatalf("cached Tag = (%v, %v), want ([work], nil)", cached, err)
	}
}
