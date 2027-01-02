package readmodel

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// BoardSection maps the row to a board section and a deterministic sub-section priority, respecting the
// server-computed view when present.
func (row *listedTodo) BoardSection() (section assistantwire.TodoBoardSectionKey, subOrder int) {
	reviewPending := row.Supervision != nil && row.Supervision.State == todobook.ReviewPending
	if sec, sub, ok := workspace.ClassifyViewSection(row.StateSection, row.View, row.Cancelled(), reviewPending); ok {
		return sec, sub
	}
	activeAgent := false
	for _, a := range row.Agents {
		if a.ReleasedAt == nil && a.DismissedAt == nil {
			activeAgent = true
			break
		}
	}
	needsUser := row.StartError != "" || row.Ask != nil || (row.Supervision != nil && row.Supervision.State == todobook.ReviewNeedsUser)
	waiting := (row.Supervision != nil && row.Supervision.State == todobook.ReviewParked) || row.Wait != nil || gates.OpenNonDraftPR(row.RepoGate)
	return workspace.ClassifyFallbackSection(row.Cancelled(), row.ClosedForGood(), row.SomedayUntil != nil, needsUser, reviewPending, waiting, activeAgent)
}

// BoardRows are the rows as the board's projection reads them.
func BoardRows(items []ListedTodo) []workspace.Row {
	rows := make([]workspace.Row, len(items))
	for i := range items {
		rows[i] = boardRow{&items[i]}
	}
	return rows
}

// BoardRow is row as the board's projection reads it.
func BoardRow(row *ListedTodo) workspace.Row { return boardRow{row} }

// boardRow is a listed to-do as the board's projection reads it (workspace.Row).
type boardRow struct{ t *listedTodo }

func (r boardRow) ID() string                                        { return r.t.ID }
func (r boardRow) PartOf() string                                    { return r.t.PartOf }
func (r boardRow) Section() (assistantwire.TodoBoardSectionKey, int) { return r.t.BoardSection() }
func (r boardRow) Stated() bool                                      { return r.t.StateSection != "" }
func (r boardRow) View() *assistantwire.TodoSummary                  { return r.t.View }
func (r boardRow) Quiet() bool                                       { return r.t.Quiet }
func (r boardRow) ItemType() string {
	if itemType := strings.TrimSpace(r.t.ItemType); itemType != "" {
		return itemType
	}
	return todobook.EffectiveItemType(r.t.Todo, false)
}
func (r boardRow) Direction() string                             { return r.t.EffectiveDirectionID }
func (r boardRow) DirectionName() string                         { return r.t.EffectiveDirectionName }
func (r boardRow) Project() string                               { return r.t.Project }
func (r boardRow) ChildSummary() *assistantwire.TodoChildSummary { return r.t.ChildSummary }
func (r boardRow) ParentTitle() string                           { return r.t.ParentTitle }
func (r boardRow) CreatedAt() time.Time                          { return r.t.CreatedAt }
func (r boardRow) Carriable() bool {
	return workspace.ViewCarriedByParent(r.t.PartOf, r.t.ID, true, false, false, strings.HasPrefix(r.t.ID, acceptance.OutsideTaskPrefix))
}

// SumChildren computes read-only direct-child rollups from already-projected views and attaches ChildSummary only to
// parents with at least one direct child.
func SumChildren(list []ListedTodo, views []assistantwire.TodoSummary) {
	if len(list) == 0 || len(views) == 0 {
		return
	}
	byParent := make(map[string]*assistantwire.TodoChildSummary)
	for i := range list {
		if i >= len(views) {
			break
		}
		parentID := strings.TrimSpace(list[i].PartOf)
		if parentID == "" || parentID == list[i].ID {
			continue
		}
		sum := byParent[parentID]
		if sum == nil {
			sum = &assistantwire.TodoChildSummary{}
			byParent[parentID] = sum
		}
		sum.Total++
		v := views[i]
		if workspace.ViewIsClosed(v) {
			sum.Done++
			continue
		}
		if !workspace.ViewCountsAsOpen(v) {
			continue
		}
		sum.Open++
		switch {
		case workspace.ViewNeedsYou(v, list[i].Quiet):
			sum.NeedsYou++
		case v.Section == assistantwire.TodoListSectionWorking || v.Phase == assistantwire.TodoPhaseWorking:
			sum.Working++
		}
	}
	for i := range list {
		if sum := byParent[list[i].ID]; sum != nil && sum.Total > 0 {
			list[i].ChildSummary = sum
		}
	}
}

// NameParents resolves direct parents before pagination can remove their rows. Callers provide the
// complete device list so the title comes from the same rows as the board and counts.
func NameParents(list []ListedTodo) {
	titles := make(map[string]string, len(list))
	for i := range list {
		titles[list[i].ID] = list[i].Title
	}
	for i := range list {
		row := &list[i]
		if parentID := strings.TrimSpace(row.PartOf); parentID != "" && parentID != row.ID {
			row.ParentTitle = strings.TrimSpace(titles[parentID])
		}
		if coverID := strings.TrimSpace(row.CoveredBy); coverID != "" && coverID != row.ID {
			row.CoveredByTitle = strings.TrimSpace(titles[coverID])
		}
	}
}
