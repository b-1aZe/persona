package sessionops_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/desktop"
	"github.com/nwverse/persona/server/internal/proto"
)

// The desktop app's resting session is listed done (Unread) when its last turn ended unseen, idle once seen; a working
// one stays working, and a claude in another terminal stays idle, even one the app's index names.
func TestOutsideDesktopClaudeListedUnreadUntilSeen(t *testing.T) {
	n := startNode(t, nil)
	home := filepath.Dir(n.codexHome)
	base := t.TempDir()
	first, third := filepath.Join(base, "Claude"), filepath.Join(base, "Claude-3p")
	t.Cleanup(desktop.OverrideDirsForTest(func(string) []string { return []string{first, third} }))
	at := false
	t.Cleanup(desktop.OverrideAttendedForTest(func() bool { return at }))

	spawnStandIn := func() int {
		t.Helper()
		cmd := exec.Command("/bin/sleep", "300")
		cmd.Env = []string{"HOME=" + home}
		if err := cmd.Start(); err != nil {
			t.Skipf("no process to stand in for Claude Code: %v", err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd.Process.Pid
	}
	writeProc := func(pid int, fields map[string]any) {
		t.Helper()
		dir := filepath.Join(home, ".claude", "sessions")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		fields["pid"] = pid
		b, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(pid)+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeEntry := func(appDir, name, transcript string, focused, turnEdge int64) {
		t.Helper()
		dir := filepath.Join(appDir, "claude-code-sessions", "account", "org")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"sessionId":"local_%s","cliSessionId":%q,"isArchived":false,"priorCliSessionIds":null,"title":"t","cwd":"/src/app","lastFocusedAt":%d,"lastTurnEdgeAt":%d}`,
			name, transcript, focused, turnEdge)
		if err := os.WriteFile(filepath.Join(dir, "local_"+name+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	listByID := func() map[string]proto.Session {
		t.Helper()
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if got := n.call("sessions.list", map[string]any{}); json.Unmarshal([]byte(got.result), &list) != nil {
			t.Fatalf("sessions.list: %+v", got)
		}
		rows := make(map[string]proto.Session, len(list.Sessions))
		for _, s := range list.Sessions {
			rows[s.SessionID] = s
		}
		return rows
	}

	now := time.Now().UnixMilli()
	const (
		desktopID = "aaaaaaaa-0000-4000-8000-0000000000a1"
		cliID     = "bbbbbbbb-0000-4000-8000-0000000000b2"
	)
	for _, id := range []string{desktopID, cliID} {
		writeClaudeTranscript(t, home, home, id,
			`{"type":"user","uuid":"u1","timestamp":"2026-11-13T09:00:00Z","cwd":"`+home+`","sessionId":"`+id+`","message":{"role":"user","content":"tidy the docs"}}`,
			strings.Repeat(" ", 4096))
	}
	writeEntry(third, "a", desktopID, now-60_000, now-5_000)
	// cliID is a desktop session resumed in a terminal (claude --resume): the app's index names it, but it runs there.
	writeEntry(third, "b", cliID, now-90_000, now-5_000)
	desktopPID := spawnStandIn()
	cliPID := spawnStandIn()
	desktopProc := map[string]any{"sessionId": desktopID, "cwd": home, "kind": "interactive", "entrypoint": "claude-desktop-3p", "status": "idle"}
	writeProc(desktopPID, desktopProc)
	writeProc(cliPID, map[string]any{"sessionId": cliID, "cwd": home, "kind": "interactive", "entrypoint": "cli", "status": "idle"})
	n.configure()

	rows := listByID()
	if s := rows[desktopID]; s.SourceKind != proto.SourceClaudeDesktop || s.Status != proto.StatusDone {
		t.Fatalf("an unseen finished turn: %s %s", s.SourceKind, s.Status)
	}
	if s := rows[cliID]; s.Status != proto.StatusIdle {
		t.Errorf("a claude in another terminal: %s", s.Status)
	}
	desktopProc["status"] = "busy"
	writeProc(desktopPID, desktopProc)
	if s := listByID()[desktopID]; s.Status != proto.StatusWorking {
		t.Errorf("working: %s", s.Status)
	}
	desktopProc["status"] = "idle"
	writeProc(desktopPID, desktopProc)
	at = true // someone comes back to the app, which shows it
	if s := listByID()[desktopID]; s.Status != proto.StatusIdle {
		t.Errorf("seen in the app: %s", s.Status)
	}
}
