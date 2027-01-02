package integration_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

func mainEditService(t *testing.T) *assistant.Service {
	t.Helper()
	f := newSchedFakeHub().withMachine()
	f.settings = &assistant.Settings{MachineID: "server", Main: "main", MainMachineID: "server", Former: []assistant.FormerMain{{MachineID: "previous", SessionID: "former"}}}
	f.setSessions("server", proto.Session{MachineID: "server", SessionID: "main", Assistant: true})
	f.known["main"] = true
	s := newSchedService(t, f)
	attestScheduleOwner(t, s, f, "server", "main")
	f.setItems(proto.Item{ID: "u_main", Role: "user", Kind: proto.KindText, ClientMsgID: "owner-main", Text: "每天定时帮我新建或修改这个周期任务"})
	return s
}

func TestMainRoutineEditWithRecordedOwnerTurn(t *testing.T) {
	s := mainEditService(t)
	task := schedule.Task{ID: "brief", Title: "Daily", Repeat: schedule.RepeatDaily, Prompt: "Briefing", Time: "09:00", Enabled: true, CreatedBy: "assistant", OriginSessionID: "former", OriginMachineID: "previous"}
	for _, machine := range []string{"other", "previous"} {
		task.OriginMachineID = machine
		setTasks(s, task)
		_, err := s.ScheduleComponent().ToolScheduleRoutine(t.Context(), "server", "main", []byte(`{"id":"brief","time":"12:00","user_requested":true}`))
		if (err == nil) != (machine == "previous") {
			t.Fatalf("creator machine %q: %v", machine, err)
		}
	}
}

func TestMainRoutineEditLegacyHistory(t *testing.T) {
	s := mainEditService(t)
	task := schedule.Task{ID: "brief", Title: "Daily", Repeat: schedule.RepeatDaily, Prompt: "Briefing", Time: "09:00", Enabled: true, CreatedBy: "assistant"}
	sc := setTasks(s, task)
	edit := func(prompt string) error {
		_, err := s.ScheduleComponent().ToolScheduleRoutine(t.Context(), "server", "main", []byte(`{"id":"brief","prompt":"`+prompt+`","enabled":false,"user_requested":true}`))
		return err
	}
	sc.Mu.Lock()
	sc.Runs = []schedule.ScheduleRun{{RefID: "brief", OriginMachineID: "previous", OriginSessionID: "former"}}
	sc.Mu.Unlock()
	if err := edit("updated"); err != nil {
		t.Fatal(err)
	}
	sc.Mu.Lock()
	sc.Runs = append(sc.Runs, schedule.ScheduleRun{RefID: "brief", OriginMachineID: "other", OriginSessionID: "former"})
	sc.Mu.Unlock()
	if err := edit("blocked"); err == nil {
		t.Fatal("accepted conflicting run history")
	}
	sc.Mu.Lock()
	defer sc.Mu.Unlock()
	got := sc.Tasks[sc.IndexLocked("brief")]
	if got.Enabled || got.Prompt != "updated" || got.OriginMachineID != "" || got.OriginSessionID != "" || got.CreatedBy != "assistant" {
		t.Fatalf("unexpected legacy routine: %+v", got)
	}
}

func TestMainRoutineEditAfterHandover(t *testing.T) {
	s := mainEditService(t)
	tasks := schedule.TasksFrom(schedule.DefaultRoutines("en"), nil)
	tasks = append(tasks, schedule.Task{ID: "app", Title: "App", Repeat: schedule.RepeatDaily, Time: "09:00", Prompt: "original", Enabled: true},
		schedule.Task{ID: "old", Title: "Old", Repeat: schedule.RepeatDaily, Time: "09:00", Prompt: "original", Enabled: true, CreatedBy: "assistant", OriginMachineID: "previous", OriginSessionID: "former"})
	setTasks(s, tasks...)
	for _, task := range tasks {
		_, err := s.ScheduleComponent().ToolScheduleRoutine(t.Context(), "server", "main", []byte(`{"id":"`+task.ID+`","prompt":"updated","enabled":false,"user_requested":true}`))
		got, ok := taskByID(s, task.ID)
		if err != nil || !ok || got.Enabled || got.Prompt != "updated" || got.OriginMachineID != task.OriginMachineID || got.OriginSessionID != task.OriginSessionID {
			t.Fatalf("%s: %+v, %v", task.ID, got, err)
		}
	}
}

type parentSupervisor struct{ schedule.TodoBook }

func (parentSupervisor) CanSuperviseScheduledTodo(_ context.Context, machine, self, id string) bool {
	return machine == "server" && self == "main" && id == "parent"
}

func TestMainRoutineEditParentSupervisorIsNotCreator(t *testing.T) {
	s := mainEditService(t)
	schedule.WithTodoBook(parentSupervisor{})(s.ScheduleComponent())
	task := schedule.Task{ID: "app", Title: "App", Prompt: "original", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true}
	task.TodoID = "parent"
	setTasks(s, task)
	_, err := s.ScheduleComponent().ToolScheduleRoutine(t.Context(), "server", "main", []byte(`{"id":"app","title":"Renamed","user_requested":true}`))
	got, ok := taskByID(s, task.ID)
	if !ok || got.Title != task.Title || got.TodoID != task.TodoID || err == nil || !strings.Contains(err.Error(), "only the creating conversation") {
		t.Fatalf("parent supervision substituted for routine origin: %v", err)
	}
}
