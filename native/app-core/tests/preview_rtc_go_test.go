// Loaded by go test -overlay only, so the comparison can call the node's actual
// private codecs and peer transitions without a new production test seam.
package nodescreen

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type nativeTimeline struct {
	Capable bool `json:"capable"`
	Timeout int  `json:"timeout_ms"`
	Steps   []struct {
		Op         string `json:"op"`
		At         int64  `json:"at_ms"`
		Epoch      uint64 `json:"epoch"`
		Generation uint64 `json:"generation"`
		Reason     string `json:"degrade_reason"`
	} `json:"steps"`
}

func nativeTrace(t *testing.T, input nativeTimeline) any {
	t.Helper()
	timeout := time.Duration(input.Timeout) * time.Millisecond
	peer := newRTCFSM(input.Capable, timeout)
	hub := previeworigin.NewRTCMachine(previeworigin.RTCOptions{Capable: input.Capable, Timeout: timeout})
	initial := hub.Snapshot()
	if initial != (previeworigin.RTCSnapshot)(peer.snapshot()) {
		t.Fatal("peer and hub initial states differ")
	}
	steps := make([]any, 0, len(input.Steps))
	for _, s := range input.Steps {
		at, e, g := time.UnixMilli(s.At), s.Epoch, s.Generation
		var h previeworigin.RTCStep
		var n rtcFSMStep
		switch s.Op {
		case "offer":
			h, n = hub.Offer(at, e, g), peer.offer(at, e, g)
		case "answer":
			h, n = hub.Answer(at, e, g), peer.answer(at, e, g)
		case "candidate":
			h, n = hub.Candidate(at, e, g), peer.candidate(at, e, g)
		case "connected":
			h, n = hub.Connected(at, e, g), peer.connected(at, e, g)
		case "degrade":
			h, n = hub.Degrade(at, e, g, s.Reason), peer.degrade(at, e, g, s.Reason)
		case "tick":
			h, n = hub.Tick(at), peer.tick(at)
		case "close":
			h, n = hub.Close(), peer.close()
		default:
			t.Fatalf("unexpected operation %q", s.Op)
		}
		if h != (previeworigin.RTCStep)(n) {
			t.Fatalf("hub: %+v peer: %+v", h, n)
		}
		steps = append(steps, map[string]any{"from": h.From, "state": h.To, "accepted": h.Accepted, "changed": h.Changed, "reason": h.Reason, "epoch": h.Epoch, "generation": h.Generation})
	}
	return map[string]any{"initial": map[string]any{"state": initial.State, "reason": initial.Reason}, "steps": steps}
}

func nativeVerdict(err error) map[string]any {
	if err != nil {
		return map[string]any{"valid": false, "error": err.Error()}
	}
	return map[string]any{"valid": true}
}

func TestNativePreviewReference(t *testing.T) {
	dir := os.Getenv("PERSONA_NATIVE_REPLAY_DIR")
	var in struct {
		Signals   []json.RawMessage
		Timelines []nativeTimeline
		Events    []struct {
			Channel string
			Payload json.RawMessage
		}
		Frames []struct {
			Channel string
			Hex     string `json:"frame_hex"`
		}
		Routes []struct {
			Hub  bool     `json:"hub_supports_rtc"`
			Caps []string `json:"node_capabilities"`
		}
		Machines []struct {
			Protocol int      `json:"node_protocol"`
			Caps     []string `json:"node_capabilities"`
			Features []string `json:"module_features"`
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "rtc-in.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &in); err != nil {
		t.Fatal(err)
	}
	out := map[string][]any{}
	for _, raw := range in.Signals {
		_, hubErr := previeworigin.ParseRTCSignal(raw)
		var sig nodeproto.PreviewRTCSignal
		nodeErr := json.Unmarshal(raw, &sig)
		if nodeErr != nil {
			nodeErr = errors.New("invalid signaling JSON")
		} else {
			nodeErr = validateRTCSignal(sig)
		}
		if (hubErr == nil) != (nodeErr == nil) || hubErr != nil && hubErr.Error() != nodeErr.Error() {
			t.Fatalf("signal: hub %v, node %v", hubErr, nodeErr)
		}
		out["signals"] = append(out["signals"], nativeVerdict(hubErr))
	}
	for _, trace := range in.Timelines {
		out["timelines"] = append(out["timelines"], nativeTrace(t, trace))
	}
	for _, row := range in.Events {
		ev, err := decodeRTCDataChannelMessage(row.Channel, true, row.Payload)
		result := nativeVerdict(err)
		if err == nil {
			frame, err := encodeRTCDataChannelBinary(ev)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeRTCDataChannelMessage(row.Channel, false, frame)
			if err != nil || !sameRTCInputEvent(decoded, ev) {
				t.Fatal("node frame round trip failed")
			}
			result["frame_hex"] = hex.EncodeToString(frame)
			result["event"] = decoded
		}
		out["events"] = append(out["events"], result)
	}
	for _, row := range in.Frames {
		frame, err := hex.DecodeString(row.Hex)
		if err != nil {
			t.Fatal(err)
		}
		_, err = decodeRTCDataChannelMessage(row.Channel, false, frame)
		out["frames"] = append(out["frames"], nativeVerdict(err))
	}
	for _, row := range in.Routes {
		d := previeworigin.NegotiateRTCTransport(row.Hub, row.Caps)
		out["routes"] = append(out["routes"], map[string]any{"negotiated_transport": d.Transport, "fallback": d.Fallback, "routed": d.Routed})
	}
	// Match the registration the hub composition root makes, not a switch inferred from fixture labels.
	previeworigin.RegisterCapabilityModule("screen-share", nodeproto.PreviewWebRTCV1)
	for _, row := range in.Machines {
		info := previeworigin.NodeInfo{Protocol: row.Protocol, Capabilities: row.Caps}
		state := taskcaps.NewModuleState(true, nil, row.Features, taskcaps.ModulesAnnounced(row.Features))
		flag := previeworigin.LivePreviewWebRTC(info, state)
		wire, err := json.Marshal(proto.Machine{PreviewWebRTC: flag})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(wire, &fields); err != nil {
			t.Fatal(err)
		}
		selected := map[string]json.RawMessage{}
		if field, ok := fields["preview_webrtc"]; ok {
			selected["preview_webrtc"] = field
		}
		out["machines"] = append(out["machines"], map[string]any{"preview_webrtc": flag, "wire": selected})
	}
	data, err = json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rtc-out.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
