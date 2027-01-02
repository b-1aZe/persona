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
