package sessionops_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudeBgEmptyTranscriptPlaceholder(t *testing.T) {
	n := startNode(t, nil)
	home := filepath.Dir(n.codexHome)
	const id = "c8888888-0000-4000-8000-000000000001"

	dir := claudeProjectDir(home, home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("/bin/sleep", "300")
	cmd.Env = []string{"HOME=" + home}
	if err := cmd.Start(); err != nil {
		t.Skipf("no process to stand in for Claude Code: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	sessDir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{
		"pid":       cmd.Process.Pid,
		"sessionId": id,
		"cwd":       home,
		"kind":      "bg",
		"status":    "busy",
		"name":      "Starting session",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, strconv.Itoa(cmd.Process.Pid)+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	n.configure()
	var list struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if got := n.call("sessions.list", map[string]any{}); json.Unmarshal([]byte(got.result), &list) != nil {
		t.Fatalf("sessions.list: %+v", got)
	}
	var rows []proto.Session
	for _, s := range list.Sessions {
		if s.SessionID == id {
			rows = append(rows, s)
		}
	}
	if len(rows) != 1 || rows[0].Title != "Starting session" || rows[0].Rev != 0 || rows[0].LastText != "" || rows[0].UpdatedAt.IsZero() {
		t.Fatalf("empty transcript placeholder: %+v", rows)
	}
}
