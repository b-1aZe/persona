package schedule

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func TestMissedRunsTimeAndAppendOrder(t *testing.T) {
	since := time.Date(2026, 11, 8, 18, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		runs []ScheduleRun
		want int
	}{
		{"normal expiry", []ScheduleRun{{At: since, Status: RunSkipped, Ended: true}}, 0},
		{"failed final run", []ScheduleRun{{At: since, Status: RunFailed, Ended: true}}, 1},
		{"unexpected skip", []ScheduleRun{{At: since, Status: RunSkipped}}, 1},
		{"at boundary", []ScheduleRun{{At: since, Status: RunFailed}}, 1},
		{"before boundary", []ScheduleRun{{At: since.Add(-time.Second), Status: RunFailed}}, 0},
		{"equal time later success", []ScheduleRun{{At: since, Status: RunFailed}, {At: since, Status: RunOK}}, 0},
		{"equal time earlier success", []ScheduleRun{{At: since, Status: RunOK}, {At: since, Status: RunFailed}}, 1},
		{"later start appended first", []ScheduleRun{{At: since.Add(time.Minute), Status: RunOK}, {At: since, Status: RunFailed}}, 0},
		{"earlier start appended last", []ScheduleRun{{At: since.Add(time.Minute), Status: RunFailed}, {At: since, Status: RunOK}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sc := &Schedule{Runs: tc.runs}
			sc.Mu.Lock()
			defer sc.Mu.Unlock()
			if got := sc.MissedRuns(since); len(got) != tc.want {
				t.Fatalf("missedRuns = %v, want %d", got, tc.want)
			}
		})
	}
}

func TestMissedRunsRecoveryBoundaries(t *testing.T) {
	since := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	failure := ScheduleRun{ID: "failed", RefID: "job", At: since.Add(time.Hour), Status: RunFailed}
	for _, tc := range []struct {
		name  string
		later ScheduleRun
		want  int
	}{
		{"expiry does not recover a failure", ScheduleRun{At: failure.At.Add(time.Minute), Status: RunSkipped, Ended: true}, 1},
		{"confirmed automatic success", ScheduleRun{At: failure.At.Add(time.Minute), Status: RunOK, Phase: assistantwire.ScheduleSucceeded}, 0},
		{"confirmed manual success also recovers the history", ScheduleRun{At: failure.At.Add(time.Minute), Status: RunOK, Phase: assistantwire.ScheduleSucceeded, Manual: true}, 0},
		{"unconfirmed success does not recover", ScheduleRun{At: failure.At.Add(time.Minute), Status: RunOK, Phase: assistantwire.ScheduleUnconfirmed}, 1},
		{"later manual failure is a separate miss", ScheduleRun{At: failure.At.Add(time.Minute), Status: RunFailed, Manual: true}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.later.RefID = failure.RefID
			runs := []ScheduleRun{failure, tc.later}
			if got := missedRuns(runs, since, nil); len(got) != tc.want {
				t.Fatalf("missedRuns = %+v, want %d rows", got, tc.want)
			}
		})
	}
}

func TestMissedRunsRapid(t *testing.T) {
	since := time.Unix(100, 0).UTC()
	hidden := map[string]struct{}{"module": {}}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 24).Draw(rt, "length")
		runs := make([]ScheduleRun, n)
		order := make([]int, n)
		for i := range runs {
			order[i] = i
			// Keep unsuppressed attempts common while allowing every combination.
			flags := rapid.IntRange(0, 15).Draw(rt, "flags")
			if rapid.Bool().Draw(rt, "plain") {
				flags = 0
			}
			runs[i] = ScheduleRun{
				ID:     strconv.Itoa(i),
				RefID:  rapid.SampledFrom([]string{"job", "other", "module"}).Draw(rt, "task"),
				At:     since.Add(time.Duration(rapid.IntRange(-1, 2).Draw(rt, "offset"))),
				Status: rapid.SampledFrom([]string{RunFailed, RunSkipped, RunOK}).Draw(rt, "status"),
				Ended:  rapid.Bool().Draw(rt, "ended"),
				Phase: rapid.SampledFrom([]assistantwire.ScheduleRunPhase{"", assistantwire.ScheduleSucceeded,
					assistantwire.ScheduleFailed, assistantwire.ScheduleSkipped, assistantwire.ScheduleAccepted,
					assistantwire.ScheduleRunning, assistantwire.ScheduleUnconfirmed}).Draw(rt, "phase"),
				Manual: flags&1 != 0, ConditionSkipped: flags&2 != 0,
				OwnerSkipped: flags&4 != 0, BackoffSkipped: flags&8 != 0,
			}
		}

		// Replay in time order, breaking ties by append order. A confirmed
		// success clears only its own task's outstanding misses.
		slices.SortStableFunc(order, func(i, j int) int { return runs[i].At.Compare(runs[j].At) })
		pending := make(map[string][]int)
		for _, i := range order {
			r := runs[i]
			if r.At.Before(since) || r.RefID == "module" || r.Phase.Unresolved() {
				continue
			}
			switch r.Status {
			case RunOK:
				delete(pending, r.RefID)
			case RunFailed, RunSkipped:
				if r.Status == RunSkipped && r.Ended {
					continue
				}
				if !r.Manual && !r.ConditionSkipped && !r.OwnerSkipped && !r.BackoffSkipped {
					pending[r.RefID] = append(pending[r.RefID], i)
				}
			}
		}
		var want []int
		for _, ids := range pending {
			want = append(want, ids...)
		}
		slices.Sort(want)
		got := missedRuns(runs, since, hidden)
		if len(got) != len(want) {
			rt.Fatalf("got %d misses, want indices %v", len(got), want)
		}
		for i, index := range want {
			if got[i].ID != runs[index].ID {
				rt.Fatalf("miss %d: got ID %q, want index %d", i, got[i].ID, index)
			}
		}
	})
}

