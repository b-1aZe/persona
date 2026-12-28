package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// pendingLaunchHub wraps workspaceStartHub to hold a targeted session.start RPC on a channel
// (no fixed sleeps) and simulate the node's workspace_start_in_flight guard if a second
// session.start arrives concurrently for the same workspace.
type pendingLaunchHub struct {
	*workspaceStartHub
	mu          sync.Mutex
	holdNext    bool
	heldCwd     string
	entered     chan string
	release     chan struct{}
	failErr     error
	startCalls  int
	inFlightErr int
}

func newPendingLaunchHub(home, repoRoot string) *pendingLaunchHub {
	ws := newWorkspaceStartHub(home, repoRoot)
	for i := range ws.devices {
		if ws.devices[i].ID == "box" {
			ws.devices[i].ScratchWorkspace = true
		}
	}
	return &pendingLaunchHub{
		workspaceStartHub: ws,
		entered:           make(chan string, 4),
		release:           make(chan struct{}),
	}
}

func (h *pendingLaunchHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == proto.MethodStartStatus {
		return json.Marshal(proto.StartStatus{State: proto.StartStatusUnknown})
	}
	if p.Method == w.DeviceLaunchersCheck || p.Method == "launcher.check" {
		return json.Marshal(proto.LauncherCheck{OK: true})
	}
	if p.Method == nodeproto.MethodWorkspaceScratchPrepare {
		var req nodeproto.ScratchWorkspaceRequest
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &req)
		return json.Marshal(nodeproto.ScratchWorkspaceResult{
			Path:    h.home + "/.persona/scratch/" + string(req.TodoID),
			Created: !req.DryRun,
		})
	}
	if p.Method == w.DeviceSessionStart || p.Method == devicewire.MethodStartBackendSession {
		var m map[string]any
		b, _ := json.Marshal(p.Params)
		_ = json.Unmarshal(b, &m)
		cwd, _ := m["cwd"].(string)

		h.mu.Lock()
		h.startCalls++
		if h.heldCwd != "" && h.heldCwd == cwd {
			h.inFlightErr++
			h.mu.Unlock()
			return nil, &rpc.Error{
				Code:    proto.CodeWorkspaceStartInFlight,
				Message: "Another task session is already starting in this workspace.",
			}
		}
		if h.failErr != nil {
			err := h.failErr
			h.failErr = nil
			h.mu.Unlock()
			return nil, err
		}
		hold := h.holdNext
		rel := h.release
		if hold {
			h.holdNext = false
			h.heldCwd = cwd
		}
		h.mu.Unlock()

		if hold {
			h.entered <- cwd
			select {
			case <-rel:
			case <-ctx.Done():
				h.mu.Lock()
				if h.heldCwd == cwd {
					h.heldCwd = ""
				}
				h.mu.Unlock()
				return nil, ctx.Err()
			}
			h.mu.Lock()
			if h.heldCwd == cwd {
				h.heldCwd = ""
			}
			h.mu.Unlock()
		}
	}
	return h.workspaceStartHub.DeviceCall(ctx, p)
}

func (h *pendingLaunchHub) calls() (starts, inFlightRejects int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.startCalls, h.inFlightErr
}

