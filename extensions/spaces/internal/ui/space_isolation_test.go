package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

// Replaying a space-scoped mutation whose space was already deleted must never
// fall back to another space and silently delete or edit it.
func TestStaleSpaceMutationsNeverFallBackToAnotherSpace(t *testing.T) {
	st := storeWith(t, true, "project", "project")
	a := newApp(st)

	var keepID, dropID string
	if err := st.View(func(b *kernel.Base) error {
		keepID, dropID = b.Spaces[0].ID, b.Spaces[1].ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// First drop deletes dropID cleanly using its bound target action ID.
	first := act(t, a, state{S: dropID, F: "space"}, "drop:"+dropID, nil)
	if !strings.HasPrefix(first.Toast, "已删除") {
		t.Fatalf("first drop toast = %q", first.Toast)
	}
	snapshot := baseJSON(t, st)

	// Replaying drop or any other space-scoped mutation against deleted dropID
	// must refuse without touching keepID.
	cases := []struct {
		name   string
		st     state
		action string
		values map[string]string
	}{
		{"double-tap drop", state{S: dropID, F: "space"}, "drop:" + dropID, nil},
		{"bare drop on stale space", state{S: dropID, F: "space"}, "drop", nil},
		{"stale save", state{S: dropID, F: "space"}, "save", map[string]string{"name": "Hijacked", "about": "Wrong"}},
		{"stale quick add", state{S: dropID, T: "task", F: "new"}, "add", map[string]string{"title": "Wrong task"}},
		{"stale typenew", state{S: dropID, D: "+"}, "typenew", map[string]string{"t_key": "extra", "t_name": "Extra"}},
		{"stale typeset", state{S: dropID, D: "task", F: "name"}, "typeset", map[string]string{"t_name": "Renamed"}},
		{"stale typedrop", state{S: dropID, D: "task"}, "typedrop", nil},
		{"stale propnew", state{S: dropID, D: "task", F: "new:text"}, "propnew:text", map[string]string{"p_key": "extra", "p_name": "Extra"}},
		{"stale cardsave", state{S: dropID, D: "task", F: "card"}, "cardsave", map[string]string{"c_lead": "=title"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := act(t, a, tc.st, tc.action, tc.values)
			if res.Toast != errMissingSpace.Error() {
				t.Fatalf("%s toast = %q, want %q", tc.name, res.Toast, errMissingSpace.Error())
			}
			if got := baseJSON(t, st); got != snapshot {
				t.Fatalf("%s mutated surviving space %s", tc.name, keepID)
			}
			if got := decode(t, res.View); got != (state{S: keepID}) {
				t.Fatalf("%s fallback render state = %+v, want clean overview %+v", tc.name, got, state{S: keepID})
			}
		})
	}

	// Creating a brand-new space does not target the deleted space and still works.
	created := act(t, a, state{S: dropID, C: "blank"}, "create:blank", map[string]string{"name": "Fresh"})
	if created.Toast != "已创建「Fresh」" {
		t.Fatalf("create from stale S toast = %q", created.Toast)
	}
}

// Submitting a delete confirmation modal for space A after the page refreshed
// onto surviving space B must never delete space B; the confirmation action
// must bind the confirmed space ID and reject missing or mismatched targets.
func TestStaleDeleteConfirmationNeverDeletesRefreshedSpace(t *testing.T) {
	st := storeWith(t, true, "project", "project", "reading")
	a := newApp(st)

	var spaceA, spaceB, spaceC string
	if err := st.View(func(b *kernel.Base) error {
		spaceA, spaceB, spaceC = b.Spaces[0].ID, b.Spaces[1].ID, b.Spaces[2].ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The rendered delete button in space A's settings fold must bind spaceA.
	v := drawPage(t, a, state{S: spaceA, F: "space"}, 6)
	var dropActionID string
	for _, sec := range v.Sections {
		for _, it := range sec.Items {
			if it.Type == wire.ComponentButton && it.Role == wire.ButtonRoleDestructive && it.Action != nil {
				dropActionID = it.Action.ID
			}
		}
	}
	if dropActionID != "drop:"+spaceA {
		t.Fatalf("rendered delete button action ID = %q, want %q", dropActionID, "drop:"+spaceA)
	}

	// Delete space A from another session; surviving spaces B and C remain.
	if res := act(t, a, state{S: spaceA, F: "space"}, dropActionID, nil); !strings.HasPrefix(res.Toast, "已删除") {
		t.Fatalf("delete space A toast = %q", res.Toast)
	}
	snapshot := baseJSON(t, st)

	// Web client refreshed onto space B, then user clicked Confirm on the stale
	// space A modal (or submitted a bare or mismatched drop action).
	cases := []struct {
		name   string
		st     state
		action string
		wantS  string
	}{
		{"stale space A modal submitted from refreshed space B", state{S: spaceB}, dropActionID, spaceB},
		{"stale space A modal submitted from space B settings fold", state{S: spaceB, F: "space"}, dropActionID, spaceB},
		{"bare drop without target ID on space B", state{S: spaceB, F: "space"}, "drop", spaceB},
		{"mismatched live target space C submitted from space B", state{S: spaceB, F: "space"}, "drop:" + spaceC, spaceB},
		{"stale space A modal submitted with empty state S", state{}, dropActionID, spaceB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := act(t, a, tc.st, tc.action, nil)
			if res.Toast != errMissingSpace.Error() {
				t.Fatalf("%s toast = %q, want %q", tc.name, res.Toast, errMissingSpace.Error())
			}
			if got := baseJSON(t, st); got != snapshot {
				t.Fatalf("%s mutated surviving spaces", tc.name)
			}
			if got := decode(t, res.View); got != (state{S: tc.wantS}) {
				t.Fatalf("%s fallback state = %+v, want %+v", tc.name, got, state{S: tc.wantS})
			}
		})
	}
}

// Rendering or invoking space-scoped read actions with a deleted space's state
// must never carry tabs, search queries, schema editors, or open folds onto a
// surviving space.
func TestStaleSpaceRendersAndReadActionsNeverCarryOverSubstate(t *testing.T) {
	st := storeWith(t, true, "project", "project")
	a := newApp(st)

	var keepID, dropID, keepEntity string
	if err := st.View(func(b *kernel.Base) error {
		keepID, dropID = b.Spaces[0].ID, b.Spaces[1].ID
		keepEntity = b.Spaces[0].Entities[0].ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if res := act(t, a, state{S: dropID, F: "space"}, "drop:"+dropID, nil); !strings.HasPrefix(res.Toast, "已删除") {
		t.Fatalf("drop toast = %q", res.Toast)
	}
	snapshot := baseJSON(t, st)

	renderCases := []struct {
		name string
		st   state
		want state
	}{
		{"stale space settings fold", state{S: dropID, F: "space"}, state{S: keepID}},
		{"stale schema editor with fold", state{S: dropID, D: "task", F: "name"}, state{S: keepID}},
		{"stale type tab with search and quick-add fold", state{S: dropID, T: "task", V: 1, Q: "alpha", N: 2, F: "new"}, state{S: keepID}},
		{"stale space preserves create flow", state{S: dropID, C: "blank"}, state{S: keepID, C: "blank"}},
	}
	for _, tc := range renderCases {
		t.Run("render_"+tc.name, func(t *testing.T) {
			v := drawPage(t, a, tc.st, 6)
			if got := decode(t, v); got != tc.want {
				t.Fatalf("render(%+v) state = %+v, want %+v", tc.st, got, tc.want)
			}
		})
	}

	readCases := []struct {
		name   string
		st     state
		action string
		values map[string]string
	}{
		{"stale schema fold", state{S: dropID, D: "task"}, "fold:name", nil},
		{"stale space settings fold", state{S: dropID}, "fold:space", nil},
		{"stale quick-add fold", state{S: dropID, T: "task"}, "fold:new", nil},
		{"stale tab switch", state{S: dropID}, "tab:task", nil},
		{"stale view switch", state{S: dropID, T: "task"}, "view:0", nil},
		{"stale search", state{S: dropID, T: "task"}, "search", map[string]string{"q": "alpha"}},
		{"stale more", state{S: dropID, T: "task"}, "more", nil},
	}
	for _, tc := range readCases {
		t.Run("read_"+tc.name, func(t *testing.T) {
			res := act(t, a, tc.st, tc.action, tc.values)
			if res.Toast != errMissingSpace.Error() {
				t.Fatalf("%s toast = %q, want %q", tc.name, res.Toast, errMissingSpace.Error())
			}
			if got := decode(t, res.View); got != (state{S: keepID}) {
				t.Fatalf("%s state = %+v, want clean overview %+v", tc.name, got, state{S: keepID})
			}
		})
	}

	// Cross-space entity fold action must also fail closed without opening the target entity.
	crossFold := act(t, a, state{S: dropID, E: keepEntity}, "fold:edit", nil)
	if crossFold.Toast != errCrossSpaceEntity.Error() {
		t.Fatalf("cross-space fold toast = %q, want %q", crossFold.Toast, errCrossSpaceEntity.Error())
	}
	if got := decode(t, crossFold.View); got != (state{S: keepID}) {
		t.Fatalf("cross-space fold state = %+v, want clean overview %+v", got, state{S: keepID})
	}

	// Space-independent navigation actions remain available from a deleted space's state.
	if got := decode(t, act(t, a, state{S: dropID}, "space:"+keepID, nil).View); got != (state{S: keepID}) {
		t.Fatalf("explicit space switch state = %+v, want %+v", got, state{S: keepID})
	}
	if got := decode(t, act(t, a, state{S: dropID}, "new", nil).View); got != (state{S: keepID, C: pickSlot}) {
		t.Fatalf("new from stale S state = %+v, want %+v", got, state{S: keepID, C: pickSlot})
	}
	if got := decode(t, act(t, a, state{S: dropID, C: "blank"}, "cancel", nil).View); got != (state{S: keepID}) {
		t.Fatalf("cancel from stale S state = %+v, want %+v", got, state{S: keepID})
	}
	if res := act(t, a, state{S: dropID, D: "task"}, "back", nil); !res.Pop {
		t.Fatalf("back from stale S did not pop: %+v", res)
	}

	if got := baseJSON(t, st); got != snapshot {
		t.Fatalf("read actions mutated surviving space %s", keepID)
	}
}

// When E is explicitly set but the entity has been deleted while its space
// still exists, detail-page fold actions must fail closed with a toast and
// clear E, J, and F rather than leaving F=edit behind.
func TestDeletedEntityFoldRefusesAndClearsState(t *testing.T) {
	st := storeWith(t, true, "project")
	a := newApp(st)

	var spID, entID string
	if err := st.View(func(b *kernel.Base) error {
		spID = b.Spaces[0].ID
		entID = b.Spaces[0].Entities[0].ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if res := act(t, a, state{S: spID, E: entID}, "delete", nil); !strings.HasPrefix(res.Toast, "已删除") {
		t.Fatalf("delete entity toast = %q", res.Toast)
	}
	snapshot := baseJSON(t, st)

	for _, tc := range []struct {
		name   string
		st     state
		action string
		want   state
	}{
		{"fold edit on deleted entity", state{S: spID, E: entID}, "fold:edit", state{S: spID}},
		{"fold derive on deleted entity", state{S: spID, E: entID, F: "edit"}, "fold:derive", state{S: spID}},
		{"fold edit with type tab kept", state{S: spID, T: "task", E: entID}, "fold:edit", state{S: spID, T: "task"}},
		{"itinerary open on deleted entity", state{S: spID, E: entID}, "itinerary:open", state{S: spID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := act(t, a, tc.st, tc.action, nil)
			if res.Toast != errMissingEntity.Error() {
				t.Fatalf("%s toast = %q, want %q", tc.name, res.Toast, errMissingEntity.Error())
			}
			if got := decode(t, res.View); got != tc.want {
				t.Fatalf("%s state = %+v, want %+v", tc.name, got, tc.want)
			}
		})
	}
	if got := baseJSON(t, st); got != snapshot {
		t.Fatal("deleted entity read actions mutated store")
	}
}

func actLocale(t *testing.T, a *App, st state, action, locale string) *wire.ActionResult {
	t.Helper()
	req := &ext.UIRequest{UIParams: wire.UIParams{
		UIVersion: 6,
		Locale:    locale,
		State:     ext.EncodeState(st),
		Action:    action,
	}}
	res, err := a.Act(context.Background(), req)
	if err != nil {
		t.Fatalf("Act(%s, %s): %v", action, locale, err)
	}
	return res
}

// Stale-space, cross-space, and missing-entity refusal toasts must respect
// en, zh-Hans, and ja request locales.
func TestLocalizedStaleAndCrossSpaceToasts(t *testing.T) {
	st := storeWith(t, true, "project", "project")
	a := newApp(st)

	var keepID, dropID, keepEnt, dropEnt string
	if err := st.View(func(b *kernel.Base) error {
		keepID, dropID = b.Spaces[0].ID, b.Spaces[1].ID
		keepEnt = b.Spaces[0].Entities[0].ID
		dropEnt = b.Spaces[0].Entities[1].ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if res := act(t, a, state{S: dropID, F: "space"}, "drop:"+dropID, nil); !strings.HasPrefix(res.Toast, "已删除") {
		t.Fatalf("drop space toast = %q", res.Toast)
	}
	if res := act(t, a, state{S: keepID, E: dropEnt}, "delete", nil); !strings.HasPrefix(res.Toast, "已删除") {
		t.Fatalf("delete entity toast = %q", res.Toast)
	}

	locales := []struct {
		locale       string
		missingSpace string
		crossSpace   string
		missingEnt   string
	}{
		{"en", "space could not be found", "not in the current space", "entry could not be found"},
		{"en-US", "space could not be found", "not in the current space", "entry could not be found"},
		{"zh-Hans", "找不到这个空间", "不在当前空间里", "找不到这一条"},
		{"", "找不到这个空间", "不在当前空间里", "找不到这一条"},
		{"ja", "スペースが見つかりません", "現在のスペースにありません", "項目が見つかりません"},
		{"ja-JP", "スペースが見つかりません", "現在のスペースにありません", "項目が見つかりません"},
	}
	for _, tc := range locales {
		t.Run("locale_"+tc.locale, func(t *testing.T) {
			if got := actLocale(t, a, state{S: dropID, D: "task"}, "fold:name", tc.locale).Toast; !strings.Contains(got, tc.missingSpace) {
				t.Fatalf("locale=%q missing space toast = %q, want substring %q", tc.locale, got, tc.missingSpace)
			}
			if got := actLocale(t, a, state{S: keepID, F: "space"}, "drop:"+dropID, tc.locale).Toast; !strings.Contains(got, tc.missingSpace) {
				t.Fatalf("locale=%q stale drop toast = %q, want substring %q", tc.locale, got, tc.missingSpace)
			}
			if got := actLocale(t, a, state{S: dropID, E: keepEnt}, "itinerary:open", tc.locale).Toast; !strings.Contains(got, tc.crossSpace) {
				t.Fatalf("locale=%q cross-space itinerary toast = %q, want substring %q", tc.locale, got, tc.crossSpace)
			}
			if got := actLocale(t, a, state{S: keepID, E: dropEnt}, "fold:edit", tc.locale).Toast; !strings.Contains(got, tc.missingEnt) {
				t.Fatalf("locale=%q missing entity toast = %q, want substring %q", tc.locale, got, tc.missingEnt)
			}
		})
	}
}

type hookBetweenOpsStorage struct {
	kernel.Storage
	onFirstView   func()
	onFirstUpdate func()
	views         atomic.Int32
	updates       atomic.Int32
}

func (s *hookBetweenOpsStorage) View(f func(b *kernel.Base) error) error {
	err := s.Storage.View(f)
	if s.views.Add(1) == 1 && s.onFirstView != nil {
		s.onFirstView()
	}
	return err
}

func (s *hookBetweenOpsStorage) Update(f func(b *kernel.Base, now time.Time) error) error {
	err := s.Storage.Update(f)
	if s.updates.Add(1) == 1 && s.onFirstUpdate != nil {
		s.onFirstUpdate()
	}
	return err
}

// Deterministically delete dropID in the window between action validation and
// the subsequent re-render to prove the response still lands on keepID's clean
// overview with no stale fold, editor, or type tab carried over.
func TestDeletionBetweenActionValidationAndRenderLandsOnCleanOverview(t *testing.T) {
	spaceSnapshot := func(t *testing.T, st kernel.Storage, id string) string {
		t.Helper()
		var raw []byte
		if err := st.View(func(b *kernel.Base) error {
			sp, err := b.Space(id)
			if err != nil {
				return err
			}
			var merr error
			raw, merr = json.Marshal(sp)
			return merr
		}); err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	t.Run("read_action_deleted_before_render", func(t *testing.T) {
		base := storeWith(t, true, "project", "project")
		var keepID, dropID string
		if err := base.View(func(b *kernel.Base) error {
			keepID, dropID = b.Spaces[0].ID, b.Spaces[1].ID
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		wantKeep := spaceSnapshot(t, base, keepID)
		hooked := &hookBetweenOpsStorage{
			Storage: base,
			onFirstView: func() {
				_ = base.Update(func(b *kernel.Base, _ time.Time) error {
					return b.DropSpace(dropID)
				})
			},
		}
		a := newApp(hooked)
		res := act(t, a, state{S: dropID, D: "task"}, "fold:name", nil)
		if got := decode(t, res.View); got != (state{S: keepID}) {
			t.Fatalf("post-deletion render state = %+v, want clean overview %+v", got, state{S: keepID})
		}
		if got := spaceSnapshot(t, base, keepID); got != wantKeep {
			t.Fatal("surviving space snapshot changed")
		}
	})

	t.Run("write_action_deleted_before_render", func(t *testing.T) {
		base := storeWith(t, true, "project", "project")
		var keepID, dropID string
		if err := base.View(func(b *kernel.Base) error {
			keepID, dropID = b.Spaces[0].ID, b.Spaces[1].ID
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		wantKeep := spaceSnapshot(t, base, keepID)
		hooked := &hookBetweenOpsStorage{
			Storage: base,
			onFirstUpdate: func() {
				_ = base.Update(func(b *kernel.Base, _ time.Time) error {
					return b.DropSpace(dropID)
				})
			},
		}
		a := newApp(hooked)
		res := act(t, a, state{S: dropID, D: "task", F: "name"}, "typeset", map[string]string{"t_name": "Updated"})
		if got := decode(t, res.View); got != (state{S: keepID}) {
			t.Fatalf("post-deletion write render state = %+v, want clean overview %+v", got, state{S: keepID})
		}
		if got := spaceSnapshot(t, base, keepID); got != wantKeep {
			t.Fatal("surviving space snapshot changed")
		}
	})
}

// Concurrent deletion of one space must not allow stale renders or actions
// against that space to mutate or open destructive/schema folds on a sibling.
func TestConcurrentSpaceDeletionAndStaleUIActionsStayIsolated(t *testing.T) {
	st := storeWith(t, true, "project", "project")
	a := newApp(st)

	var keepID, dropID string
	var wantKeepRaw []byte
	if err := st.View(func(b *kernel.Base) error {
		keepID, dropID = b.Spaces[0].ID, b.Spaces[1].ID
		var err error
		wantKeepRaw, err = json.Marshal(b.Spaces[0])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantKeep := string(wantKeepRaw)

	start := make(chan struct{})
	errCh := make(chan error, 64)
	var dropSuccesses atomic.Int32
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		req := &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6, State: ext.EncodeState(state{S: dropID, F: "space"}), Action: "drop:" + dropID}}
		res, err := a.Act(context.Background(), req)
		if err != nil {
			errCh <- fmt.Errorf("drop err: %w", err)
			return
		}
		if strings.HasPrefix(res.Toast, "已删除") {
			dropSuccesses.Add(1)
		} else if res.Toast != errMissingSpace.Error() {
			errCh <- fmt.Errorf("unexpected drop toast = %q", res.Toast)
		}
	}()

	workerActions := []struct {
		st     state
		action string
		values map[string]string
	}{
		{state{S: dropID, F: "space"}, "drop:" + dropID, nil},
		{state{S: keepID, F: "space"}, "drop:" + dropID, nil},
		{state{S: dropID, D: "task"}, "fold:name", nil},
		{state{S: dropID, D: "task", F: "name"}, "typeset", map[string]string{"t_name": "Wrong"}},
		{state{S: dropID, D: "task"}, "typedrop", nil},
		{state{S: dropID, T: "task", F: "new"}, "add", map[string]string{"title": "Wrong"}},
	}
	for _, wa := range workerActions {
		wg.Add(1)
		go func(tc struct {
			st     state
			action string
			values map[string]string
		}) {
			defer wg.Done()
			<-start
			for range 10 {
				req := &ext.UIRequest{UIParams: wire.UIParams{
					UIVersion: 6,
					State:     ext.EncodeState(tc.st),
					Action:    tc.action,
					Values:    tc.values,
				}}
				res, err := a.Act(context.Background(), req)
				if err != nil {
					errCh <- fmt.Errorf("act %s: %w", tc.action, err)
					return
				}
				if tc.action == "drop:"+dropID {
					if strings.HasPrefix(res.Toast, "已删除") {
						dropSuccesses.Add(1)
					} else if res.Toast != errMissingSpace.Error() {
						errCh <- fmt.Errorf("unexpected concurrent drop toast = %q", res.Toast)
						return
					}
				}
				if res.View != nil {
					var got state
					if err := (&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}}).DecodeState(&got); err != nil {
						errCh <- fmt.Errorf("decode %s: %w", tc.action, err)
						return
					}
					if got.S == keepID && (got.D != "" || got.F != "" || got.T != "") {
						errCh <- fmt.Errorf("act %s carried stale substate onto surviving space %s: %+v", tc.action, keepID, got)
						return
					}
				}
			}
		}(wa)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for range 10 {
			req := &ext.UIRequest{UIParams: wire.UIParams{
				UIVersion: 6,
				State:     ext.EncodeState(state{S: dropID, D: "task", F: "name"}),
			}}
			v, err := a.Page(context.Background(), req)
			if err != nil {
				errCh <- fmt.Errorf("page: %w", err)
				return
			}
			var got state
			if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&got); err != nil {
				errCh <- fmt.Errorf("decode page: %w", err)
				return
			}
			if got.S == keepID && (got.D != "" || got.F != "" || got.T != "") {
				errCh <- fmt.Errorf("page carried stale substate onto surviving space %s: %+v", keepID, got)
				return
			}
		}
	}()

	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := dropSuccesses.Load(); got != 1 {
		t.Fatalf("concurrent drop successes = %d, want 1", got)
	}

	if err := st.View(func(b *kernel.Base) error {
		if len(b.Spaces) != 1 || b.Spaces[0].ID != keepID {
			t.Fatalf("surviving spaces = %d, want only %s", len(b.Spaces), keepID)
		}
		gotRaw, err := json.Marshal(b.Spaces[0])
		if err != nil {
			return err
		}
		if string(gotRaw) != wantKeep {
			t.Fatalf("surviving space mutated:\ngot:  %s\nwant: %s", string(gotRaw), wantKeep)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A state naming one space must never read, mutate, or delete an entity that
// belongs to a different space.
func TestCrossSpaceEntityRendersAndMutationsStayIsolated(t *testing.T) {
	st := storeWith(t, true, "project", "travel")
	a := newApp(st)

	var spaceA, spaceB, secretTrip, secretPack string
	if err := st.Update(func(b *kernel.Base, now time.Time) error {
		spaceA, spaceB = b.Spaces[0].ID, b.Spaces[1].ID
		spB := b.Spaces[1]
		title := "Private Secret Trip"
		e, err := spB.PutEntity(b, kernel.EntityInput{
			Type:   "trip",
			Title:  &title,
			Values: map[string]any{"start": "2027-05-08", "end": "2027-05-10"},
		}, now)
		if err != nil {
			return err
		}
		secretTrip = e.ID
		packTitle := "Private Passport"
		pk, err := spB.PutEntity(b, kernel.EntityInput{
			Type:   "pack",
			Title:  &packTitle,
			Values: map[string]any{"trip": secretTrip, "packed": false},
		}, now)
		if err != nil {
			return err
		}
		secretPack = pk.ID
		tr, err := travel.Open(spB, secretTrip)
		if err != nil {
			return err
		}
		return tr.Configure(now, travel.Setup{Enabled: true, Locale: "en"})
	}); err != nil {
		t.Fatal(err)
	}

	// Cross-space render with existing spaceA or a deleted space and entity in
	// spaceB must never expose spaceB's entity or itinerary, and must clear E/J/F.
	for _, s := range []state{
		{S: spaceA, E: secretTrip},
		{S: spaceA, E: secretTrip, F: "edit"},
		{S: spaceA, E: secretTrip, J: &journeyState{Tab: "days"}},
		{S: "deleted-space", E: secretTrip},
		{S: "deleted-space", E: secretTrip, F: "edit"},
		{S: "deleted-space", E: secretTrip, J: &journeyState{Tab: "days"}},
	} {
		v := drawPage(t, a, s, 6)
		if got := decode(t, v); got != (state{S: spaceA}) {
			t.Fatalf("cross-space render(%+v) state = %+v, want isolated %+v", s, got, state{S: spaceA})
		}
		if strings.Contains(viewText(v), "Private Secret Trip") {
			t.Fatalf("cross-space render(%+v) leaked entity from %s into %s", s, spaceB, spaceA)
		}
	}

	// Direct entry with empty S still opens the entity and itinerary in its owning space.
	directView := drawPage(t, a, state{E: secretTrip}, 6)
	if got := decode(t, directView); got.S != spaceB || got.E != secretTrip {
		t.Fatalf("direct entity render state = %+v, want S=%s E=%s", got, spaceB, secretTrip)
	}
	directItin := act(t, a, state{E: secretTrip}, "itinerary:open", nil)
	if directItin.Toast != "" {
		t.Fatalf("direct itinerary:open toast = %q", directItin.Toast)
	}
	if got := decode(t, directItin.View); got.S != spaceB || got.E != secretTrip || got.J == nil {
		t.Fatalf("direct itinerary:open state = %+v, want S=%s E=%s J!=nil", got, spaceB, secretTrip)
	}

	snapshot := baseJSON(t, st)
	// Cross-space mutations and itinerary actions (both with existing spaceA and
	// with a deleted/unknown space) must be refused without modifying spaceB or
	// leaking spaceB's entity in the response view.
	for _, s := range []state{
		{S: spaceA, E: secretTrip},
		{S: "deleted-space", E: secretTrip},
	} {
		for _, tc := range []struct {
			action string
			values map[string]string
		}{
			{"delete", nil},
			{"update", map[string]string{"title": "Overwritten"}},
			{"derive", map[string]string{"type": "=plan", "title": "Leaked"}},
			{"trip_pack:" + secretPack + ":rev:true", nil},
			{"itinerary:open", nil},
			{"itinerary:costs", nil},
			{"itinerary:move", nil},
		} {
			cur := s
			if strings.HasPrefix(tc.action, "trip_pack:") || tc.action == "itinerary:costs" || tc.action == "itinerary:move" {
				cur.J = &journeyState{Tab: "packing"}
			}
			res := act(t, a, cur, tc.action, tc.values)
			if res.Toast != errCrossSpaceEntity.Error() {
				t.Fatalf("state=%+v action=%s toast = %q, want %q", cur, tc.action, res.Toast, errCrossSpaceEntity.Error())
			}
			if got := baseJSON(t, st); got != snapshot {
				t.Fatalf("state=%+v action=%s modified spaceB", cur, tc.action)
			}
			if got := decode(t, res.View); got != (state{S: spaceA}) {
				t.Fatalf("state=%+v action=%s refusal state = %+v, want %+v", cur, tc.action, got, state{S: spaceA})
			}
			if res.View != nil && strings.Contains(viewText(res.View), "Private Secret Trip") {
				t.Fatalf("state=%+v action=%s leaked target entity on refusal", cur, tc.action)
			}
		}
	}
}

func TestViewSaveStripsSecondaryHiddenSortKeys(t *testing.T) {
	st, spID, _, _ := setupMinimalTravelWithSecrets(t)
	if err := st.Update(func(b *kernel.Base, now time.Time) error {
		sp, err := b.Space(spID)
		if err != nil {
			return err
		}
		trip := cloneType(typeIn(sp, "trip"))
		trip.Views = append(trip.Views, kernel.View{
			Name: "MultiSort",
			Kind: "list",
			Sort: []kernel.Order{{By: "start"}, {By: "trip_split_group", Desc: true}},
		})
		return sp.PutType(trip, now)
	}); err != nil {
		t.Fatal(err)
	}

	app := newApp(st)
	views := mustType(t, st, spID, "trip").Views
	idx := len(views) - 1
	res := act(t, app, state{S: spID, D: "trip", F: "view:0"}, "viewsave:"+nameRef(idx, "MultiSort"), map[string]string{
		"v_name": "MultiSort",
		"v_kind": "list",
		"v_sort": "=start",
	})
	if res.Toast != "已保存" {
		t.Fatalf("viewsave toast = %q", res.Toast)
	}
	saved := mustType(t, st, spID, "trip").Views[idx]
	if slices.ContainsFunc(saved.Sort, func(o kernel.Order) bool { return o.By == "trip_split_group" }) {
		t.Fatalf("secondary hidden sort key survived viewsave: %+v", saved.Sort)
	}
}

// TestCrossSpaceMutationIsolationModel runs a deterministic multi-seed state
// machine mixing valid space/entity edits, space deletions, stale-space
// replays, and cross-space {S, E} reads/mutations against a reference model to
// prove no stale or mismatched action can ever mutate or leak another space.
func TestCrossSpaceMutationIsolationModel(t *testing.T) {
	type modelSpace struct {
		name     string
		entities map[string]string // entity ID -> title
	}
	const (
		seeds = 20
		steps = 36
	)
	coverage := map[string]int{}

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		st := store.Open("")
		a := newApp(st)

		live := map[string]*modelSpace{}
		var liveOrder []string
		var deletedSpaces []string
		seq := 0

		createSpace := func() {
			seq++
			name := fmt.Sprintf("Space-%d-%d", seed, seq)
			res := act(t, a, state{C: "project"}, "create:project", map[string]string{"name": name, "samples": "false"})
			if res.Toast != "已创建「"+name+"」" {
				t.Fatalf("seed=%d create toast=%q", seed, res.Toast)
			}
			spID := decode(t, res.View).S
			live[spID] = &modelSpace{name: name, entities: map[string]string{}}
			liveOrder = append(liveOrder, spID)
			coverage["create_space"]++
		}

		addEntity := func(spID string) {
			seq++
			title := fmt.Sprintf("Task-%d-%d", seed, seq)
			res := act(t, a, state{S: spID, T: "task", F: "new"}, "add", map[string]string{"title": title})
			if res.Toast != "已添加「"+title+"」" {
				t.Fatalf("seed=%d add toast=%q", seed, res.Toast)
			}
			var entID string
			if err := st.View(func(b *kernel.Base) error {
				sp, err := b.Space(spID)
				if err != nil {
					return err
				}
				entID = sp.Entities[len(sp.Entities)-1].ID
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			live[spID].entities[entID] = title
			coverage["add_entity"]++
		}

		// Seed two spaces with entities so cross-space and stale-space actions are immediately reachable.
		createSpace()
		createSpace()
		addEntity(liveOrder[0])
		addEntity(liveOrder[1])

		assertModel := func(step int, op string) {
			t.Helper()
			if err := st.View(func(b *kernel.Base) error {
				if len(b.Spaces) != len(live) {
					t.Fatalf("seed=%d step=%d op=%s: spaces=%d, want %d", seed, step, op, len(b.Spaces), len(live))
				}
				for _, sp := range b.Spaces {
					want, ok := live[sp.ID]
					if !ok {
						t.Fatalf("seed=%d step=%d op=%s: unexpected space %s", seed, step, op, sp.ID)
					}
					if sp.Name != want.name {
						t.Fatalf("seed=%d step=%d op=%s: space %s name=%q, want %q", seed, step, op, sp.ID, sp.Name, want.name)
					}
					if len(sp.Entities) != len(want.entities) {
						t.Fatalf("seed=%d step=%d op=%s: space %s entities=%d, want %d", seed, step, op, sp.ID, len(sp.Entities), len(want.entities))
					}
					for _, e := range sp.Entities {
						if want.entities[e.ID] != e.Title {
							t.Fatalf("seed=%d step=%d op=%s: space %s entity %s title=%q, want %q",
								seed, step, op, sp.ID, e.ID, e.Title, want.entities[e.ID])
						}
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}

		for step := 0; step < steps; step++ {
			pick := rng.IntN(100)
			switch {
			case pick < 16 && len(liveOrder) < 5:
				createSpace()
				assertModel(step, "create_space")

			case pick < 32 && len(liveOrder) > 0:
				spID := liveOrder[rng.IntN(len(liveOrder))]
				addEntity(spID)
				assertModel(step, "add_entity")

			case pick < 46 && len(liveOrder) >= 2:
				// Delete one space legitimately and record it for subsequent stale replays.
				idx := rng.IntN(len(liveOrder))
				dropID := liveOrder[idx]
				res := act(t, a, state{S: dropID, F: "space"}, "drop:"+dropID, nil)
				if !strings.HasPrefix(res.Toast, "已删除") {
					t.Fatalf("seed=%d step=%d drop %s toast=%q", seed, step, dropID, res.Toast)
				}
				delete(live, dropID)
				liveOrder = slices.Delete(liveOrder, idx, idx+1)
				deletedSpaces = append(deletedSpaces, dropID)
				coverage["drop_space"]++
				assertModel(step, "drop_space")

			case pick < 66 && len(deletedSpaces) > 0:
				// Replay a stale space-scoped mutation or read action against a deleted space;
				// surviving spaces must stay untouched and fallback renders must land on a clean overview.
				staleID := deletedSpaces[rng.IntN(len(deletedSpaces))]
				var res *wire.ActionResult
				switch rng.IntN(7) {
				case 0:
					res = act(t, a, state{S: staleID, F: "space"}, "drop:"+staleID, nil)
				case 1:
					res = act(t, a, state{S: liveOrder[0], F: "space"}, "drop:"+staleID, nil)
				case 2:
					res = act(t, a, state{S: staleID, F: "space"}, "save", map[string]string{"name": "StaleOverwrite"})
				case 3:
					res = act(t, a, state{S: staleID, T: "task", F: "new"}, "add", map[string]string{"title": "StaleTask"})
				case 4:
					res = act(t, a, state{S: staleID, D: "task"}, "typedrop", nil)
				case 5:
					res = act(t, a, state{S: staleID, D: "task"}, "fold:name", nil)
				default:
					res = act(t, a, state{S: staleID, T: "task"}, "fold:new", nil)
				}
				if res.Toast != errMissingSpace.Error() {
					t.Fatalf("seed=%d step=%d stale action toast=%q, want %q", seed, step, res.Toast, errMissingSpace.Error())
				}
				if res.View != nil {
					got := decode(t, res.View)
					if got.D != "" || got.T != "" || got.F != "" || got.Q != "" || got.V != 0 || got.N != 0 || got.E != "" || got.J != nil {
						t.Fatalf("seed=%d step=%d stale refusal carried substate onto %s: %+v", seed, step, got.S, got)
					}
				}
				coverage["stale_space_refused"]++
				assertModel(step, "stale_space_refused")

			case pick < 85 && len(liveOrder) >= 2:
				// Cross-space mutation with existing S != owner(E) or deleted S != owner(E).
				idxA := rng.IntN(len(liveOrder))
				idxB := (idxA + 1 + rng.IntN(len(liveOrder)-1)) % len(liveOrder)
				spA, spB := liveOrder[idxA], liveOrder[idxB]
				if len(live[spB].entities) == 0 {
					addEntity(spB)
				}
				ids := slices.Sorted(maps.Keys(live[spB].entities))
				targetID := ids[rng.IntN(len(ids))]
				targetTitle := live[spB].entities[targetID]
				scopeS := spA
				if len(deletedSpaces) > 0 && rng.IntN(2) == 1 {
					scopeS = deletedSpaces[rng.IntN(len(deletedSpaces))]
				}
				var res *wire.ActionResult
				switch rng.IntN(3) {
				case 0:
					res = act(t, a, state{S: scopeS, E: targetID}, "delete", nil)
				case 1:
					res = act(t, a, state{S: scopeS, E: targetID, F: "edit"}, "update", map[string]string{"title": "CrossSpaceHijack"})
				default:
					res = act(t, a, state{S: scopeS, E: targetID, F: "derive"}, "derive", map[string]string{"type": "=goal", "title": "Leaked"})
				}
				if res.Toast != errCrossSpaceEntity.Error() {
					t.Fatalf("seed=%d step=%d cross-space mutation toast=%q, want %q", seed, step, res.Toast, errCrossSpaceEntity.Error())
				}
				if res.View != nil {
					got := decode(t, res.View)
					if got.E != "" || got.J != nil {
						t.Fatalf("seed=%d step=%d cross-space refusal kept entity/itinerary state: %+v", seed, step, got)
					}
					if scopeS == spA && (got.S != spA || strings.Contains(viewText(res.View), targetTitle)) {
						t.Fatalf("seed=%d step=%d cross-space refusal leaked %q into %s (got S=%s)", seed, step, targetTitle, spA, got.S)
					}
				}
				coverage["cross_space_mutation_refused"]++
				assertModel(step, "cross_space_mutation_refused")

			default:
				// Cross-space render with existing S != owner(E) must stay in S and never expose targetTitle.
				if len(liveOrder) < 2 {
					continue
				}
				idxA := rng.IntN(len(liveOrder))
				idxB := (idxA + 1 + rng.IntN(len(liveOrder)-1)) % len(liveOrder)
				spA, spB := liveOrder[idxA], liveOrder[idxB]
				if len(live[spB].entities) == 0 {
					continue
				}
				ids := slices.Sorted(maps.Keys(live[spB].entities))
				targetID := ids[rng.IntN(len(ids))]
				targetTitle := live[spB].entities[targetID]
				v := drawPage(t, a, state{S: spA, E: targetID}, 6)
				if got := decode(t, v); got.S != spA || got.E != "" {
					t.Fatalf("seed=%d step=%d cross-space render state=%+v, want S=%s E=\"\"", seed, step, got, spA)
				}
				if strings.Contains(viewText(v), targetTitle) {
					t.Fatalf("seed=%d step=%d cross-space render leaked %q", seed, step, targetTitle)
				}
				coverage["cross_space_render_isolated"]++
				assertModel(step, "cross_space_render_isolated")
			}
		}
	}

	for _, key := range []string{
		"create_space",
		"add_entity",
		"drop_space",
		"stale_space_refused",
		"cross_space_mutation_refused",
		"cross_space_render_isolated",
	} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous UI isolation model coverage for %q: %v", key, coverage)
		}
	}
	t.Logf("ui isolation model seeds=%d steps=%d coverage=%v", seeds, steps, coverage)
}
