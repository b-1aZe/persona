package machinehandoff

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type typedNilHost struct {
	*platformtest.FakeBase
}

func TestNilAndTypedNilHostCollaboratorsFailClosed(t *testing.T) {
	ctx := t.Context()
	var typedNil *typedNilHost
	var nilComp *Component

	cases := []struct {
		name string
		comp *Component
	}{
		{name: "nil component", comp: nilComp},
		{name: "zero component", comp: &Component{}},
		{name: "struct-literal component with typed-nil host", comp: &Component{host: typedNil}},
		{name: "nil host without options", comp: New(nil)},
		{name: "typed-nil host without options", comp: New(typedNil)},
		{
			name: "nil host with nil option and nil callbacks",
			comp: New(nil,
				nil,
				WithWake(nil),
				WithMainChat(nil),
				WithMachineMatcher(nil),
				WithFeed(nil, nil),
				WithTodoHandoff(nil, nil, nil, nil),
			),
		},
		{
			name: "typed-nil host with nil option and nil callbacks",
			comp: New(typedNil,
				nil,
				WithWake(nil),
				WithMainChat(nil),
				WithMachineMatcher(nil),
				WithFeed(nil, nil),
				WithTodoHandoff(nil, nil, nil, nil),
			),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.comp

			// Host platform accessors must not panic and must fail closed.
			if got := c.hostStore(); got != nil {
				t.Fatalf("hostStore() = %v, want nil", got)
			}
			c.hostHandle(assistantwire.MachineHandoffRoute, func(http.ResponseWriter, *http.Request) {})
			c.Routes()
			c.hostLogf("safe log %d", 1)
			if got := c.hostDeviceList(ctx); got != nil {
				t.Fatalf("hostDeviceList() = %v, want nil", got)
			}
			if dev, ok := c.hostDevice(ctx, "box"); ok || dev != (assistantwire.Device{}) {
				t.Fatalf("hostDevice() = (%+v, %v), want zero, false", dev, ok)
			}
			if sess, ok := c.hostDecoratedSession("box", "s1"); ok || sess.SessionID != "" {
				t.Fatalf("hostDecoratedSession() = (%+v, %v), want zero, false", sess, ok)
			}

			// Collaborator defaults must fail closed strictly.
			if !c.sameMachine("box", "box") {
				t.Fatal("sameMachine(\"box\", \"box\") = false, want true")
			}
			if c.sameMachine("box", "server") {
				t.Fatal("sameMachine(\"box\", \"server\") = true, want false")
			}
			if err := c.ensureTodosLoaded(ctx); !errors.Is(err, errEnsureTodosUnavailable) {
				t.Fatalf("ensureTodosLoaded() = %v, want %v", err, errEnsureTodosUnavailable)
			}
			if id, title, ok := c.handoffTodo("box", "s1"); ok || id != "" || title != "" {
				t.Fatalf("handoffTodo() = (%q, %q, %v), want (\"\", \"\", false)", id, title, ok)
			}
			if item, fresh, err := c.appendFeedItem(ctx, "id", true, "main", assistantwire.MachineHandoffFeedKind, "", nil, time.Now()); !errors.Is(err, errAppendFeedItemUnavailable) || fresh || !reflect.DeepEqual(item, assistantwire.FeedItem{}) {
				t.Fatalf("appendFeedItem() = (%+v, %v, %v), want zero, false, %v", item, fresh, err, errAppendFeedItemUnavailable)
			}
			c.broadcastFeedItem(ctx, "main", assistantwire.FeedItem{ID: "f1"})
			if h, err := c.handoffByOp(ctx, "t1", "op1"); !errors.Is(err, errHandoffByOpUnavailable) || h != nil {
				t.Fatalf("handoffByOp() = (%+v, %v), want nil, %v", h, err, errHandoffByOpUnavailable)
			}
			if h, code, err := c.executeHandoff(ctx, "t1", "op1", "server", assistantwire.SessionRef{MachineID: "box", SessionID: "s1"}); !errors.Is(err, errExecuteHandoffUnavailable) || code != executeHandoffUnavailableCode || h != nil {
				t.Fatalf("executeHandoff() = (%+v, %q, %v), want nil, %q, %v", h, code, err, executeHandoffUnavailableCode, errExecuteHandoffUnavailable)
			}
			if mainID, err := c.reserveMain(ctx); !errors.Is(err, errMainChatUnavailable) || mainID != "" {
				t.Fatalf("reserveMain() = (%q, %v), want \"\", %v", mainID, err, errMainChatUnavailable)
			}

			// Entrypoints must return cleanly without panicking.
			c.Loop(ctx)
			if item, status, err := c.enqueueMachineHandoff(ctx, request("a1")); status != http.StatusServiceUnavailable ||
				errKey(err) != "assistant-machine_handoff.unavailable" || !reflect.DeepEqual(item, assistantwire.FeedItem{}) {
				t.Fatalf("enqueueMachineHandoff() = (%+v, %d, %v), want 503 unavailable", item, status, err)
			}
			if got, status, err := c.replayMachineHandoff(ctx, "id", request("a1")); got != nil ||
				status != http.StatusServiceUnavailable || errKey(err) != "assistant-machine_handoff.unavailable" {
				t.Fatalf("replayMachineHandoff() = (%+v, %d, %v), want 503 unavailable", got, status, err)
			}
			if c.saveMachineHandoffStep(ctx, nil, nil, nil) {
				t.Fatal("saveMachineHandoffStep(nil, nil, nil) = true, want false")
			}
			var typedNilStore *handoffStore
			if c.saveMachineHandoffStep(ctx, typedNilStore, &db.FeedRow{ID: "r1"}, &assistantwire.MachineHandoffJob{}) {
				t.Fatal("saveMachineHandoffStep(typedNilStore, ...) = true, want false")
			}
			c.advanceMachineHandoff(ctx, nil, db.FeedRow{ID: "r1", Body: json.RawMessage(`{invalid`)})
		})
	}

	t.Run("typed-nil store returned by host fails closed", func(t *testing.T) {
		h, _ := newHost(t)
		var typedNilStore *handoffStore
		h.SetStore(typedNilStore)
		c := New(h, h.collaboratorOptions()...)
		if got := c.hostStore(); got != nil {
			t.Fatalf("hostStore() = %v, want nil", got)
		}
		if item, status, err := c.enqueueMachineHandoff(ctx, request("a1")); status != http.StatusServiceUnavailable ||
			errKey(err) != "assistant-machine_handoff.unavailable" || !reflect.DeepEqual(item, assistantwire.FeedItem{}) {
			t.Fatalf("enqueue with typed-nil store: item=%+v status=%d err=%v", item, status, err)
		}
		if got, status, err := c.replayMachineHandoff(ctx, "missing", request("a1")); got != nil ||
			status != http.StatusServiceUnavailable || errKey(err) != "assistant-machine_handoff.unavailable" {
			t.Fatalf("replay with typed-nil store: got=%+v status=%d err=%v", got, status, err)
		}
		c.Loop(ctx)
	})
}

