package undelivered

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type typedNilHost struct {
	platform.Base
	platform.Routes
}

type typedNilStore struct{ platform.Store }
type typedNilRoutes struct{ platform.Routes }
type typedNilDevices struct{ ports.Devices }
type typedNilHub struct{ ports.Hub }

type nilReturningStoreHost struct {
	*platformtest.FakeBase
}

func (nilReturningStoreHost) Store() platform.Store {
	var s *typedNilStore
	return s
}

func TestHostCollaboratorsNilAndTypedNilFailClosed(t *testing.T) {
	ctx := t.Context()

	var nilComp *Component
	zeroComp := &Component{}
	var typedHost *typedNilHost

	cases := []struct {
		name string
		comp *Component
	}{
		{"nil_component", nilComp},
		{"zero_component", zeroComp},
		{"nil_host_no_options", New(nil, nil)},
		{"typed_nil_host_no_options", New(typedHost, nil)},
		{"nil_option_and_nil_callbacks", New(typedHost, nil,
			nil,
			WithSupervisorSettle(nil, nil, nil),
			WithDelivery(nil, nil, nil),
			WithConversationHooks(nil, nil, nil),
			WithCollaborators(nil, nil, nil, nil, nil, nil),
		)},
		{"typed_nil_collaborator_getters", New(nilReturningStoreHost{FakeBase: platformtest.NewBase(t)}, nil,
			WithSupervisorSettle(func(KeptMessage) func(context.Context) { return nil }, nil, nil),
			WithDelivery(nil, nil, nil),
			WithConversationHooks(nil, nil, nil),
			WithCollaborators(
				func() ports.Devices { var d *typedNilDevices; return d },
				func() ports.Hub { var h *typedNilHub; return h },
				nil, nil, nil, nil,
			),
		)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.comp

			// Host guards fail closed and never panic.
			if got := c.hostStore(); got != nil {
				t.Fatalf("hostStore() = %#v, want nil", got)
			}
			c.hostLogf("probe %s", tc.name)
			if got := c.hostLang(ctx); got == "" {
				t.Fatal("hostLang() returned empty language")
			}
			c.hostPublish(ctx)
			if err := c.hostCall(ctx, "server", assistantwire.DeviceSessionSend, map[string]any{}, nil); c == nil || isNilValue(c.host.Host) {
				if !errors.Is(err, errHostUnavailable) {
					t.Fatalf("hostCall with nil host = %v, want errHostUnavailable", err)
				}
			}

			// Routes / RoutesOn with nil or typed-nil routes do not panic.
			c.Routes()
			var tr *typedNilRoutes
			c.RoutesOn(nil)
			c.RoutesOn(tr)

			// Collaborator getters normalize typed-nil to nil.
			if got := c.computers(); got != nil {
				t.Fatalf("computers() = %#v, want nil", got)
			}
			if got := c.hub(); got != nil {
				t.Fatalf("hub() = %#v, want nil", got)
			}

			// Fail-closed required collaborators return non-nil errors.
			if err := c.conversationAvailable(ctx, "server", "conv1"); !errors.Is(err, errConversationAvailabilityUnavailable) {
				t.Fatalf("conversationAvailable = %v, want errConversationAvailabilityUnavailable", err)
			}
			if params, err := c.messageParams(ctx, assistantwire.SendParams{}, true); params != nil || !errors.Is(err, errMessageParamsUnavailable) {
				t.Fatalf("messageParams = (%v, %v), want (nil, errMessageParamsUnavailable)", params, err)
			}
			if done, err := c.withOwnerRelayLater(ctx, "server", "conv1", "msg-1", map[string]any{}, true); done != nil || !errors.Is(err, errOwnerRelayLaterUnavailable) {
				t.Fatalf("withOwnerRelayLater = (doneNil=%v, err=%v), want (true, errOwnerRelayLaterUnavailable)", done == nil, err)
			}

			// ClaimSupervisorSettleLocked must ALWAYS return a non-nil safe no-op function.
			settle := c.claimSupervisorSettleLocked(KeptMessage{ID: "msg-1"})
			if settle == nil {
				t.Fatal("claimSupervisorSettleLocked returned nil func")
			}
			settle(ctx)

			// Optional gate / no-op collaborators.
			if c.conversationDisabled(ctx, "server", "conv1") {
				t.Fatal("conversationDisabled = true, want false when unwired")
			}
			c.drainQueued("server", "conv1")
			c.markSupervisorSettleKept(assistantwire.SessionRef{MachineID: "server", SessionID: "conv1"}, "msg-1", time.Time{})
			c.reapSupervisorSettles(time.Now())
			c.settleReaction(ctx, "server", "conv1", "msg-1", assistantwire.ConversationDelivered)

			// Public API calls remain panic-free and fail closed.
			if _, err := c.KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{
				MachineID: "server", SessionID: "conv1",
				Params: map[string]any{"client_msg_id": "msg-1", "text": "hello"},
			}); err == nil {
				t.Fatal("KeepUndelivered succeeded with unwired ConversationAvailable")
			}
			rawRefused, _ := json.Marshal(assistantwire.HeldRefused{SessionID: "conv1"})
			if err := c.KeepRefused(ctx, "server", rawRefused); err == nil {
				t.Fatal("KeepRefused succeeded with unwired ConversationAvailable")
			}
			if doubt, _, err := c.deliverKept(ctx, KeptMessage{
				ID: "msg-1", Machine: "server", Session: "conv1", Human: true,
				Params: map[string]any{"text": "hello"},
			}); doubt || err == nil {
				t.Fatalf("deliverKept = (doubt=%v, err=%v), want fail-closed error", doubt, err)
			}
			if _, err := c.keptCredentialRevoked(ctx, "cred-1"); err == nil {
				t.Fatal("keptCredentialRevoked with nil/typed-nil hub succeeded, want error")
			}
			c.CredentialRevoked(ctx, "cred-1")
			_, _ = c.Views(ctx)
			_, _, _ = c.RetainedViews(ctx, nil)
			_ = c.HasWaiting("conv1")
			_ = c.HasKept(ctx, "conv1", "msg-1")
			_ = c.KeepsBehind(ctx, assistantwire.SendParams{SessionID: "conv1", Params: map[string]any{"client_msg_id": "msg-2", "text": "hi"}})
			_, _, _ = c.RunMessageStatus(ctx, "conv1", []string{"msg-1"})
			_ = c.HasEntry(ctx, "conv1", "msg-1")
			_ = c.DropWaiting(ctx, "conv1", "msg-1")
			c.Seen(assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{SessionID: "conv1", Status: proto.StatusIdle}}})
			c.WakeForMachine(ctx, "server")
			c.WakeFor("server", "conv1")
			c.RunKeptPass(ctx, time.Now())
			_ = c.SendKeptOf(ctx, "conv1")
			_ = c.ChangeKept("conv1", "msg-1", func(*KeptMessage) {})
			_ = c.KeptCountOf("conv1")
			_ = c.DropKeptOf("conv1", "msg-1")
			c.RecordRevocationOnly("cred-2")

			lctx, cancel := context.WithCancel(ctx)
			cancel()
			c.Loop(lctx)

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/conv1/undelivered/msg-1", nil)
			if c.logicalOwnerAction(rec, req, "conv1", "msg-1", false) {
				t.Fatal("logicalOwnerAction = true, want false")
			}
			if c.heldAction(rec, req, "conv1", "msg-1", false) {
				t.Fatal("heldAction = true, want false")
			}
		})
	}
}