func parseTaskGetReply(t *testing.T, raw string) (phase, workingReason, idleReason, startErr string, hasStartFailure bool, agentCount int) {
	t.Helper()
	var doc struct {
		Task struct {
			Phase        string `json:"phase"`
			StartError   string `json:"start_error"`
			StartFailure any    `json:"start_failure"`
			Working      *struct {
				Reason string `json:"reason"`
			} `json:"working"`
			Idle *struct {
				Reason string `json:"reason"`
			} `json:"idle"`
			Agents []struct {
				SessionID  string     `json:"session_id"`
				ReleasedAt *time.Time `json:"released_at"`
			} `json:"agents"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode task_get: %v\nraw=%s", err, raw)
	}
	if doc.Task.Working != nil {
		workingReason = doc.Task.Working.Reason
	}
	if doc.Task.Idle != nil {
		idleReason = doc.Task.Idle.Reason
	}
	for _, a := range doc.Task.Agents {
		if a.ReleasedAt == nil && a.SessionID != "" {
			agentCount++
		}
	}
	return doc.Task.Phase, workingReason, idleReason, doc.Task.StartError, doc.Task.StartFailure != nil, agentCount
}

func feedHasFailedReceipt(t *testing.T, s *assistant.Service, convID, todoID string) bool {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/assistant/conversations/"+convID+"/feed", nil)
	if code != http.StatusOK {
		t.Fatalf("GET feed = %d: %s", code, body)
	}
	var resp struct {
		Items []struct {
			Kind string `json:"kind"`
			Ref  string `json:"ref"`
			Body struct {
				State string `json:"state"`
			} `json:"body"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	for _, item := range resp.Items {
		if item.Kind == "receipt" && item.Ref == todoID && item.Body.State == "failed" {
			return true
		}
	}
	return false
}

// Regression for #44915:
//  1. While the first session.start is still in flight, task_get and task list views must report
//     phase="working", working.reason="starting" (never phase="idle", idle.reason="queued").
//  2. A duplicate task_plan using continues=A (and todo_id=A) or reuse todo_id=A while A's launch
//     is still in flight must be refused cleanly without hitting the node's workspace_start_in_flight
//     guard, without creating a "Didn't start" receipt, and without corrupting A's state.
//  3. Once the original session.start returns, A attaches the live session cleanly with no stale
//     start_failed state or retry affordance.
func TestInFlightSessionStartProjectsStartingAndBlocksDuplicateContinues(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	hub.mu.Lock()
	hub.holdNext = true
	hub.mu.Unlock()
	released := false
	releaseStart := func() {
		if !released {
			released = true
			close(hub.release)
		}
	}
	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()
	defer releaseStart()

	// 1. Dispatch initial task in a fresh scratch workspace on box.
	planOut, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Slow Windows launch",
			"goal":       "Verify slow start handling",
			"role":       "worker",
			"machine":    "box",
			"workspace":  "scratch",
			"prompt":     "Run checks in scratch workspace",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	})
	if err != nil {
		t.Fatalf("initial task_plan: %v", err)
	}
	var startedCwd string
	select {
	case startedCwd = <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for initial session.start; planOut=%s", planOut)
	}

	todoID, _, _, _, found := findTodoByTitle(t, s, "Slow Windows launch")
	if !found || todoID == "" {
		t.Fatalf("expected created todo while start is in flight")
	}

	// 2. While session.start is in flight, task_get AND GET /api/v1/todos MUST project working/starting (not idle/queued).
	getRaw, err := runToolJSON(t, s, "conv1", "task_get", map[string]any{"id": todoID})
	if err != nil {
		t.Fatalf("task_get while in-flight: %v", err)
	}
	phase, workReason, idleReason, startErr, hasFail, agentCount := parseTaskGetReply(t, getRaw)
	if phase != "working" || workReason != "starting" || idleReason != "" {
		t.Fatalf("task_get during in-flight session.start = phase:%q working.reason:%q idle.reason:%q, want phase:working working.reason:starting\nraw=%s",
			phase, workReason, idleReason, getRaw)
	}
	if startErr != "" || hasFail || agentCount != 0 {
		t.Fatalf("unexpected failure/agent during in-flight start: startErr=%q hasFail=%v agents=%d", startErr, hasFail, agentCount)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/tasks", nil); code != http.StatusOK {
		t.Fatalf("GET /api/v1/tasks while in-flight = %d: %s", code, body)
	} else if !strings.Contains(string(body), `"phase":"working"`) || !strings.Contains(string(body), `"reason":"starting"`) {
		t.Fatalf("GET /api/v1/tasks during in-flight start did not project working/starting: %s", body)
	}

	// 3. Supervisor attempts a duplicate continuation (continues=A, todo_id=A) on the same workspace.
	if dupOut, dupErr := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":         "Slow Windows launch",
			"goal":          "Retry unattended task",
			"role":          "worker",
			"machine":       "box",
			"cwd":           startedCwd,
			"workspace":     map[string]any{"existing": startedCwd, "queue": false},
			"continues":     todoID,
			"todo_id":       todoID,
			"continues_why": "Task appeared idle while start was still pending",
			"prompt":        "Continue running checks",
			"done_when":     []string{"Checks completed"},
			"permission":    "default",
		}},
	}); dupErr == nil {
		t.Fatalf("duplicate continues task_plan while session.start is in flight succeeded unexpectedly: %s", dupOut)
	} else if !strings.Contains(dupErr.Error(), "starting again") {
		t.Fatalf("duplicate continues task_plan failed with unexpected reason: %v", dupErr)
	}

	// 4. Plain reuse_todo (todo_id=A without continues) must also be refused while in flight.
	if dupOut, dupErr := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Slow Windows launch",
			"goal":       "Reuse pending launch",
			"role":       "worker",
			"machine":    "box",
			"cwd":        startedCwd,
			"todo_id":    todoID,
			"prompt":     "Run checks again",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); dupErr == nil {
		t.Fatalf("duplicate todo_id task_plan while session.start is in flight succeeded unexpectedly: %s", dupOut)
	} else if !strings.Contains(dupErr.Error(), "starting again") {
		t.Fatalf("duplicate todo_id task_plan failed with unexpected reason: %v", dupErr)
	}

	// 5. Starting a pre-saved waiting plan targeting the same to-do while the initial start is in flight
	// must be refused at claimTodoTakeover without touching the original plan or calling session.start.
	waitingTasks, err := json.Marshal([]map[string]any{{
		"title":         "Pre-saved duplicate continuation",
		"goal":          "Duplicate saved plan",
		"role":          "worker",
		"machine":       "box",
		"cwd":           startedCwd,
		"continues":     todoID,
		"reuse_todo":    todoID,
		"continues_why": "Saved before start",
		"prompt":        "Continue checks",
		"done_when":     []string{"Checks completed"},
		"permission":    "default",
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: "plan_waiting_dup", Conversation: "conv1", Tasks: waitingTasks, State: "open", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/task-plans/plan_waiting_dup/start", map[string]any{}); code != http.StatusOK {
		t.Fatalf("POST waiting dup start = %d: %s", code, body)
	} else if !strings.Contains(string(body), "starting again") {
		t.Fatalf("waiting dup plan did not refuse with starting again: %s", body)
	}

	starts, inFlightRejects := hub.calls()
	if starts != 1 || inFlightRejects != 0 {
		t.Fatalf("node session.start calls = %d (workspace_start_in_flight rejects = %d), want 1 call and 0 rejects",
			starts, inFlightRejects)
	}
	if feedHasFailedReceipt(t, s, "conv1", todoID) {
		t.Fatalf("unexpected failed receipt posted while original start is still in flight")
	}

	// 5. Release the original session.start and verify clean attachment and state.
	releaseStart()
	waitWorkspaceCond(t, "original session linked", func() bool {
		_, _, _, agents, ok := findTodoByTitle(t, s, "Slow Windows launch")
		return ok && len(agents) == 1
	})

	row, err := database.GetTodo(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if row.DoneAt != nil || row.StartError != "" {
		t.Fatalf("persisted todo corrupted after original start succeeded: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
	}
	st, err := database.ReadTodoState(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State.Lifecycle != "open" || st.State.ExecutionState != "running" {
		t.Fatalf("persisted todo state = %+v, want lifecycle=open execution_state=running", st.State)
	}
	getAfter, err := runToolJSON(t, s, "conv1", "task_get", map[string]any{"id": todoID})
	if err != nil {
		t.Fatalf("task_get after attach: %v", err)
	}
	phase, _, _, startErr, hasFail, agentCount = parseTaskGetReply(t, getAfter)
	if phase != "working" || startErr != "" || hasFail || agentCount != 1 {
		t.Fatalf("task_get after attach = phase:%q startErr:%q hasFail:%v agents:%d\nraw=%s",
			phase, startErr, hasFail, agentCount, getAfter)
	}
	if feedHasFailedReceipt(t, s, "conv1", todoID) {
		t.Fatalf("unexpected failed receipt after original start succeeded")
	}
}

// Regression for #44915 late-attachment settlement:
// Even if a to-do was marked start_failed while its original session.start was still pending on the node
// (e.g., from a rejected duplicate attempt or premature timeout), when the original session.start succeeds
// and links its live session, the to-do must recover from start_failed to running, clear DoneAt and StartError,
// and drop any misleading Retry affordance.
func TestLateOriginalSessionAttachmentClearsStaleStartFailed(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	hub.mu.Lock()
	hub.holdNext = true
	hub.mu.Unlock()
	released := false
	releaseStart := func() {
		if !released {
			released = true
			close(hub.release)
		}
	}
	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()
	defer releaseStart()

	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Late attach recovery",
			"goal":       "Recover from stale start_failed",
			"role":       "worker",
			"machine":    "box",
			"workspace":  "scratch",
			"prompt":     "Run checks",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); err != nil {
		t.Fatalf("task_plan: %v", err)
	}
	select {
	case <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for session.start")
	}

	todoID, _, _, _, found := findTodoByTitle(t, s, "Late attach recovery")
	if !found || todoID == "" {
		t.Fatal("todo not created")
	}

	// Simulate an external/duplicate failure having written start_failed on the to-do while the original
	// session.start RPC is still pending on the node.
	if _, err := database.FailTodo(ctx, todoID, "Another task session is already starting in this workspace.", time.Now().UTC()); err != nil {
		t.Fatalf("FailTodo: %v", err)
	}

	// Release the original session.start so it returns success and links the session.
	releaseStart()
	waitWorkspaceCond(t, "original session linked in service memory and DB", func() bool {
		_, startErr, doneAt, agents, ok := findTodoByTitle(t, s, "Late attach recovery")
		return ok && doneAt == nil && startErr == "" && len(agents) == 1
	})

	row, err := database.GetTodo(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if row.DoneAt != nil || row.StartError != "" {
		t.Fatalf("stale start_failed remained after original session attached: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
	}

	st, err := database.ReadTodoState(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	if st.State.Lifecycle != "open" || st.State.ExecutionState != "running" {
		t.Fatalf("persisted state after late attach = %+v, want lifecycle=open execution_state=running", st.State)
	}

	getRaw, err := runToolJSON(t, s, "conv1", "task_get", map[string]any{"id": todoID})
	if err != nil {
		t.Fatalf("task_get after late attach: %v", err)
	}
	phase, _, _, startErr, hasFail, agentCount := parseTaskGetReply(t, getRaw)
	if phase != "working" || startErr != "" || hasFail || agentCount != 1 {
		t.Fatalf("task_get after late attach = phase:%q startErr:%q hasFail:%v agents:%d\nraw=%s",
			phase, startErr, hasFail, agentCount, getRaw)
	}
}

// Control test for #44915:
//  1. A genuine start failure still records start_failed and allows manual Retry to succeed.
//  2. Completing a task by hand while its session.start is in flight still keeps the task closed
//     and attaches the late agent so the close loop can retire it (#1396/#2954).
func TestGenuineStartFailureRetryAndUserDonePreserved(t *testing.T) {
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	t.Run("genuine_start_failure_still_retries", func(t *testing.T) {
		_, store := openTerminalTestDB(t)
		ctx := t.Context()
		if err := store.PutSetting(ctx, "assistant", map[string]any{
			"machine_id": "server",
			"main":       "conv1",
		}); err != nil {
			t.Fatal(err)
		}
		hub := newPendingLaunchHub(homeDir, repoRoot)
		hub.mu.Lock()
		hub.failErr = &rpc.Error{Code: "launcher_failed", Message: "codex exited during startup"}
		hub.mu.Unlock()

		s := newService(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return store },
			Modules: []modapi.Module{},
			Logf:    safeTestLogf(t),
		})
		defer s.Close()

		if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
			"tasks": []map[string]any{{
				"title":      "Genuine failure task",
				"goal":       "Verify retry still works",
				"role":       "worker",
				"machine":    "box",
				"workspace":  "scratch",
				"prompt":     "Run build",
				"done_when":  []string{"Build passes"},
				"permission": "default",
			}},
		}); err != nil {
			t.Fatalf("task_plan: %v", err)
		}
		var todoID string
		waitWorkspaceCond(t, "genuine failure recorded", func() bool {
			id, startErr, doneAt, _, ok := findTodoByTitle(t, s, "Genuine failure task")
			if ok && doneAt != nil && strings.Contains(startErr, "codex exited") {
				todoID = id
				return true
			}
			return false
		})

		code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/retry", map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("POST retry = %d: %s", code, body)
		}
		waitWorkspaceCond(t, "retry attached live session", func() bool {
			_, startErr, doneAt, agents, ok := findTodoByTitle(t, s, "Genuine failure task")
			return ok && doneAt == nil && startErr == "" && len(agents) == 1
		})
	})

	t.Run("user_completed_while_starting_stays_closed", func(t *testing.T) {
		database, store := openTerminalTestDB(t)
		ctx := t.Context()
		if err := store.PutSetting(ctx, "assistant", map[string]any{
			"machine_id": "server",
			"main":       "conv1",
		}); err != nil {
			t.Fatal(err)
		}
		hub := newPendingLaunchHub(homeDir, repoRoot)
		hub.mu.Lock()
		hub.holdNext = true
		hub.mu.Unlock()
		released := false
		releaseStart := func() {
			if !released {
				released = true
				close(hub.release)
			}
		}
		t.Cleanup(releaseStart)

		s := newService(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return store },
			Modules: []modapi.Module{},
			Logf:    safeTestLogf(t),
		})
		defer s.Close()

		if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
			"tasks": []map[string]any{{
				"title":      "User done during start",
				"goal":       "Verify manual Done stays closed",
				"role":       "worker",
				"machine":    "box",
				"workspace":  "scratch",
				"prompt":     "Run check",
				"done_when":  []string{"Check done"},
				"permission": "default",
			}},
		}); err != nil {
			t.Fatalf("task_plan: %v", err)
		}
		select {
		case <-hub.entered:
		case <-time.After(15 * time.Second):
			t.Fatal("timed out waiting for session.start")
		}
		todoID, _, _, _, found := findTodoByTitle(t, s, "User done during start")
		if !found {
			t.Fatal("todo not found")
		}
		// User manually marks the task done while its start is still in flight.
		code, body := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})
		if code != http.StatusOK {
			t.Fatalf("PATCH done=true = %d: %s", code, body)
		}

		releaseStart()
		waitWorkspaceCond(t, "late agent attached to closed todo", func() bool {
			agents, err := database.ListAllTodoAgents(ctx)
			if err != nil {
				return false
			}
			for _, a := range agents {
				if a.TodoID == todoID && a.ReleasedAt == nil {
					return true
				}
			}
			return false
		})

		row, err := database.GetTodo(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if row.DoneAt == nil || row.StartError != "" {
			t.Fatalf("user-completed todo reopened or corrupted: DoneAt=%v StartError=%q", row.DoneAt, row.StartError)
		}
		st, err := database.ReadTodoState(ctx, todoID)
		if err != nil {
			t.Fatal(err)
		}
		if st.State.Lifecycle != "closed" {
			t.Fatalf("user-completed todo lifecycle = %q, want closed", st.State.Lifecycle)
		}
	})
}

