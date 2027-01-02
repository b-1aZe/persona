//go:build !windows && (!node_shard || node_claude)

package node

import (
	"context"
	"testing"
	"time"
)

// Public session.send slash-command delivery cases live in
// integration/sessionops/ccplugin_slash_delivery_test.go; this test retains the
// white-box sendOutsidePriority forced-inbox refusal check.
func TestSendOutsidePriorityForcedSlashRefused(t *testing.T) {
	for _, entrypoint := range []string{"cli", "claude-desktop"} {
		t.Run(entrypoint+"/forced inbox", func(t *testing.T) {
			n, f, home := herdrNode(t)
			noPaneEnv(t)
			shortPeerWait(t, time.Second)
			shortPluginWaits(n)
			p := bgTranscript(t, home, home, sidA, "plan")
			inbox := newFakeInbox(t, p)
			writeOutsideClaude(t, home, sidA, entrypoint, "idle", inbox, nil)
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			plugin := startFakePluginAs(t, pluginSocket(t, n), sidA, p, "submit", "0.2.0", nil)
			waitPolling(t, n, sidA)
			ctx, _ := withOwnerDelivery(context.Background())
			handled, err := n.sendOutsidePriority(ctx, sidA, "/compact", nil, peerNow)
			if !handled || !isRefusal(err, peerCommand) {
				t.Fatalf("send: handled=%v, err=%v, want refusal %s", handled, err, peerCommand)
			}
			if got := plugin.messages(); len(got) != 0 {
				t.Errorf("plugin messages = %v, want 0", got)
			}
			if len(inbox.users()) != 0 {
				t.Errorf("command reached inbox: %v", inbox.users())
			}
		})
	}
}
