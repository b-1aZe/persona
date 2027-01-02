package assistant

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Reads of the to-dos in pages (#14506, #15683): todo/readmodel cuts the page and says how to read the next one. The
// names below are those the rest of the root calls its bounds by.
const (
	todoPageLimitDefault = todolist.PageLimitDefault
	todoPageLimitMax     = todolist.PageLimitMax
	todoCursorMaxLen     = todolist.CursorMaxLen
)

// todoPageCursor is where the next page starts: the last row's created_at and id, in the list's order.
type todoPageCursor = todolist.Cursor

var (
	errTodoPageCursor = todolist.ErrPageCursor
)

func decodeTodoPageCursor(raw string) (todoPageCursor, error) {
	return todolist.DecodePageCursor(raw)
}

// boundedTodoList answers an opt-in bounded list: every open to-do plus the first closedLimit closed ones.
func boundedTodoList(list []listedTodo, closedLimit int) (rows []listedTodo, next string, hasMore bool) {
	return readmodel.Bounded(list, closedLimit)
}

// writeTodoPage answers GET /api/v1/todos's paginated read; p is the projection of the whole visible list, which the
// counts describe.
func writeTodoPage(w http.ResponseWriter, list []listedTodo, p todoProjection, sharedBlockers []assistantwire.TodoSharedBlocker, limit int, after *todoPageCursor, fields string) {
	apierr.WriteJSON(w, readmodel.PageOf(list, p.counts(), sharedBlockers, limit, after, fields))
}