// Regression for PR #45363 P1 review (discussion_r5069149835):
// When a queued/replayed launch with persisted start_attempt, queue, and todo_run recovers a to-do
// from start_failed -> running on late session.start completion, the started plan's persisted todo_run
// must be rebound atomically to the new run_epoch so sameStartSettlement accepts the recovered launch
// and clears start_attempt, queue, and stale error fields cleanly.
func TestLateOriginalReconnectLaunchRebindsPlanEpochAndClearsAttemptAndQueue(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx := t.Context()
	if err := store.PutSetting(ctx, "assistant", map[string]any{
		"machine_id": "server",
		"main":       "conv1",
	}); err != nil {
		t.Fatal(err)
	}
	const homeDir = "/home/me"
	const repoRoot = homeDir + "/code/app"

	hub := newPendingLaunchHub(homeDir, repoRoot)
	for i := range hub.devices {
		if hub.devices[i].ID == "box" {
			hub.devices[i].StartIdempotency = true
		}
	}
	// First session.start hits offline -> parks machine_reconnect queue with persisted start_attempt + todo_run.
	// Second session.start (replayed on NodeConnected) blocks deterministically on hub.entered / hub.release.
	hub.mu.Lock()
	hub.failErr = &rpc.Error{Code: devicewire.CodeMachineOffline, Message: "machine offline"}
	hub.holdNext = true
	hub.mu.Unlock()
	released := false
	releaseStart := func() {
		if !released {
			released = true
			close(hub.release)
		}
	}

	s := newService(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    safeTestLogf(t),
	})
	defer s.Close()
	defer releaseStart()

	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{
		"tasks": []map[string]any{{
			"title":      "Queued reconnect recovery",
			"goal":       "Verify atomic plan todo_run rebind on start_failed recovery",
			"role":       "worker",
			"machine":    "box",
			"cwd":        repoRoot,
			"workspace":  map[string]any{"existing": repoRoot, "queue": false},
			"prompt":     "Run checks after reconnect",
			"done_when":  []string{"Checks completed"},
			"permission": "default",
		}},
	}); err != nil {
		t.Fatalf("task_plan: %v", err)
	}

	type storedTask struct {
		TodoID       string          `json:"todo_id"`
		StartOpID    string          `json:"start_op_id"`
		Error        string          `json:"error"`
		Run          *db.TodoRun     `json:"todo_run"`
		StartAttempt json.RawMessage `json:"start_attempt"`
		Queue        *struct {
			Key     string `json:"key"`
			Claimed bool   `json:"claimed"`
		} `json:"queue"`
	}
	loadStartedPlanTask := func(todoID string) (planID string, task storedTask, hasQueue bool, ok bool) {
		var tasksRaw json.RawMessage
		err := database.QueryRow(ctx, `SELECT id, tasks, COALESCE(has_queue, false) FROM task_plans
			WHERE conversation = 'conv1' AND state = 'started'
			  AND tasks @> jsonb_build_array(jsonb_build_object('todo_id', $1::text))
			ORDER BY created_at DESC LIMIT 1`, todoID).Scan(&planID, &tasksRaw, &hasQueue)
		if err != nil {
			return "", storedTask{}, false, false
		}
		var tasks []storedTask
		if err := json.Unmarshal(tasksRaw, &tasks); err != nil || len(tasks) == 0 {
			return "", storedTask{}, false, false
		}
		return planID, tasks[0], hasQueue, true
	}

	var todoID, planID string
	var beforeRun db.TodoRun
	waitWorkspaceCond(t, "reconnect queue and start_attempt persisted on plan", func() bool {
		id, _, _, _, found := findTodoByTitle(t, s, "Queued reconnect recovery")
		if !found || id == "" {
			return false
		}
		pid, pt, hasQueue, ok := loadStartedPlanTask(id)
		if !ok || pt.Run == nil || len(pt.StartAttempt) == 0 || pt.Queue == nil || pt.Queue.Key != "machine_reconnect" || pt.Queue.Claimed || !hasQueue {
			return false
		}
		todoID, planID, beforeRun = id, pid, *pt.Run
		return true
	})

	// Trigger reconnect replay: dispatchReconnectStart claims queue and blocks inside session.start.
	s.NodeConnected(ctx, "box")
	select {
	case <-hub.entered:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for replayed session.start after NodeConnected")
	}

	// Verify queue is claimed while session.start is in flight, then mark the todo start_failed.
	if _, pt, _, ok := loadStartedPlanTask(todoID); !ok || pt.Queue == nil || !pt.Queue.Claimed {
		t.Fatalf("expected claimed reconnect queue while in-flight, got ok=%v task=%+v", ok, pt)
	}
	if _, err := database.FailTodo(ctx, todoID, "Another task session is already starting in this workspace.", time.Now().UTC(), &beforeRun); err != nil {
		t.Fatalf("FailTodo while reconnect launch in flight: %v", err)
	}

	// Release the in-flight session.start: recovery must link the session, advance run_epoch, rebind
	// the persisted plan's todo_run atomically, and let patchSettlementTask clear start_attempt + queue.
	releaseStart()
	waitWorkspaceCond(t, "recovered session linked and plan start_attempt/queue cleared", func() bool {
		_, startErr, doneAt, agents, ok := findTodoByTitle(t, s, "Queued reconnect recovery")
		if !ok || doneAt != nil || startErr != "" || len(agents) != 1 {
			return false
		}
		_, pt, hasQueue, pok := loadStartedPlanTask(todoID)
		return pok && pt.Queue == nil && !hasQueue && len(pt.StartAttempt) == 0 && pt.StartOpID == ""
	})

	dbRun, err := database.ReadTodoRun(ctx, todoID)
	if err != nil {
		t.Fatal(err)
	}
	wantRun := db.TodoRun{ReopenEpoch: beforeRun.ReopenEpoch, RunEpoch: beforeRun.RunEpoch + 1}
	if dbRun != wantRun {
		t.Fatalf("DB todo run after recovery = %+v, want %+v", dbRun, wantRun)
	}
	gotPlanID, pt, hasQueue, ok := loadStartedPlanTask(todoID)
	if !ok || gotPlanID != planID {
		t.Fatalf("started plan %s missing after recovery: ok=%v got=%q", planID, ok, gotPlanID)
	}
	if pt.Run == nil || *pt.Run != wantRun {
		t.Fatalf("persisted plan todo_run after recovery = %+v, want %+v", pt.Run, wantRun)
	}
	if pt.Queue != nil || hasQueue || len(pt.StartAttempt) != 0 || pt.StartOpID != "" || pt.Error != "" {
		t.Fatalf("stale settlement state left in plan after recovery: task=%+v hasQueue=%v", pt, hasQueue)
	}
}
