//! Offline replay of a session's supplied runtime facts, not a client-side freshness test.

use crate::projection_input::{replay_record, word};
use serde::{Deserialize, Serialize};

#[derive(Clone, Copy, Deserialize, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Availability {
    Available,
    Offline,
    Stale,
    NotApplicable,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Default, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum Unified {
    #[default]
    #[serde(skip)]
    Missing,
    #[serde(rename = "")]
    Empty,
    Working,
    NeedsYou,
    Unread,
    Idle,
    Offline,
    #[serde(other)]
    Unknown,
}

#[derive(Clone, Copy, Default, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum HostStatus {
    #[default]
    #[serde(skip)]
    Missing,
    #[serde(rename = "")]
    Empty,
    Working,
    Blocked,
    Interrupted,
    Offline,
    Idle,
    Done,
    Unknown,
    #[serde(other)]
    Future,
}

#[derive(Deserialize)]
struct Facts {
    #[serde(deserialize_with = "word")]
    machine_status: Availability,
    #[serde(default, deserialize_with = "word")]
    session_state: Unified,
    #[serde(default, deserialize_with = "word")]
    session_status: HostStatus,
    #[serde(default)]
    background_waiting: bool,
    #[serde(default)]
    awaits_reply: bool,
    #[serde(default)]
    owner_decision: bool,
    #[serde(default)]
    planned: bool,
    #[serde(default)]
    start_failed: bool,
    #[serde(default)]
    turn_error: String,
    #[serde(default)]
    pending_interactions: i64,
    subagent_running: Option<bool>,
    // These affect diagnostics, never the three projected fields. A supervisor wait
    // by itself does not ask the owner to do anything.
    #[serde(default, rename = "accept_loaded")]
    _accept_loaded: bool,
    #[serde(default, rename = "supervisor_wait")]
    _supervisor_wait: bool,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Runtime {
    Working,
    NeedsYou,
    Stopped,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Activity {
    #[serde(rename = "")]
    None,
    OwnerDecision,
    StartFailed,
    Planned,
    Interrupted,
    AwaitsReply,
    OpenInteraction,
    WaitingBackground,
    Working,
    Offline,
    Unread,
    Idle,
}

#[derive(Serialize)]
struct Mapping {
    state: Option<Runtime>,
    activity: Activity,
    availability: Availability,
}

impl Facts {
    // ShownState falls back to older host status only when the unified state is absent.
    fn shown(&self) -> Unified {
        if !matches!(self.session_state, Unified::Missing | Unified::Empty) {
            return self.session_state;
        }
        match self.session_status {
            HostStatus::Offline => Unified::Offline,
            HostStatus::Working => Unified::Working,
            HostStatus::Blocked => Unified::NeedsYou,
            _ if self.pending_interactions > 0 => Unified::NeedsYou,
            // ShownState's legacy fallback applies even to an unrecognized raw
            // status. It must never override a non-empty, unknown unified state.
            HostStatus::Idle
            | HostStatus::Done
            | HostStatus::Unknown
            | HostStatus::Empty
            | HostStatus::Missing
            | HostStatus::Future => Unified::Idle,
            HostStatus::Interrupted => Unified::Unknown,
        }
    }

    fn project(self) -> Mapping {
        let available = |state, activity| Mapping {
            state: Some(state),
            activity,
            availability: Availability::Available,
        };
        let unknown = |availability| Mapping {
            state: None,
            activity: Activity::None,
            availability,
        };
        if self.owner_decision {
            return Mapping {
                state: Some(Runtime::NeedsYou),
                activity: Activity::OwnerDecision,
                availability: self.machine_status,
            };
        }
        if self.start_failed {
            return available(Runtime::Stopped, Activity::StartFailed);
        }
        if self.planned {
            return available(Runtime::Stopped, Activity::Planned);
        }
        if self.machine_status != Availability::Available {
            return unknown(self.machine_status);
        }
        if self.session_status == HostStatus::Missing
            && self.session_state == Unified::Missing
            && !self.awaits_reply
            && !self.background_waiting
            && self.turn_error.is_empty()
            && self.pending_interactions == 0
        {
            return match self.subagent_running {
                Some(true) => available(Runtime::Working, Activity::Working),
                Some(false) => available(Runtime::Stopped, Activity::Idle),
                None => unknown(Availability::Unknown),
            };
        }
        if self.session_status == HostStatus::Interrupted
            || (!self.turn_error.is_empty() && !matches!(self.session_state, Unified::Working | Unified::NeedsYou))
        {
            return available(Runtime::Stopped, Activity::Interrupted);
        }
        if self.awaits_reply {
            return available(Runtime::NeedsYou, Activity::AwaitsReply);
        }
        match self.shown() {
            Unified::NeedsYou => available(Runtime::NeedsYou, Activity::OpenInteraction),
            Unified::Working if self.background_waiting => available(Runtime::Working, Activity::WaitingBackground),
            Unified::Working => available(Runtime::Working, Activity::Working),
            Unified::Offline => available(Runtime::Stopped, Activity::Offline),
            Unified::Unread => available(Runtime::Stopped, Activity::Unread),
            Unified::Idle => available(Runtime::Stopped, Activity::Idle),
            Unified::Unknown | Unified::Missing | Unified::Empty => unknown(Availability::Unknown),
        }
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    const INVALID: &str = "organization_state: invalid input";
    let facts: Facts = replay_record(json).ok_or(INVALID)?;
    serde_json::to_string(&facts.project()).map_err(|_| INVALID)
}
