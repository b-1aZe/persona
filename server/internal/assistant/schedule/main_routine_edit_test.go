package schedule

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"pgregory.net/rapid"
)

type mainEditHost struct {
	*toolTrustHost
	current bool
}

func (h *mainEditHost) MainRoutineEditor(machine, self, originMachine, originSession string) bool {
	return h.current && machine == "server" && self == "main" && ((originMachine == "" && originSession == "") || (originMachine == "old-box" && originSession == "former"))
}

func TestMainRoutineEdit(t *testing.T) {
	defaults := TasksFrom(DefaultRoutines("en"), nil)
	app := Task{ID: "app", Title: "App", Repeat: RepeatDaily, Time: "09:00", Prompt: "original", Enabled: true}
	former := app
	former.CreatedBy, former.OriginMachineID, former.OriginSessionID = "assistant", "old-box", "former"
	for _, tc := range []struct {
		name  string
		task  Task
		allow bool
	}{
		{"morning", defaults[0], true}, {"evening", defaults[1], true}, {"app", app, true}, {"former", former, true},
		{"side", app, false}, {"direction", app, false}, {"wrong machine", app, false}, {"unknown space", app, false}, {"other space", app, false},
		{"visitor", app, false}, {"not owner", app, false}, {"outward", app, false}, {"visitor task", app, false}, {"autonomous", app, false}, {"no request", app, false},
		{"foreign origin", former, false}, {"partial", former, false}, {"legacy source", app, false}, {"unattributed assistant", app, false},
		{"linked parent", former, false}, {"switch", former, false}, {"origin changed", former, false}, {"turn changed", app, false}, {"round started", app, false}, {"watch started", app, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			c := newTestServiceSK(t, newFakeHubST().withMachine())
			h := &mainEditHost{&toolTrustHost{hostST: c.host.(*hostST)}, true}
			c.host = h
			turn := newOwnerTurnHost()
			c.activeExternalWatchWakeFn = turn.ActiveExternalWatchWake
			c.selfSpaceFn = func(context.Context, string) (string, bool) {
				if tc.name == "other space" {
					return "health", true
				}
				return "", tc.name != "unknown space"
			}
			machine, self := "server", "main"
			task := tc.task
			switch tc.name {
			case "side", "direction":
				self = tc.name
			case "wrong machine":
				machine = "other"
			case "visitor":
				ctx = requestrole.WithVisitor(ctx, "guest")
			case "not owner":
				ctx = requestrole.WithNotOwner(ctx, true)
			case "outward":
				ctx = requestrole.WithOutward(ctx)
			case "visitor task":
				task.Visitor = true
			case "foreign origin":
				task.OriginSessionID = "side"
			case "linked parent":
				task.TodoID = "parent"
			case "partial":
				task.OriginMachineID = ""
			case "legacy source":
				task.MachineID, task.SessionID = "server", "side"
			case "unattributed assistant":
				task.CreatedBy = "assistant"
			}
			sc := setTasks(c, task)
			calls := 0
			h.clean = func(context.Context, string, string) bool {
				calls++
				if calls == 2 {
					switch tc.name {
					case "switch":
						h.current = false
					case "origin changed":
						sc.Mu.Lock()
						sc.Tasks[0].OriginSessionID = "side"
						sc.Mu.Unlock()
					case "round started":
						c.NoteRound(machine, self, "another", "", time.Now())
					case "watch started":
						turn.watchWake = true
					case "turn changed":
						return false
					}
				}
				return tc.name != "autonomous"
			}
			args := fmt.Sprintf(`{"id":%q,"prompt":"changed","enabled":false,"user_requested":%t}`, task.ID, tc.name != "no request")
			_, err := c.ToolScheduleRoutine(ctx, machine, self, []byte(args))
			got, ok := taskByID(c, task.ID)
			if !ok || (err == nil) != tc.allow {
				t.Fatalf("allow=%v, found=%v, err=%v", tc.allow, ok, err)
			}
			if tc.allow {
				if got.Prompt != "changed" || got.Enabled || got.OriginMachineID != task.OriginMachineID || got.OriginSessionID != task.OriginSessionID {
					t.Fatal("edit lost or creator changed")
				}
			} else if got.Prompt != task.Prompt || got.Enabled != task.Enabled {
				t.Fatal("denied edit mutated routine")
			}
		})
	}
}

