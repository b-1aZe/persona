// Test overlay for the actual manager adapter and the merged sidecar catalog.
package assistant

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settingsmeta"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type nativeFacts struct {
	Machine     string `json:"machine_status"`
	State       string `json:"session_state"`
	Status      string `json:"session_status"`
	Background  bool   `json:"background_waiting"`
	Awaits      bool   `json:"awaits_reply"`
	Planned     bool   `json:"planned"`
	Owner       bool   `json:"owner_decision"`
	Supervisor  bool   `json:"supervisor_wait"`
	Loaded      bool   `json:"accept_loaded"`
	StartFailed bool   `json:"start_failed"`
	TurnError   string `json:"turn_error"`
	Pending     int    `json:"pending_interactions"`
	Subagent    *bool  `json:"subagent_running"`
	NoSession   bool   `json:"no_session"`
}

func (r nativeFacts) project() any {
	session := &proto.Session{State: r.State, Status: r.Status, BackgroundWaiting: r.Background, AwaitsReply: r.Awaits, TurnError: r.TurnError, PendingInteractions: r.Pending}
	var task *listedTodo
	if r.Planned || r.Owner || r.Supervisor || r.StartFailed {
		task = &listedTodo{Todo: todobook.Todo{ID: "todo_state"}}
		if !r.Planned {
			task.Agents = []todobook.TodoAgent{{MachineID: "machine", SessionID: "session"}}
		}
		if r.StartFailed {
			task.StartError = "failed"
		}
		if r.Owner {
			task.Ask = &todoAsk{TodoDecisionAsk: assistantwire.TodoDecisionAsk{Outcome: "decide", AskedAt: time.Unix(100, 0)}}
		}
		if r.Supervisor {
			task.Supervision = &todobook.Supervision{Waits: &todobook.OwnerWait{}}
		}
	}
	var sub *proto.Subagent
	if r.NoSession {
		session = nil
	}
	if r.Subagent != nil {
		sub = &proto.Subagent{Running: *r.Subagent}
	}
	fresh := orgObserved(r.Machine, "", "test", nil)
	state, activity, availability := orgRuntimeState(session, sub, task, [2]string{"machine", "session"}, fresh, r.Loaded)
	return map[string]any{"state": state, "activity": activity, "availability": availability.Status}
}

func TestNativeManagerReference(t *testing.T) {
	dir := os.Getenv("PERSONA_NATIVE_REPLAY_DIR")
	var in struct {
		States  []nativeFacts
		Changes []struct {
			Reverse  bool
			Drop     []assistantwire.SettingKey
			Report   []assistantwire.SettingsKeyDefault
			Legacy   bool
			Disabled bool
		}
		Legacy assistantwire.Setting
	}
	data, err := os.ReadFile(filepath.Join(dir, "manager-in.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &in); err != nil {
		t.Fatal(err)
	}
	var states, comparisons []any
	for _, facts := range in.States {
		states = append(states, facts.project())
	}
	version := assistantwire.SettingsMetadataSchemaVersion
	client := func(keys []assistantwire.SettingsKeyDefault) *assistantwire.SettingsClientSchema {
		return &assistantwire.SettingsClientSchema{Schema: version, Keys: keys}
	}
	random := rand.New(rand.NewPCG(38, 1))
	var catalogs []any
	for _, extra := range [][]assistantwire.SettingMetadata{nil, {{Key: "fixture.extra", Default: "bool:true"}, {Key: "fixture.é", Default: "choice:🌿"}}} {
		sidecar := settingsmeta.NewWithRegistered(true, extra)
		view, ok := sidecar.View()
		if !ok || len(view.Entries) < 2 {
			t.Fatal("missing real catalog")
		}
		var entries []assistantwire.SettingsKeyDefault
		for _, e := range view.Entries {
			entries = append(entries, assistantwire.SettingsKeyDefault{Key: e.Key, Default: e.Default})
		}
		catalogs = append(catalogs, map[string]any{"schema": version, "entries": entries, "catalog_hash": view.CatalogHash})
		compare := func(enabled bool, schema *assistantwire.SettingsClientSchema) {
			drift, err := settingsmeta.NewWithRegistered(enabled, extra).Compare(schema)
			row := map[string]any{"catalog": len(catalogs) - 1, "enabled": enabled, "client": schema, "expected": drift}
			if err != nil {
				row["error"] = err.Error()
			}
			comparisons = append(comparisons, row)
		}
		for _, c := range in.Changes {
			var keys []assistantwire.SettingsKeyDefault
			for _, k := range entries {
				if !slices.Contains(c.Drop, k.Key) && !slices.ContainsFunc(c.Report, func(x assistantwire.SettingsKeyDefault) bool { return x.Key == k.Key }) {
					keys = append(keys, k)
				}
			}
			keys = append(keys, c.Report...)
			if c.Reverse {
				slices.Reverse(keys)
			}
			schema := client(keys)
			if c.Legacy {
				schema = nil
			}
			compare(!c.Disabled, schema)
		}
		compare(true, client(nil))
		compare(true, client([]assistantwire.SettingsKeyDefault{}))
		for _, bad := range []*assistantwire.SettingsClientSchema{{Schema: version + 1, Keys: entries}, client([]assistantwire.SettingsKeyDefault{{}}), client(append(slices.Clone(entries), entries[0]))} {
			compare(true, bad)
			compare(false, bad)
		}
		for i := 0; i < 512; i++ {
			keys := make([]assistantwire.SettingsKeyDefault, 0, len(entries))
			for _, entry := range entries {
				switch random.IntN(6) {
				case 0:
					continue
				case 1:
					entry.Default = ""
				case 2:
					entry.Default = "different"
				}
				keys = append(keys, entry)
			}
			for j := 0; j < i%7; j++ {
				keys = append(keys, assistantwire.SettingsKeyDefault{Key: assistantwire.SettingKey(fmt.Sprintf("extra.%d.%d", i, j))})
			}
			random.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
			compare(true, client(keys))
		}
	}
	data, err = json.Marshal(map[string]any{"states": states, "comparisons": comparisons, "catalogs": catalogs, "legacy": in.Legacy})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "manager-out.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}
