package assembly_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/undelivered"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The Health-disabled gate and reaction settlement are optional constructor-option hooks in undelivered. This drives
// KeepUndelivered and DropWaiting through the real assembly constructor: ConversationDisabled must refuse the keep
// before any conversation, settings or store question, and SettleReaction must fire when a kept message is dropped.
func TestUndeliveredConversationDisabledPort(t *testing.T) {
	base := platformtest.NewBase(t)
	var gotMachine, gotSession string
	component := assembly.NewUndelivered(base, base, nil, assembly.UndeliveredPorts{
		ClaimSupervisorSettleLocked: func(undelivered.KeptMessage) func(context.Context) { return func(context.Context) {} },
		ConversationAvailable:       func(context.Context, string, string) error { return nil },
		ConversationDisabled: func(_ context.Context, machine, session string) bool {
			gotMachine, gotSession = machine, session
			return true
		},
		DrainQueued:              func(string, string) {},
		MarkSupervisorSettleKept: func(assistantwire.SessionRef, string, time.Time) {},
		MessageParams: func(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
			return p.Params, nil
		},
		ReapSupervisorSettles: func(time.Time) {},
		WithOwnerRelayLater: func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
			return func(bool) {}, nil
		},
	})
	_, err := component.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"client_msg_id": "msg-1", "text": "hello"},
	})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != assistantwire.CodeBadRequest || rpcErr.Message != "health module is disabled" {
		t.Fatalf("KeepUndelivered error = %v, want bad_request health module is disabled", err)
	}
	if gotMachine != "server" || gotSession != "conv1" {
		t.Fatalf("ConversationDisabled saw %q/%q, want server/conv1", gotMachine, gotSession)
	}
}

func TestUndeliveredSettleReactionPort(t *testing.T) {
	base := platformtest.NewBase(t)
	var settled []assistantwire.ConversationSent
	component := assembly.NewUndelivered(base, base, nil, assembly.UndeliveredPorts{
		ClaimSupervisorSettleLocked: func(undelivered.KeptMessage) func(context.Context) { return func(context.Context) {} },
		ConversationAvailable:       func(context.Context, string, string) error { return nil },
		DrainQueued:                 func(string, string) {},
		MarkSupervisorSettleKept:    func(assistantwire.SessionRef, string, time.Time) {},
		MessageParams: func(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
			return p.Params, nil
		},
		ReapSupervisorSettles: func(time.Time) {},
		SettleReaction: func(_ context.Context, r assistantwire.ConversationSent) {
			settled = append(settled, r)
		},
		WithOwnerRelayLater: func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
			return func(bool) {}, nil
		},
	})
	if _, err := component.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"client_msg_id": "msg-2", "text": "hello"},
	}); err != nil {
		t.Fatalf("KeepUndelivered: %v", err)
	}
	if !component.DropWaiting(t.Context(), "conv1", "msg-2") {
		t.Fatal("DropWaiting = false, want true")
	}
	if len(settled) != 1 || settled[0] != (assistantwire.ConversationSent{
		MachineID: "server", SessionID: "conv1", ClientMsgID: "msg-2", Outcome: assistantwire.ConversationFailed,
	}) {
		t.Fatalf("SettleReaction saw %+v, want one ConversationFailed for server/conv1/msg-2", settled)
	}
}