func TestMainRoutineEditProperty(t *testing.T) {
	c := newTestServiceSK(t, newFakeHubST().withMachine())
	h := &mainEditHost{&toolTrustHost{hostST: c.host.(*hostST)}, true}
	c.host = h
	turn := newOwnerTurnHost()
	c.activeExternalWatchWakeFn = turn.ActiveExternalWatchWake
	c.selfSpaceFn = h.SelfSpace
	rapid.Check(t, func(r *rapid.T) {
		clean := rapid.Bool().Draw(r, "clean")
		h.clean = func(context.Context, string, string) bool { return clean }
		requested := rapid.Bool().Draw(r, "requested")
		self := rapid.SampledFrom([]string{"main", "other"}).Draw(r, "caller")
		task := Task{ID: "rt", Title: "Daily", Repeat: RepeatDaily, Time: "09:00", Prompt: "old", Enabled: true}
		task.OriginMachineID = rapid.SampledFrom([]string{"", "old-box", "other"}).Draw(r, "machine")
		task.OriginSessionID = rapid.SampledFrom([]string{"", "former", "foreign"}).Draw(r, "session")
		setTasks(c, task)
		_, err := c.ToolScheduleRoutine(context.Background(), "server", self, []byte(fmt.Sprintf(`{"id":"rt","prompt":"new","user_requested":%t}`, requested)))
		want := clean && requested && self == "main" && ((task.OriginMachineID == "" && task.OriginSessionID == "") || (task.OriginMachineID == "old-box" && task.OriginSessionID == "former"))
		if (err == nil) != want {
			r.Fatalf("want allowed=%v, err=%v", want, err)
		}
	})
}

func TestMainRoutineEditExecutionRechecksAfterRelock(t *testing.T) {
	c := newTestServiceSK(t, newFakeHubST().withMachine())
	task := Task{ID: "rt", Title: "Daily", Repeat: RepeatDaily, Time: "09:00", Prompt: "old", Enabled: true}
	setTasks(c, task)
	edited := task
	edited.Prompt = "changed"
	edit := taskExecutionEdit{mainEdit: func(Task) bool { return false }}
	if err := c.commitTaskExecutionEdit(t.Context(), &task, edited, edit); err != errRoutineEditor {
		t.Fatalf("lost main authority: %v", err)
	}
	if got, _ := taskByID(c, task.ID); got.Prompt != task.Prompt {
		t.Fatal("stale execution edit saved")
	}
}

func TestMainRoutineEditModelRequiresLiveTurn(t *testing.T) {
	for _, field := range []string{`"model":""`, `"execution_machine_id":""`} {
		c := newTestServiceSK(t, newFakeHubST().withMachine())
		h := &mainEditHost{&toolTrustHost{hostST: c.host.(*hostST)}, true}
		c.host = h
		turn := newOwnerTurnHost()
		c.activeExternalWatchWakeFn = turn.ActiveExternalWatchWake
		c.selfSpaceFn = h.SelfSpace
		calls := 0
		h.clean = func(context.Context, string, string) bool { calls++; return calls < 2 }
		task := Task{ID: "rt", Title: "Daily", Repeat: RepeatDaily, Time: "09:00", Prompt: "old", Enabled: true}
		setTasks(c, task)
		_, err := c.ToolScheduleRoutine(t.Context(), "server", "main", []byte(`{"id":"rt","prompt":"changed","user_requested":true,`+field+"}"))
		if err != errRoutineEditor || calls != 2 {
			t.Fatalf("%s: expected rejection before execution save, calls=%d err=%v", field, calls, err)
		}
		if got, _ := taskByID(c, task.ID); got.Prompt != task.Prompt {
			t.Fatal("partial edit saved")
		}
	}
}
