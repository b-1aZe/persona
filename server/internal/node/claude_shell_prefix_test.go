//go:build !node_shard || node_claude

package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
)

// An owner delivery proves both halves of the send: the terminal receives the
// escaped text, and the transcript watcher was started with that same text.
// Escaping only inside the final prompt call would leave localInput(raw) true,
// disable the watcher, and make this confirmed delivery fail.
func TestClaudeTerminalOwnerBangMessage(t *testing.T) {
	const bang = "!echo shell-prefix-fixture"
	plain, ansi := emptyOwnerTmuxScreens(t)
	env := newOwnerTmuxTestNode(t, "idle", plain, ansi, false, false)
	res, err := request(t, env.n, "session.send", map[string]any{
		"session_id": sidA, "text": bang, "client_msg_id": "claude-shell-prefix-owner", "owner_input": true,
	})
	if err != nil {
		t.Fatalf("confirmed owner delivery: %v", err)
	}
	if res["delivered_as"] != peer.DeliveredUserInput {
		t.Fatalf("delivery = %v, want %s", res["delivered_as"], peer.DeliveredUserInput)
	}
	got := env.pane.submitted()
	if len(got) != 1 || got[0].text != " "+bang {
		t.Fatalf("pane submissions = %+v, want one escaped model prompt", got)
	}
	assertOwnerTmuxTranscript(t, env.transcript, " "+bang)
}

// The generic terminal prompt is shared with Codex, TRAE and other agents;
// only Claude's queue/retry wrapper applies Claude Code's input-mode escaping.
func TestClaudeTerminalPromptScope(t *testing.T) {
	pane := &ownerTmuxPane{}
	n := &Node{hosts: host.NewRegistry(pane)}
	const raw = "!status"
	if err := n.terminalInput().Prompt(context.Background(), "tmux:orc:@11.%11", raw); err != nil {
		t.Fatal(err)
	}
	if err := n.promptClaude(context.Background(), "tmux:orc:@11.%11", raw); err != nil {
		t.Fatal(err)
	}
	got := pane.submitted()
	if len(got) != 2 || got[0].text != raw || got[1].text != " "+raw {
		t.Fatalf("generic then Claude prompts = %+v, want %q then %q", got, raw, " "+raw)
	}
}
