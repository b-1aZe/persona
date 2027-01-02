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
	legacy := app
	legacy.CreatedBy = "assistant"
	former := app
	former.CreatedBy, former.OriginMachineID, former.OriginSessionID = "assistant", "old-box", "former"
	for _, tc := range []struct {
		name  string
		task  Task
		allow bool
	}{
		{"morning", defaults[0], true}, {"evening", defaults[1], true}, {"app", app, true}, {"former", former, true},
		{"side", legacy, false}, {"direction", app, false}, {"wrong machine", app, false}, {"unknown space", app, false}, {"other space", app, false},
		{"visitor", app, false}, {"not owner", app, false}, {"outward", app, false}, {"visitor task", app, false}, {"autonomous", legacy, false}, {"no request", legacy, false},
		{"foreign origin", former, false}, {"partial", former, false}, {"legacy source", app, false}, {"unattributed assistant", legacy, true},
		{"legacy former", legacy, true}, {"legacy conflict", legacy, false}, {"legacy partial", legacy, false}, {"legacy foreign", legacy, false},
		{"device", former, false}, {"internal", former, false}, {"machine only", legacy, false},
		{"creator changed", legacy, false}, {"source changed", legacy, false}, {"run changed", legacy, false}, {"mixed runs", legacy, false}, {"main runs", legacy, true}, {"partial run", legacy, false},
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
			case "legacy former", "legacy conflict":
				task.MachineID, task.SessionID = "old-box", "former"
			case "legacy partial":
				task.SessionID = "former"
			case "legacy foreign":
				task.MachineID, task.SessionID = "other", "former"
			case "device":
				task.CreatedBy = "device"
			case "internal":
				task.Internal = true
			case "machine only":
				task.OriginMachineID = "old-box"
			}
			sc := setTasks(c, task)
			foreign := ScheduleRun{RefID: task.ID, OriginMachineID: "server", OriginSessionID: "side"}
			switch tc.name {
			case "main runs", "mixed runs", "run changed", "partial run", "legacy conflict":
				sc.Mu.Lock()
				sc.Runs = []ScheduleRun{{RefID: "other", OriginMachineID: "server", OriginSessionID: "side"}, {RefID: task.ID, OriginMachineID: "server", OriginSessionID: "main"}, {RefID: task.ID, OriginMachineID: "old-box", OriginSessionID: "former"}}
				if tc.name == "mixed runs" || tc.name == "legacy conflict" {
					sc.Runs = append(sc.Runs, foreign)
				}
				if tc.name == "partial run" {
					sc.Runs[1].OriginSessionID = ""
				}
				sc.Mu.Unlock()
			}
			calls := 0
			h.clean = func(context.Context, string, string) bool {
				calls++
				if calls == 2 {
					switch tc.name {
					case "creator changed", "source changed", "run changed":
						sc.Mu.Lock()
						switch tc.name {
						case "creator changed":
							sc.Tasks[0].CreatedBy = ""
						case "source changed":
							sc.Tasks[0].MachineID, sc.Tasks[0].SessionID = "old-box", "former"
						case "run changed":
							sc.Runs = append(sc.Runs, foreign)
						}
						sc.Mu.Unlock()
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

func TestMainRoutineEditPage(t *testing.T) {
	c := newTestServiceSK(t, newFakeHubST().withMachine())
	c.host = &mainEditHost{&toolTrustHost{hostST: c.host.(*hostST)}, true}
	task := Task{ID: "rt", Repeat: RepeatDaily, PageID: "page", OriginMachineID: "old-box", OriginSessionID: "former"}
	sc := setTasks(c, task)
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	if c.mainRoutineEdit(t.Context(), "server", "main", task) {
		t.Fatal("allowed page-bound routine")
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
		task.CreatedBy = rapid.SampledFrom([]string{"", "assistant", "device"}).Draw(r, "creator")
		source := rapid.SampledFrom([]string{"none", "origin", "legacy", "run"}).Draw(r, "source")
		m := rapid.SampledFrom([]string{"", "old-box", "server"}).Draw(r, "machine")
		id := rapid.SampledFrom([]string{"", "former", "main", "side"}).Draw(r, "session")
		valid := m == "old-box" && id == "former"
		var runs []ScheduleRun
		switch source {
		case "none":
			valid = true
		case "origin":
			task.OriginMachineID, task.OriginSessionID = m, id
		case "legacy":
			task.MachineID, task.SessionID = m, id
			valid = valid || id == ""
		case "run":
			runs = []ScheduleRun{{RefID: task.ID, OriginMachineID: m, OriginSessionID: id}}
			valid = valid || m == "server" && id == "main"
		}
		sc := setTasks(c, task)
		sc.Mu.Lock()
		sc.Runs = runs
		sc.Mu.Unlock()
		_, err := c.ToolScheduleRoutine(context.Background(), "server", self, []byte(fmt.Sprintf(`{"id":"rt","prompt":"new","user_requested":%t}`, requested)))
		creator := (source == "origin" || source == "legacy") && m == "server" && id == self
		want := creator || clean && requested && self == "main" && task.CreatedBy != "device" && (valid || m == "" && id == "")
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
