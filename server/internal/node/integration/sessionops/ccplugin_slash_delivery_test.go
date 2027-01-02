package sessionops_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
)

const slashMultiAsk = `{"questions":[` +
	`{"header":"Source","multiSelect":false,"options":[{"description":"The app's own setting","label":"App"},{"description":"The account's","label":"Account"}],"question":"Which setting wins?"},` +
	`{"header":"Folding","multiSelect":false,"options":[{"description":"One line","label":"Fold"},{"description":"All of it","label":"Expand"}],"question":"How are long rows shown?"},` +
	`{"header":"Badges","multiSelect":true,"options":[{"label":"Unread"},{"label":"Mentions"},{"label":"Drafts"}],"question":"Which counts show?"},` +
	`{"header":"Alerts","multiSelect":false,"options":[{"label":"Always"},{"label":"Never"}],"question":"Alert on a mention?"}]}`

type slashPlugin struct {
	client  *http.Client
	session string
	path    string
	mode    string
	done    chan struct{}
	errs    chan error

	mu  sync.Mutex
	got []map[string]any
}

func startSlashPlugin(t *testing.T, n *testNode, path, mode string, caps []string) *slashPlugin {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(filepath.Dir(n.socket), "hook.sock"))
	}}}
	p := &slashPlugin{client: client, session: outsideID, path: path, mode: mode, done: make(chan struct{}), errs: make(chan error, 4)}
	poll := map[string]any{
		"session_id":     outsideID,
		"plugin_version": "0.2.0",
		"engine_version": "2.1.308",
		"capabilities":   caps,
		"wait_ms":        1,
	}
	ctx, cancel := context.WithTimeout(n.ctx, patience)
	defer cancel()
	var initial struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := ownerPluginPost(ctx, client, "poll", poll, &initial); err != nil {
		t.Fatalf("register slash plugin: %v", err)
	}
	workerCtx, workerCancel := context.WithCancel(n.ctx)
	go p.poll(workerCtx, poll)
	t.Cleanup(func() {
		workerCancel()
		client.Transport.(*http.Transport).CloseIdleConnections()
		select {
		case <-p.done:
		case <-time.After(patience):
			t.Error("slash plugin did not stop")
		}
	})
	return p
}

func (p *slashPlugin) poll(ctx context.Context, poll map[string]any) {
	defer close(p.done)
	poll["wait_ms"] = 1000
	for ctx.Err() == nil {
		var answer struct {
			Messages []map[string]any `json:"messages"`
		}
		if err := ownerPluginPost(ctx, p.client, "poll", poll, &answer); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				return
			}
			p.errs <- err
			return
		}
		for _, m := range answer.Messages {
			if err := p.take(ctx, m); err != nil {
				p.errs <- err
				return
			}
		}
	}
}

func (p *slashPlugin) take(ctx context.Context, m map[string]any) error {
	p.mu.Lock()
	p.got = append(p.got, m)
	mode := p.mode
	p.mu.Unlock()
	text, _ := m["text"].(string)
	switch mode {
	case "submit":
		line := map[string]any{
			"type":         "user",
			"uuid":         "u-slash-" + strconv.FormatInt(time.Now().UnixNano(), 10),
			"sessionId":    p.session,
			"timestamp":    time.Now().UTC().Format(time.RFC3339Nano),
			"message":      map[string]any{"role": "user", "content": text},
			"origin":       map[string]any{"kind": "plugin", "name": "persona", "asUser": true},
			"promptSource": "system",
		}
		if err := appendOwnerTranscript(p.path, line); err != nil {
			return err
		}
		return ownerPluginPost(ctx, p.client, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": true}, nil)
	case "queue":
		line := map[string]any{
			"type":      "queue-operation",
			"operation": "enqueue",
			"sessionId": p.session,
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"content":   text,
		}
		if err := appendOwnerTranscript(p.path, line); err != nil {
			return err
		}
		return ownerPluginPost(ctx, p.client, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": true}, nil)
	case "refuse":
		return ownerPluginPost(ctx, p.client, "ack", map[string]any{"session_id": p.session, "id": m["id"], "submitted": false, "reason": "late"}, nil)
	}
	return nil
}

func (p *slashPlugin) messages() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]map[string]any(nil), p.got...)
}