func TestUnwiredCollaboratorsFailClosedEndToEnd(t *testing.T) {
	ctx := t.Context()

	t.Run("omitted SameMachine falls back strictly to a == b", func(t *testing.T) {
		h, _ := newHost(t)
		h.todos[assistantwire.SessionRef{MachineID: "box", SessionID: "a1"}] = todoRow{id: "t1", title: "Task 1"}
		c := New(h,
			WithFeed(h.AppendFeedItem, h.BroadcastFeedItem),
			WithTodoHandoff(h.EnsureTodosLoaded, h.HandoffTodo, h.HandoffByOp, h.ExecuteHandoff),
		)
		c.reserveMainHook = func(context.Context) (string, error) { return "m1", nil }
		item, status, err := c.enqueueMachineHandoff(ctx, request("a1"))
		if err != nil || status != 0 || item.ID == "" {
			t.Fatalf("enqueue with distinct machines and omitted SameMachine: item=%+v status=%d err=%v", item, status, err)
		}
		reqSame := assistantwire.MachineHandoffRequest{
			RequestID:       assistantwire.MachineHandoffRequestID("fedcba9876543210fedcba9876543210"),
			SourceMachineID: "box",
			TargetMachineID: "box",
			SessionIds:      []wireids.SessionID{"a1"},
		}
		if _, status, err := c.enqueueMachineHandoff(ctx, reqSame); status != http.StatusConflict || errKey(err) != "assistant-machine_handoff.computers" {
			t.Fatalf("enqueue with identical machines: status=%d err=%v, want 409 computers", status, err)
		}
	})

	t.Run("omitted EnsureTodosLoaded fails closed with 503", func(t *testing.T) {
		h, _ := newHost(t)
		c := New(h,
			WithMachineMatcher(h.SameMachine),
			WithFeed(h.AppendFeedItem, h.BroadcastFeedItem),
			WithTodoHandoff(nil, h.HandoffTodo, h.HandoffByOp, h.ExecuteHandoff),
		)
		c.reserveMainHook = func(context.Context) (string, error) { return "m1", nil }
		if _, status, err := c.enqueueMachineHandoff(ctx, request("a1")); status != http.StatusServiceUnavailable || !errors.Is(err, errEnsureTodosUnavailable) {
			t.Fatalf("enqueue without EnsureTodosLoaded: status=%d err=%v, want 503 %v", status, err, errEnsureTodosUnavailable)
		}
		if len(h.appends) != 0 {
			t.Fatalf("appended %d items when EnsureTodosLoaded was unwired", len(h.appends))
		}
	})

	t.Run("omitted HandoffTodo marks agent failed with agent_changed", func(t *testing.T) {
		h, _ := newHost(t)
		h.todos[assistantwire.SessionRef{MachineID: "box", SessionID: "a1"}] = todoRow{id: "t1", title: "Task 1"}
		c := New(h,
			WithMachineMatcher(h.SameMachine),
			WithFeed(h.AppendFeedItem, h.BroadcastFeedItem),
			WithTodoHandoff(h.EnsureTodosLoaded, nil, h.HandoffByOp, h.ExecuteHandoff),
		)
		c.reserveMainHook = func(context.Context) (string, error) { return "m1", nil }
		item, status, err := c.enqueueMachineHandoff(ctx, request("a1"))
		if err != nil || status != 0 {
			t.Fatalf("enqueue without HandoffTodo: status=%d err=%v", status, err)
		}
		job := decodeJob(t, item.Body)
		if len(job.Items) != 1 || job.Items[0].State != assistantwire.MachineHandoffItemStateFailed ||
			job.Items[0].Reason != assistantwire.MachineHandoffReasonAgentChanged {
			t.Fatalf("job item = %+v, want failed/agent_changed", job.Items)
		}
	})

	t.Run("omitted AppendFeedItem fails closed with 503", func(t *testing.T) {
		h, _ := newHost(t)
		c := New(h,
			WithMachineMatcher(h.SameMachine),
			WithFeed(nil, h.BroadcastFeedItem),
			WithTodoHandoff(h.EnsureTodosLoaded, h.HandoffTodo, h.HandoffByOp, h.ExecuteHandoff),
		)
		c.reserveMainHook = func(context.Context) (string, error) { return "m1", nil }
		if _, status, err := c.enqueueMachineHandoff(ctx, request("a1")); status != http.StatusServiceUnavailable || errKey(err) != "assistant-machine_handoff.unavailable" {
			t.Fatalf("enqueue without AppendFeedItem: status=%d err=%v, want 503 unavailable", status, err)
		}
		if logs := h.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "enqueue:") {
			t.Fatalf("logs = %q, want enqueue error log", logs)
		}
	})

	t.Run("omitted BroadcastFeedItem is safe no-op during SaveStep", func(t *testing.T) {
		h, st := newHost(t)
		raw, err := json.Marshal(assistantwire.MachineHandoffJob{
			SourceMachineID: "box", TargetMachineID: "server", Total: 1,
			Items: []assistantwire.MachineHandoffItem{{SessionID: "a1", TodoID: "t1", State: assistantwire.MachineHandoffItemStateQueued}},
		})
		if err != nil {
			t.Fatal(err)
		}
		row := db.FeedRow{ID: "machine_handoff_b1", Conversation: "m1", At: time.Now().UTC(), Kind: assistantwire.MachineHandoffFeedKind, Body: raw}
		h.feed[row.ID] = assistantwire.FeedItem{ID: row.ID, Conversation: row.Conversation, At: row.At, Kind: row.Kind, Body: raw}
		c := New(h, WithFeed(h.AppendFeedItem, nil))
		job := decodeJob(t, raw)
		job.Items[0].State = assistantwire.MachineHandoffItemStateMoved
		if !c.saveMachineHandoffStep(ctx, st, &row, &job) {
			t.Fatal("saveMachineHandoffStep with nil BroadcastFeedItem returned false")
		}
		if len(h.broadcasts) != 0 {
			t.Fatalf("broadcasts = %d, want 0", len(h.broadcasts))
		}
	})

	t.Run("omitted HandoffByOp stops reconciliation without rewriting moving item", func(t *testing.T) {
		h, st := newHost(t)
		raw, err := json.Marshal(assistantwire.MachineHandoffJob{
			SourceMachineID: "box", TargetMachineID: "server", Total: 1,
			Items: []assistantwire.MachineHandoffItem{{
				SessionID: "a1", TodoID: "t1",
				State:        assistantwire.MachineHandoffItemStateMoving,
				AttemptUntil: time.Now().Add(-time.Minute).UTC(),
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		row := db.FeedRow{ID: "machine_handoff_op", Conversation: "m1", At: time.Now().UTC(), Kind: assistantwire.MachineHandoffFeedKind, Body: raw}
		h.feed[row.ID] = assistantwire.FeedItem{ID: row.ID, Conversation: row.Conversation, At: row.At, Kind: row.Kind, Body: raw}
		c := New(h, WithTodoHandoff(h.EnsureTodosLoaded, h.HandoffTodo, nil, h.ExecuteHandoff))
		c.advanceMachineHandoff(ctx, st, row)
		if got := decodeJob(t, h.feed[row.ID].Body).Items[0].State; got != assistantwire.MachineHandoffItemStateMoving {
			t.Fatalf("item state = %s, want moving (reconciliation failed closed)", got)
		}
		if logs := h.Logs(); len(logs) != 1 || !strings.Contains(logs[0], "reconcile:") {
			t.Fatalf("logs = %q, want reconcile error log", logs)
		}
	})

	t.Run("omitted ExecuteHandoff fails closed to failed/start_failed", func(t *testing.T) {
		h, st := newHost(t)
		raw, err := json.Marshal(assistantwire.MachineHandoffJob{
			SourceMachineID: "box", TargetMachineID: "server", Total: 1,
			Items: []assistantwire.MachineHandoffItem{{
				SessionID: "a1", TodoID: "t1", State: assistantwire.MachineHandoffItemStateQueued,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		row := db.FeedRow{ID: "machine_handoff_exec", Conversation: "m1", At: time.Now().UTC(), Kind: assistantwire.MachineHandoffFeedKind, Body: raw}
		h.feed[row.ID] = assistantwire.FeedItem{ID: row.ID, Conversation: row.Conversation, At: row.At, Kind: row.Kind, Body: raw}
		c := New(h,
			WithFeed(h.AppendFeedItem, h.BroadcastFeedItem),
			WithTodoHandoff(h.EnsureTodosLoaded, h.HandoffTodo, h.HandoffByOp, nil),
		)
		c.advanceMachineHandoff(ctx, st, row)
		got := decodeJob(t, h.feed[row.ID].Body).Items[0]
		if got.State != assistantwire.MachineHandoffItemStateFailed || got.Reason != assistantwire.MachineHandoffReasonStartFailed {
			t.Fatalf("item = %+v, want failed/start_failed", got)
		}
		if logs := h.Logs(); len(logs) != 1 || !strings.Contains(logs[0], errExecuteHandoffUnavailable.Error()) {
			t.Fatalf("logs = %q, want execute unavailable error log", logs)
		}
	})
}

func TestWiredCollaboratorsDelegateDirectly(t *testing.T) {
	ctx := t.Context()
	h, _ := newHost(t)
	h.SetSessions("box", proto.Session{SessionID: "a1", Title: "Decorated title"})

	var (
		sameCalls      int
		ensureCalls    int
		todoCalls      int
		appendCalls    int
		broadcastCalls int
		byOpCalls      int
		execCalls      int
	)
	wantFeedItem := assistantwire.FeedItem{ID: "feed-1", Conversation: "main-1", Kind: assistantwire.MachineHandoffFeedKind}
	wantHandoff := &assistantwire.TodoContextHandoff{
		OperationID:    "op-1",
		DeliveryStatus: assistantwire.TodoHandoffDeliveryAccepted,
		TargetSession:  "target-s1",
	}

	c := New(h,
		WithMachineMatcher(func(a, b string) bool {
			sameCalls++
			return a == "alias-a" && b == "alias-b"
		}),
		WithFeed(
			func(_ context.Context, id string, once bool, conversation, kind, ref string, body any, at time.Time) (assistantwire.FeedItem, bool, error) {
				appendCalls++
				if id != "id-1" || !once || conversation != "main-1" || kind != assistantwire.MachineHandoffFeedKind || ref != "ref-1" || at.IsZero() {
					t.Fatalf("unexpected append args: id=%q once=%v conv=%q kind=%q ref=%q at=%v", id, once, conversation, kind, ref, at)
				}
				return wantFeedItem, true, nil
			},
			func(_ context.Context, conversation string, item assistantwire.FeedItem) {
				broadcastCalls++
				if conversation != "main-1" || item.ID != wantFeedItem.ID {
					t.Fatalf("unexpected broadcast args: conv=%q item=%+v", conversation, item)
				}
			},
		),
		WithTodoHandoff(
			func(context.Context) error {
				ensureCalls++
				return nil
			},
			func(machine, session string) (string, string, bool) {
				todoCalls++
				return "todo-1", "Todo title", machine == "box" && session == "a1"
			},
			func(_ context.Context, todoID, opID string) (*assistantwire.TodoContextHandoff, error) {
				byOpCalls++
				if todoID != "todo-1" || opID != "op-1" {
					t.Fatalf("unexpected byOp args: todo=%q op=%q", todoID, opID)
				}
				return wantHandoff, nil
			},
			func(_ context.Context, todoID, opID, target string, source assistantwire.SessionRef) (*assistantwire.TodoContextHandoff, string, error) {
				execCalls++
				if todoID != "todo-1" || opID != "op-1" || target != "server" || source != (assistantwire.SessionRef{MachineID: "box", SessionID: "a1"}) {
					t.Fatalf("unexpected execute args: todo=%q op=%q target=%q source=%+v", todoID, opID, target, source)
				}
				return wantHandoff, "", nil
			},
		),
	)

	if !c.sameMachine("alias-a", "alias-b") || sameCalls != 1 {
		t.Fatalf("sameMachine delegation failed: calls=%d", sameCalls)
	}
	if err := c.ensureTodosLoaded(ctx); err != nil || ensureCalls != 1 {
		t.Fatalf("ensureTodosLoaded delegation failed: err=%v calls=%d", err, ensureCalls)
	}
	if id, title, ok := c.handoffTodo("box", "a1"); !ok || id != "todo-1" || title != "Todo title" || todoCalls != 1 {
		t.Fatalf("handoffTodo delegation failed: id=%q title=%q ok=%v calls=%d", id, title, ok, todoCalls)
	}
	if item, fresh, err := c.appendFeedItem(ctx, "id-1", true, "main-1", assistantwire.MachineHandoffFeedKind, "ref-1", map[string]any{"k": "v"}, time.Now()); err != nil || !fresh || item.ID != wantFeedItem.ID || appendCalls != 1 {
		t.Fatalf("appendFeedItem delegation failed: item=%+v fresh=%v err=%v calls=%d", item, fresh, err, appendCalls)
	}
	c.broadcastFeedItem(ctx, "main-1", wantFeedItem)
	if broadcastCalls != 1 {
		t.Fatalf("broadcastFeedItem delegation failed: calls=%d", broadcastCalls)
	}
	if got, err := c.handoffByOp(ctx, "todo-1", "op-1"); err != nil || got != wantHandoff || byOpCalls != 1 {
		t.Fatalf("handoffByOp delegation failed: got=%+v err=%v calls=%d", got, err, byOpCalls)
	}
	if got, code, err := c.executeHandoff(ctx, "todo-1", "op-1", "server", assistantwire.SessionRef{MachineID: "box", SessionID: "a1"}); err != nil || code != "" || got != wantHandoff || execCalls != 1 {
		t.Fatalf("executeHandoff delegation failed: got=%+v code=%q err=%v calls=%d", got, code, err, execCalls)
	}
	if sess, ok := c.hostDecoratedSession("box", "a1"); !ok || sess.Title != "Decorated title" {
		t.Fatalf("hostDecoratedSession delegation failed: sess=%+v ok=%v", sess, ok)
	}
}
