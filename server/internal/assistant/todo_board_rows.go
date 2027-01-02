package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The board projection's root side (#15774): the section constants, the options a board read passes and a listed
// to-do's effective direction. The projection itself is task/workspace's, and todo/readmodel has the section a listed
// to-do files under and the rows as the projection reads them; the functions below keep the names the rest of the root
// calls them by.

const (
	boardSectionNeedsYou      = assistantwire.TodoBoardSectionKeyNeedsYou
	boardSectionCanWait       = assistantwire.TodoBoardSectionKeyCanWait
	boardSectionInProgress    = assistantwire.TodoBoardSectionKeyInProgress
	boardSectionPendingReview = assistantwire.TodoBoardSectionKeyPendingReview
	boardSectionWaiting       = assistantwire.TodoBoardSectionKeyWaiting
	boardSectionTodo          = assistantwire.TodoBoardSectionKeyTodo
	boardSectionSomeday       = assistantwire.TodoBoardSectionKeySomeday
	boardSectionDone          = assistantwire.TodoBoardSectionKeyDone
	boardSectionCancelled     = assistantwire.TodoBoardSectionKeyCancelled
)

type todoBoardOptions struct {
	foldChildren        bool
	includeOpenChildren bool
	listCounts          *assistantwire.TodoCounts // Legacy rollup. When nil, count all tasks in their own buckets.
}

// buildTodoBoardProjectionWithOptions deterministically computes the complete server-owned board projection tree
// for GET /api/v1/todos under todos_v2=true from the projected rows and their list counts.
func buildTodoBoardProjectionWithOptions(items []listedTodo, directions map[string]string, foldChildren bool, listCounts assistantwire.TodoCounts) *assistantwire.TodoBoardProjection {
	return workspace.Project(listedBoardRows(items), directions, foldChildren, false, &listCounts)
}

func boardCountsFromSections(sections map[assistantwire.TodoBoardSectionKey]int, list assistantwire.TodoCounts) assistantwire.TodoBoardCounts {
	return workspace.SectionCounts(sections, list)
}

func todoBoardCarried(row, parent listedTodo, parentSection assistantwire.TodoBoardSectionKey) bool {
	return workspace.Carried(readmodel.BoardRow(&row), readmodel.BoardRow(&parent), parentSection)
}

func isBoardOpenSection(section assistantwire.TodoBoardSectionKey) bool {
	return workspace.OpenSection(section)
}

// classifyBoardSection maps a listedTodo to a board section and a deterministic sub-section priority.
func classifyBoardSection(t listedTodo) (section assistantwire.TodoBoardSectionKey, subOrder int) {
	return t.BoardSection()
}

// populateTodoEffectiveDirections attaches read-only effective_direction_id and
// effective_direction_name onto each listedTodo in items. Callers must invoke this only when
// todos_v2 is enabled.
func (s *Service) populateTodoEffectiveDirections(items []listedTodo, directions map[string]string) {
	if len(items) == 0 {
		return
	}
	resolved := s.directionOwners(items, true).resolveEffectiveDirections(items, directions)
	for i := range items {
		dirID := resolved[items[i].ID]
		items[i].EffectiveDirectionID = dirID
		items[i].EffectiveDirectionName = strings.TrimSpace(directions[dirID])
	}
}

// resolveEffectiveDirections is each of items' effective direction, by to-do id (workspace.EffectiveDirections).
func (tb *treeBuild) resolveEffectiveDirections(items []listedTodo, directions map[string]string) map[string]string {
	rows := make([]workspace.DirectionRow, len(items))
	for i := range items {
		rows[i] = listedDirectionRow{tb, &items[i]}
	}
	return workspace.EffectiveDirections(rows, directions)
}

func listedBoardRows(items []listedTodo) []workspace.Row { return readmodel.BoardRows(items) }

// listedDirectionRow is a listed to-do as its effective direction is resolved (workspace.DirectionRow), its owner as tb
// reads it.
type listedDirectionRow struct {
	tb *treeBuild
	t  *listedTodo
}

func (r listedDirectionRow) ID() string            { return r.t.ID }
func (r listedDirectionRow) PartOf() string        { return r.t.PartOf }
func (r listedDirectionRow) OwnDirection() string  { return r.t.DirectionID }
func (r listedDirectionRow) DirectionStored() bool { return r.t.DirectionStored }
func (r listedDirectionRow) Owner() string         { return r.tb.taskOwner(r.t.Todo) }
func (r listedDirectionRow) Origin() string        { return r.t.Origin }