func writeOutsideSlashClaude(t *testing.T, home string, in *claudeInbox, entrypoint, status string) {
	t.Helper()
	pid := os.Getpid()
	file := map[string]any{
		"pid":                 pid,
		"sessionId":           outsideID,
		"cwd":                 home,
		"kind":                "interactive",
		"entrypoint":          entrypoint,
		"status":              status,
		"version":             "2.1.308",
		"messagingSocketPath": in.path,
		"peerProtocol":        1,
		"peerFeatures":        []string{"notify_idle", "artifact_yield"},
	}
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := map[string]any{
		strconv.Itoa(pid) + ".json": file,
		peer.KeyName(pid, in.path):  map[string]any{"peerToken": "0123456789abcdef0123456789abcdef", "procStartFt": "1", "pidDomain": "test:host"},
	}
	for name, content := range files {
		b, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSendOutsideSlashCommands(t *testing.T) {
	for _, entrypoint := range []string{"cli", "claude-desktop"} {
		for _, tc := range []struct {
			name, text, mode, status        string
			owner, busyInput, ask, accepted bool
			pluginGets                      int
		}{
			{name: "compact", text: "/compact", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "clear", text: "/clear", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "model arguments", text: "/model sonnet", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "effort arguments", text: "/effort high", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "compact arguments", text: " /compact focus on tests", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "custom skill", text: "/plugin:review tests", mode: "submit", owner: true, accepted: true, pluginGets: 1},
			{name: "busy plugin", text: "/compact", mode: "queue", status: "busy", owner: true, busyInput: true, accepted: true, pluginGets: 1},
			{name: "pending question", text: "/compact", mode: "queue", status: "waiting", owner: true, busyInput: true, ask: true, accepted: true, pluginGets: 1},
			{name: "exit", text: "/exit", mode: "submit", owner: true},
			{name: "interactive", text: "/permissions", mode: "submit", owner: true},
			{name: "malformed skill", text: "/skill.name", mode: "submit", owner: true},
			{name: "no plugin", text: "/model sonnet", owner: true},
			{name: "plugin refused", text: "/compact", mode: "refuse", owner: true, pluginGets: 1},
			{name: "outdated busy plugin", text: "/compact", mode: "submit", status: "busy", owner: true},
			{name: "not owner", text: "/compact", mode: "submit"},
		} {
			t.Run(entrypoint+"/"+tc.name, func(t *testing.T) {
				n := startNode(t, nil)
				home := filepath.Dir(n.codexHome)
				inbox := listenClaudeInbox(t, home)
				if tc.ask {
					var input map[string]any
					if err := json.Unmarshal([]byte(slashMultiAsk), &input); err != nil {
						t.Fatal(err)
					}
					inbox.write(t, map[string]any{
						"type":      "assistant",
						"uuid":      "a-toolu_slash",
						"timestamp": "2026-11-04T09:00:09Z",
						"sessionId": outsideID,
						"message": map[string]any{
							"role": "assistant",
							"content": []map[string]any{{
								"type":  "tool_use",
								"id":    "toolu_slash",
								"name":  "AskUserQuestion",
								"input": input,
							}},
						},
					})
				}
				status := tc.status
				if status == "" {
					status = "idle"
				}
				writeOutsideSlashClaude(t, home, inbox, entrypoint, status)
				n.configure()

				var plugin *slashPlugin
				if tc.mode != "" {
					var caps []string
					if tc.busyInput {
						caps = []string{"busy_input"}
					}
					plugin = startSlashPlugin(t, n, inbox.transcript, tc.mode, caps)
				}

				params := message("m-slash-" + entrypoint + "-" + tc.name)
				params["text"] = tc.text
				if tc.owner {
					params["owner_input"] = true
				}
				got := n.ask(send, outsideID, params)
				if tc.accepted {
					if got.code != "" || got.result == "" {
						t.Fatalf("send: %+v, want accepted", got)
					}
					var body map[string]any
					if err := json.Unmarshal([]byte(got.result), &body); err != nil {
						t.Fatalf("decode send result %q: %v", got.result, err)
					}
					if body["delivered_as"] != peer.DeliveredUserInput {
						t.Errorf("delivery = %v, want %s", body, peer.DeliveredUserInput)
					}
				} else if got.code != peer.CodeCommand {
					t.Fatalf("send: %+v, want refusal code %s", got, peer.CodeCommand)
				}
				if plugin != nil {
					msgs := plugin.messages()
					if len(msgs) != tc.pluginGets || (len(msgs) > 0 && msgs[0]["text"] != tc.text) {
						t.Errorf("plugin messages = %v, want %d with original text", msgs, tc.pluginGets)
					}
					select {
					case err := <-plugin.errs:
						t.Fatalf("slash plugin: %v", err)
					default:
					}
				}
				if len(inbox.messages()) != 0 {
					t.Errorf("command reached inbox: %v", inbox.messages())
				}
			})
		}
	}
}
