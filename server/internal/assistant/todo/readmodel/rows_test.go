package readmodel

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestPlanAnswersOnlyForATaskItHolds(t *testing.T) {
	items := []PlanItem{
		NewPlanItem("a", "root", []string{"x"}).StartedByOwner(true).DueByEstimate(true),
		NewPlanItem("b", "", []string{"a"}),
	}
	plan := NewPlan(true, items)
	if gate, after, ok := plan.For("a"); !ok || gate != "root" || !slices.Equal(after, []string{"x"}) {
		t.Fatalf("a: %q %v %v", gate, after, ok)
	}
	if got := plan.OwnerAfter("a", "root"); !slices.Equal(got, []string{"x"}) || plan.OwnerAfter("a", "other") != nil || plan.OwnerAfter("b", "") != nil {
		t.Fatalf("the owner's prerequisites: %v", got)
	}
	var none *Plan
	for name, p := range map[string]*Plan{"not started": NewPlan(false, items), "not there": none} {
		if _, _, ok := p.For("a"); ok || p.OwnerAfter("a", "root") != nil {
			t.Errorf("a plan %s answers for a task", name)
		}
	}
	if _, _, ok := plan.For("c"); ok {
		t.Error("a task the plan does not hold is answered")
	}

	row := ListedTodo{Todo: todobook.Todo{ID: "a"}}
	if _, known := row.KeptPlan(); known || row.DueFromEstimate() {
		t.Error("a row whose plan was not read knows it")
	}
	row.KeepPlan(nil)
	if p, known := row.KeptPlan(); p != nil || !known || row.DueFromEstimate() {
		t.Error("a plan that is not there was read all the same")
	}
	row.KeepPlan(plan)
	if other := (ListedTodo{Todo: todobook.Todo{ID: "b"}, cachedPlan: plan}); !row.DueFromEstimate() || other.DueFromEstimate() {
		t.Error("the due date's source is its own task's")
	}
}

// The row an extension is shown is a copy: the kept list's own row and ask stay as the devices read them.
func TestForExtensionLeavesTheRowAsItWas(t *testing.T) {
	row := ListedTodo{EffectiveDirectionID: "d", EffectiveDirectionName: "Release", DecisionLater: &assistantwire.TodoDecisionLater{}, Ask: &TodoAsk{AskConversation: "conv"}}
	shown := row.ForExtension()
	if shown.DecisionLater != nil || shown.EffectiveDirectionID != "" || shown.EffectiveDirectionName != "" || shown.Ask.AskConversation != "" {
		t.Fatalf("shown %+v, ask %+v", shown, shown.Ask)
	}
	if row.EffectiveDirectionID != "d" || !row.DecisionHidden() || row.Ask.AskConversation != "conv" {
		t.Fatalf("the row itself changed: %+v, ask %+v", row, row.Ask)
	}
}

func TestListRepresentations(t *testing.T) {
	notes := "\n  First line  \nsecond"
	l := List{Todos: []ListedTodo{{Todo: todobook.Todo{ID: "t", Title: "T", Notes: notes, Brief: &briefs.TaskBrief{Goal: "G"}}}}, TodoWriteSeq: 7}
	fields := func(as string) (map[string]any, map[string]any) {
		raw, err := json.Marshal(l.As(as))
		if err != nil {
			t.Fatal(err)
		}
		var answer map[string]any
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatal(err)
		}
		return answer, answer["todos"].([]any)[0].(map[string]any)
	}
	full, row := fields(FieldsFull)
	if row["notes"] != notes || row["brief"].(map[string]any)["goal"] != "G" || full["todo_write_seq"] != 7.0 {
		t.Fatalf("full row %v", row)
	}
	short, row := fields(FieldsList)
	if _, has := row["notes"]; has || row["notes_preview"] != "First line" || row["brief"].(map[string]any)["goal"] != nil || short["todo_write_seq"] != 7.0 {
		t.Fatalf("list row %v", row)
	}
	if _, row = fields(FieldsNotes); len(row) != 2 || row["id"] != "t" || row["notes"] != notes {
		t.Fatalf("notes row %v", row)
	}
}

func TestBoundedAndPageContinueFromTheLastRow(t *testing.T) {
	done := readNow
	rows := make([]ListedTodo, 6)
	for i := range rows {
		rows[i].Todo = todobook.Todo{ID: fmt.Sprintf("t%d", i), CreatedAt: readNow.Add(-time.Duration(i) * time.Hour)}
		if i%2 == 1 {
			rows[i].DoneAt = &done
		}
	}
	kept, next, more := Bounded(rows, 1)
	if strings.Join(projection.MapIDs(kept, func(t ListedTodo) string { return t.ID }), " ") != "t0 t1 t2 t4" || next == "" || !more {
		t.Fatalf("bounded: %s, %q, %v", strings.Join(projection.MapIDs(kept, func(t ListedTodo) string { return t.ID }), " "), next, more)
	}
	first := PageOf(rows, assistantwire.TodoCounts{Open: 3}, nil, 4, nil, FieldsFull)
	if len(first.Todos) != 4 || !first.HasMore || first.NextCursor != cursorAfter(&rows[3]) || first.Oversized || first.Counts.Open != 3 {
		t.Fatalf("page: %d rows, %+v", len(first.Todos), first.TodoPageMetadata)
	}
	after, err := todolist.DecodePageCursor(first.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	if last := PageOf(rows, assistantwire.TodoCounts{}, nil, 4, &after, FieldsNotes); len(last.Todos) != 2 || last.HasMore || last.NextCursor != "" {
		t.Fatalf("last page: %d rows, %+v", len(last.Todos), last.TodoPageMetadata)
	}
	rows[0].Title = strings.Repeat("x", pageBudgetBytes+1)
	if big := PageOf(rows, assistantwire.TodoCounts{Open: 3}, nil, 4, nil, FieldsFull); len(big.Todos) != 1 || !big.Oversized || !big.HasMore {
		t.Fatalf("one row over the budget: %d rows, %+v", len(big.Todos), big.TodoPageMetadata)
	}
}