func TestNeverRunCalendarEvaluatesOccurrenceAfterArming(t *testing.T) {
	now := time.Date(2030, 1, 3, 12, 0, 0, 0, time.UTC)
	armed := time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_first", Title: "First weekly review", Repeat: RepeatDaily, Time: "09:00",
		Enabled: true, ArmedAt: armed}
	checks := catchUpPlannerChecks(false)
	sc := &Schedule{Tasks: []Task{task}}
	batch := sc.planDue(now, time.UTC, checks)
	if len(batch.due) != 0 || len(batch.skipped) != 1 {
		t.Fatalf("due=%d skipped=%d, want one recorded missed first occurrence", len(batch.due), len(batch.skipped))
	}
	wantDue := time.Date(2030, 1, 3, 9, 0, 0, 0, time.UTC)
	if got := batch.skipped[0]; got.Status != RunSkipped || !got.Due.Equal(wantDue) {
		t.Fatalf("skipped=%+v, want due %s", got, wantDue)
	}
}

func TestNeverRunCalendarStillDispatchesWithinGrace(t *testing.T) {
	now := time.Date(2030, 1, 3, 9, 10, 0, 0, time.UTC)
	armed := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)
	task := Task{ID: "routine_first", Title: "First daily review", Repeat: RepeatDaily, Time: "09:00",
		Enabled: true, ArmedAt: armed}
	checks := catchUpPlannerChecks(false)
	sc := &Schedule{Tasks: []Task{task}}
	batch := sc.planDue(now, time.UTC, checks)
	if len(batch.due) != 1 || len(batch.skipped) != 0 {
		t.Fatalf("due=%d skipped=%d, want the first occurrence to run", len(batch.due), len(batch.skipped))
	}
}

func TestNeverRunWeeklyAfterLongArmingClampsToLookback(t *testing.T) {
	armed := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC) // more than 36h before either probe
	for _, tc := range []struct {
		name      string
		now       time.Time
		wantDue   int
		wantSkip  int
		wantDueAt time.Time
	}{
		{"late but inside grace", time.Date(2030, 1, 7, 9, 10, 0, 0, time.UTC), 1, 0, time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)},
		{"outside grace records skip", time.Date(2030, 1, 7, 12, 0, 0, 0, time.UTC), 0, 1, time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := Task{ID: "routine_weekly_first", Title: "First weekly review", Repeat: RepeatCron,
				Cron: "0 9 * * 1", Enabled: true, ArmedAt: armed}
			checks := catchUpPlannerChecks(false)
			sc := &Schedule{Tasks: []Task{task}}
			batch := sc.planDue(tc.now, time.UTC, checks)
			if len(batch.due) != tc.wantDue || len(batch.skipped) != tc.wantSkip {
				t.Fatalf("due=%d skipped=%d, want due=%d skipped=%d", len(batch.due), len(batch.skipped), tc.wantDue, tc.wantSkip)
			}
			if tc.wantSkip == 1 && !batch.skipped[0].Due.Equal(tc.wantDueAt) {
				t.Fatalf("skip due=%s, want %s", batch.skipped[0].Due, tc.wantDueAt)
			}
		})
	}
}

func TestNeverRunRecentlyArmedWithinGrace(t *testing.T) {
	due := time.Date(2030, 1, 3, 9, 0, 0, 0, time.UTC)
	for _, task := range []Task{
		{Repeat: RepeatDaily, Time: "09:00"},
		{Repeat: RepeatCron, Cron: "0 * * * *"},
	} {
		task.ID, task.Enabled, task.ArmedAt = "first", true, due.Add(-25*time.Hour)
		sc := Schedule{Tasks: []Task{task}}
		batch := sc.planDue(due.Add(10*time.Minute), time.UTC, catchUpPlannerChecks(false))
		if len(batch.skipped) != 0 || len(batch.due) != 1 || !batch.due[0].due.Equal(due) {
			t.Fatalf("%s: expected only the latest occurrence at %s, got %+v", task.Repeat, due, batch)
		}
	}
}

func TestNeverRunLegacyWithoutArmedAtKeepsTwoMinuteWindow(t *testing.T) {
	due := time.Date(2030, 1, 3, 9, 0, 0, 0, time.UTC)
	task := Task{ID: "legacy", Repeat: RepeatDaily, Time: "09:00", Enabled: true, CreatedAt: due.Add(-time.Hour)}
	sc := Schedule{Tasks: []Task{task}}
	for _, delay := range []time.Duration{time.Minute, 2 * time.Minute, 10 * time.Minute} {
		batch := sc.planDue(due.Add(delay), time.UTC, catchUpPlannerChecks(false))
		if len(batch.skipped) != 0 || (len(batch.due) == 1) != (delay < 2*time.Minute) || batch.changed != (delay < 2*time.Minute) {
			t.Fatalf("unexpected dispatch at %s after the legacy occurrence: %+v", delay, batch)
		}
	}
}
