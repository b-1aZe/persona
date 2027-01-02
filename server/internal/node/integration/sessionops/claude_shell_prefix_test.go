package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A Claude Code input line beginning with ! is a local shell command, not a
// model prompt. Messages delivered through Persona must keep their meaning
// without activating that input mode, both for a task's first message and for
// a later agent_send/session.send delivery.
func TestClaudeTerminalMessagesDoNotRunBangCommands(t *testing.T) {
	const bang = "!echo shell-prefix-fixture"
	for _, followUp := range []bool{false, true} {
		name := "first task message"
		if followUp {
			name = "follow-up message"
		}
		t.Run(name, func(t *testing.T) {
			n := startNode(t, nil)
			home := os.Getenv("HOME")
			bin := filepath.Join(home, "bin")
			if err := os.MkdirAll(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			fakeClaude := filepath.Join(bin, "claude")
			script := "#!/bin/sh\ncase \" $* \" in\n  *\" auth status \"*) echo '{\"loggedIn\":true,\"authMethod\":\"api_key_helper\",\"apiProvider\":\"firstParty\"}'; exit 0 ;;\n  *\" --version\"*) echo '2.1.308' ;;\nesac\n"
			if err := os.WriteFile(fakeClaude, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			n.t.Setenv("SHELL", "/bin/sh")
			n.t.Setenv("PATH", bin+":"+os.Getenv("PATH")+":/usr/bin:/bin")
			h := n.listenTerminal()
			cwd := filepath.Join(home, "proj")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			const id = "c9999999-1111-4111-8111-111111111111"
			h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"),
				claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
			h.setBeforeAnswer(func(method string, raw json.RawMessage) {
				if method == "pane.send_input" {
					h.configureClaude(id, proto.StatusIdle, cwd)
				}
				if method == "agent.prompt" {
					var p struct {
						Text string `json:"text"`
					}
					if json.Unmarshal(raw, &p) == nil && p.Text != "" {
						if err := appendClaudeTranscriptE(home, cwd, id, claudeUserLine(cwd, p.Text)); err != nil {
							t.Errorf("append transcript: %v", err)
						}
					}
				}
			})
			n.configure()

			startText := bang
			if followUp {
				startText = "initial task"
			}
			if got := n.call("session.start", map[string]any{"launcher": "claude", "cwd": cwd, "session_id": id, "prompt": startText}); got.code != "" || got.result == "" {
				t.Fatalf("session.start: %+v", got)
			}
			n.until("first prompt typed", func() bool {
				return len(h.typedMethods("agent.prompt")) >= 1
			})
			n.untilRow("first prompt confirmed", id, func(s proto.Session) bool {
				return s.Rev > 0 && !s.Starting
			})

			before := 0
			if followUp {
				before = len(h.typedMethods("agent.prompt"))
				more := message("m-bang-followup")
				more["text"] = bang
				read(t, n.ask(send, id, more), delivered)
			}

			want := `{"target":"` + pane + `","text":" ` + bang + `"}`
			got := h.typedMethods("agent.prompt")[before:]
			if len(got) != 1 || got[0] != want {
				t.Fatalf("terminal prompt = %v, want only %s", got, want)
			}
		})
	}
}
