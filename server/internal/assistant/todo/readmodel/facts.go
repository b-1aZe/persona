package readmodel

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/freshness"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Agents are a to-do's runs as the projection reads them.
func Agents(agents []todobook.TodoAgent) []projection.Agent {
	return projection.MapAgents(agents, func(a todobook.TodoAgent) projection.Agent {
		return projection.Agent{MachineID: a.MachineID, SessionID: a.SessionID, LinkedAt: &a.LinkedAt, ReleasedAt: a.ReleasedAt, Title: a.Title, StartError: a.StartError, DismissedAt: a.DismissedAt}
	})
}

// Facts is row t as the projection reads it: the fields a decoder of the row's JSON would fill (the test
// TestFactsMatchTheList holds the two together), the sessions of its active runs, and the owner's zone.
func Facts(t ListedTodo, sessions map[[2]string]proto.Session, loc *time.Location) projection.Facts {
	linked := todobook.HasParkInteractionLink(t.Supervision)
	f := projection.Facts{ID: t.ID, Title: t.Title, DoneAt: t.DoneAt, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		Origin: t.Origin, DirectionID: t.DirectionID, EffectiveDirectionID: t.EffectiveDirectionID, EffectiveDirectionName: t.EffectiveDirectionName, PlanID: t.PlanID, StartError: t.StartError, DoneBy: t.DoneBy, ReopenedAt: t.ReopenedAt,
		CancelledAt: t.CancelledAt, CancelledReason: t.CancelledReason, DirectCancel: t.DirectCancel, HasDismissedAgents: t.HasDismissedAgents, Quiet: t.Quiet, PRURL: t.PRURL, WaitingKind: t.WaitingKind,
		Phase: t.Phase, WaitState: t.WaitState, RuntimeAt: t.RuntimeAt, ObservedDeploymentWait: t.ObservedDeploymentWait(),
		DueAt: t.DueAt, DueDate: t.DueDate, Priority: t.Priority, OwnerRequested: t.OwnerRequested, OwnerPriorityOverride: t.OwnerPriorityOverride, Project: t.Project, Kind: t.Kind, SeenAt: t.SeenAt,
		PartOf: t.PartOf, After: slices.Clone(t.After), InboxItem: t.InboxItem, SplitFrom: t.SplitFrom, MergedInto: t.MergedInto, ExternalRun: freshness.CloneExternalRun(t.ExternalRun), StateRevision: t.StateRevision, Loc: loc, WaitingOn: t.WaitingOn, LifecycleState: t.LifecycleState, Freshness: t.Freshness, ExpiresAt: t.ExpiresAt, AskTodo: askround.IsAskTodo(t.ID)}
	f.RepoGate = gates.RepoGateWait(t.RepoGate)
	if o := t.Orphaned; o != nil {
		f.OrphanReason, f.OrphanSince = o.Reason(), o.Since()
	}
	if t.StartWaiting {
		f.StartWait = t.StartWait
	} else if t.StartWait != nil {
		f.StartQueuedAt = t.StartWait.Since
	}
	f.ActiveBlockers = t.ActiveBlockers
	f.BlockerWaits = t.ReadinessWaits
	f.BlockerReadFailed = t.BlockerReadFailed
	if f.BlockerWaits == nil {
		for _, b := range t.ActiveBlockers {
			f.BlockerWaits = append(f.BlockerWaits, projection.BlockerWait(b))
		}
	}
	f.RestoredAt, f.SomedayUntil = t.RestoredAt, t.SomedayUntil // the owner's marks on the hub (todo_marks.go)
	f.Agents = Agents(t.Agents)
	f.WithSessions(linked, func(m, id string) (proto.Session, bool) { c, ok := sessions[[2]string{m, id}]; return c, ok })
	if v := t.Supervision; v != nil {
		f.Supervision = &projection.Supervision{State: v.State, Supervisor: v.Supervisor, PendingSince: v.PendingSince,
			FollowedUpAt: v.FollowedUpAt, UpdatedAt: v.UpdatedAt}
		if p := v.Parked; p != nil {
			parked := &projection.Parked{WatchStopped: p.WatchStopped, Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn}
			if receipt := v.Parking(); receipt != nil && receipt.Handoff == nil && !receipt.DueAt.IsZero() && receipt.DueResends >= parkwatch.MaxDueResends {
				parked.FollowUpAt = parkwatch.LaterTime(receipt.DueAt, receipt.Until).Add(parkwatch.DueResendAfter)
			}

			if p.Evidence != nil {
				ev := &projection.ParkEvidence{Kind: p.Evidence.Kind, Target: p.Evidence.Target, URL: p.Evidence.URL, Wake: p.Evidence.Wake, InteractionID: p.Evidence.InteractionID}
				if watch := p.Evidence.Watch; watch != nil {
					projected := &assistantwire.TodoWaitWatch{Machine: watch.Machine, Command: watch.Command, IntervalS: watch.Interval, TimeoutS: watch.Timeout, Trigger: assistantwire.TodoWaitWatchTrigger(watch.Trigger), ExitCode: watch.ExitCode, Match: watch.Match, Risk: assistantwire.TodoWaitWatchRisk(watch.Risk), MaxWaitS: watch.MaxWaitS, StallAfterS: watch.StallAfterS}
					if o := p.WatchObservation; o != nil {
						parked.WatchObservation = &assistantwire.TodoWaitWatchObservation{CheckedAt: o.CheckedAt.UTC(),
							Failure: o.Failure, Failures: o.Failures, Hit: o.Hit,
							Result: &assistantwire.TodoWaitWatchResult{ExitCode: o.Result.ExitCode,
								OutputHash: o.Result.OutputHash, Summary: o.Result.Summary, Matched: o.Result.Matched}}
					}
					ev.Watch = projected
				}
				if c := p.Evidence.Contact; c != nil {
					ev.Contact = &assistantwire.TodoWaitContact{Channel: c.Channel, URL: c.URL, Sender: c.Sender, SentAt: c.SentAt, Request: c.Request}
				}
				parked.Evidence = ev
			}
			if h := p.Handoff; h != nil {
				parked.Handoff = &assistantwire.TodoHandoffRef{TodoID: wireids.TodoID(h.TodoID), Title: h.Title, Check: h.Check}
			}
			f.Supervision.Parked = parked
		}
		if v.Reviews != nil {
			f.Supervision.Reviews = make([]projection.Review, len(v.Reviews))
		}
		for i, r := range v.Reviews {
			f.Supervision.Reviews[i] = projection.Review{At: r.At, Verdict: r.Verdict, By: r.By, Note: r.Note, Reason: r.Reason,
				Recommend: r.Recommend}
		}
		if v.Progress != nil {
			f.Supervision.Progress = &projection.Progress{Kind: v.Progress.Kind, At: v.Progress.At}
		}
	}
	f.Check = t.Check
	if p := t.PRStatus; p != nil {
		f.PRStatus = &projection.PRStatus{URL: p.URL, Title: p.Title, State: p.State, Draft: p.Draft,
			Review: p.Review, Checks: p.Checks, Conflicts: p.Conflicts, CheckedAt: p.CheckedAt}
	}
	for _, p := range t.OtherPRs {
		f.OtherPRs = append(f.OtherPRs, projection.PRStatus{URL: p.URL, Title: p.Title, State: p.State, Draft: p.Draft,
			Review: p.Review, Checks: p.Checks, Conflicts: p.Conflicts, CheckedAt: p.CheckedAt})
	}
	if d := t.Delivery; d != nil {
		f.Delivery = &projection.Delivery{State: d.State, At: d.At, Owner: d.WaitsForOwner(), Gate: d.Gate}
	}
	if a := t.Ask; a != nil {
		f.Ask = &projection.Ask{SourceCheck: a.SourceCheck, Outcome: a.Outcome, Verdict: a.Verdict, Recommend: a.Recommend, AskedAt: a.AskedAt,
			Risk: a.Risk, Question: a.Question, Link: a.Link, Links: slices.Clone(a.Links), Default: a.Default, ForBriefing: a.ForBriefing, Delivery: a.Delivery, Chosen: a.Chosen}
		if !a.Deadline.IsZero() {
			d := a.Deadline
			f.Ask.Deadline = &d
		}
		for _, o := range a.Options {
			f.Ask.Options = append(f.Ask.Options, assistantwire.OwnerAskOption{Label: o.Label, LeadsTo: o.LeadsTo, ExecutionPermission: o.ExecutionPermission})
		}
	}
	f.DecisionReview = t.DecisionReview
	if later := t.DecisionLater; later != nil {
		f.DecisionLaterUntil = later.LaterUntil
	}
	return f
}