func TestPartialUnwiredDeliveryCollaboratorsFailClosedBeforeSend(t *testing.T) {
	ctx := t.Context()

	t.Run("missing_message_params_blocks_send", func(t *testing.T) {
		base := platformtest.NewBase(t)
		sendCalls := 0
		base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				sendCalls++
			}
			return nil, nil
		})
		c := New(base, nil,
			WithConversationHooks(func(context.Context, string, string) error { return nil }, nil, nil),
			WithDelivery(nil, func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
				return func(bool) {}, nil
			}, nil),
		)
		doubt, _, err := c.deliverKept(ctx, KeptMessage{
			ID: "m-1", Machine: "server", Session: "conv1", Human: true,
			Params: map[string]any{"text": "hi"},
		})
		if doubt || !errors.Is(err, errMessageParamsUnavailable) {
			t.Fatalf("deliverKept = (doubt=%v, err=%v), want errMessageParamsUnavailable", doubt, err)
		}
		if sendCalls != 0 {
			t.Fatalf("sendCalls = %d, want 0", sendCalls)
		}
	})

	t.Run("missing_owner_relay_later_blocks_send_and_rolls_back_reaction", func(t *testing.T) {
		base := platformtest.NewBase(t)
		sendCalls := 0
		base.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				sendCalls++
			}
			return nil, nil
		})
		var settled []assistantwire.ConversationSent
		c := New(base, nil,
			WithConversationHooks(
				func(context.Context, string, string) error { return nil },
				nil,
				func(_ context.Context, r assistantwire.ConversationSent) { settled = append(settled, r) },
			),
			WithDelivery(func(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
				return p.Params, nil
			}, nil, nil),
		)
		doubt, _, err := c.deliverKept(ctx, KeptMessage{
			ID: "m-2", Machine: "server", Session: "conv1", Human: true,
			Params: map[string]any{"text": "hi"},
		})
		if doubt || !errors.Is(err, errOwnerRelayLaterUnavailable) {
			t.Fatalf("deliverKept = (doubt=%v, err=%v), want errOwnerRelayLaterUnavailable", doubt, err)
		}
		if sendCalls != 0 {
			t.Fatalf("sendCalls = %d, want 0", sendCalls)
		}
		if len(settled) != 1 || settled[0].Outcome != assistantwire.ConversationFailed {
			t.Fatalf("settled = %+v, want one ConversationFailed", settled)
		}
	})

	t.Run("nil_later_done_func_normalized_to_safe_noop", func(t *testing.T) {
		base := platformtest.NewBase(t)
		base.HandleCalls(func(context.Context, string, string, any) (any, error) { return nil, nil })
		c := New(base, nil,
			WithConversationHooks(func(context.Context, string, string) error { return nil }, nil, nil),
			WithDelivery(
				func(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
					return p.Params, nil
				},
				func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
					return nil, nil
				},
				nil,
			),
		)
		doubt, _, err := c.deliverKept(ctx, KeptMessage{
			ID: "m-3", Machine: "server", Session: "conv1", Human: true,
			Params: map[string]any{"text": "hi"},
		})
		if doubt || err != nil {
			t.Fatalf("deliverKept = (doubt=%v, err=%v), want (false, nil)", doubt, err)
		}
	})

	t.Run("nil_claim_return_func_normalized_during_pass", func(t *testing.T) {
		base := platformtest.NewBase(t)
		base.SetHello(assistantwire.Hello{Locale: string(i18n.En)})
		base.HandleCalls(func(context.Context, string, string, any) (any, error) { return nil, nil })
		var marked []string
		var reaped, drained int
		mu := new(sync.Mutex)
		c := New(base, mu,
			WithSupervisorSettle(
				func(KeptMessage) func(context.Context) { return nil },
				func(_ assistantwire.SessionRef, mid string, _ time.Time) { marked = append(marked, mid) },
				func(time.Time) { reaped++ },
			),
			WithDelivery(
				func(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
					return p.Params, nil
				},
				func(context.Context, string, string, string, map[string]any, bool) (func(bool), error) {
					return func(bool) {}, nil
				},
				func(string, string) { drained++ },
			),
			WithConversationHooks(func(context.Context, string, string) error { return nil }, nil, nil),
		)
		if _, err := c.KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{
			MachineID: "server", SessionID: "conv1", Human: true,
			Params: map[string]any{"client_msg_id": "m-4", "text": "hello"},
		}); err != nil {
			t.Fatalf("KeepUndelivered: %v", err)
		}
		c.undeliveredPass(ctx, time.Now().Add(time.Hour))
		if len(marked) != 1 || marked[0] != "m-4" || reaped != 1 || drained != 1 {
			t.Fatalf("delegation counts marked=%v reaped=%d drained=%d, want [m-4], 1, 1", marked, reaped, drained)
		}
	})
}
