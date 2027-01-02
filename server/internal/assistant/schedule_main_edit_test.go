//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMainRoutineEditWithRecordedOwnerTurn(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main", Assistant: true}}
	s := newTestService(t, f)
	seedVerifiedOwnerTurn(t, s, f, "server", "main", "Move the briefing to noon")
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID = "main", "server"
		v.Former = []FormerMain{{MachineID: "previous", SessionID: "former"}}
	})
	task := schedule.Task{ID: "brief", Title: "Daily", Repeat: schedule.RepeatDaily, Prompt: "Briefing", Time: "09:00", Enabled: true, CreatedBy: "assistant", OriginSessionID: "former", OriginMachineID: "previous"}
	for _, machine := range []string{"other", "previous"} {
		task.OriginMachineID = machine
		setTasks(s, task)
		_, err := s.schedule().ToolScheduleRoutine(context.Background(), "server", "main", []byte(`{"id":"brief","time":"12:00","user_requested":true}`))
		if (err == nil) != (machine == "previous") {
			t.Fatalf("creator machine %q: %v", machine, err)
		}
	}
}

func TestMainRoutineEditLegacyHistory(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main", Assistant: true}}
	s := newTestService(t, f)
	seedVerifiedOwnerTurn(t, s, f, "server", "main", "Pause the briefing and change its prompt")
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID = "main", "server"
		v.Former = []FormerMain{{MachineID: "previous", SessionID: "former"}}
	})
	task := schedule.Task{ID: "brief", Title: "Daily", Repeat: schedule.RepeatDaily, Prompt: "Briefing", Time: "09:00", Enabled: true, CreatedBy: "assistant"}
	sc := setTasks(s, task)
	edit := func(prompt string) error {
		_, err := s.schedule().ToolScheduleRoutine(t.Context(), "server", "main", []byte(`{"id":"brief","prompt":"`+prompt+`","enabled":false,"user_requested":true}`))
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
