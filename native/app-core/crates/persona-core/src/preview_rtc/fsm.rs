//! Time advances before freshness is checked. A stale candidate can still
//! observe the timeout, but cannot advance the high-water mark.

use super::{Degradation, INVALID};
use crate::projection_input::{Record, record, word};
use serde::{Deserialize, Serialize};

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Operation {
    Offer,
    Answer,
    Candidate,
    Connected,
    Degrade,
    Tick,
    Close,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Event {
    #[serde(deserialize_with = "word")]
    op: Operation,
    at_ms: i64,
    #[serde(default)]
    epoch: u64,
    #[serde(default)]
    generation: u64,
    #[serde(default)]
    degrade_reason: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Timeline {
    capable: bool,
    #[serde(default)]
    timeout_ms: i64,
    steps: Vec<Record<Event>>,
}

#[derive(Clone, Copy, PartialEq, Serialize)]
#[serde(rename_all = "snake_case")]
enum Phase {
    Idle,
    Connecting,
    Webrtc,
    DegradedCdp,
    Closed,
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "lowercase")]
enum Reason {
    #[serde(rename = "")]
    None,
    Closed,
    #[serde(untagged)]
    Fallback(Degradation),
}

#[derive(Clone, Copy, Serialize)]
struct Status {
    state: Phase,
    reason: Reason,
}

#[derive(Serialize)]
struct Step {
    from: Phase,
    #[serde(flatten)]
    status: Status,
    accepted: bool,
    changed: bool,
    epoch: u64,
    generation: u64,
}

#[derive(Serialize)]
struct Trace {
    initial: Status,
    steps: Vec<Step>,
}

struct Machine {
    status: Status,
    pair: (u64, u64),
    now: i64,
    timeout: i64,
    deadline: Option<i128>,
}

impl Machine {
    fn degrade(&mut self, reason: Degradation) {
        self.status = Status {
            state: Phase::DegradedCdp,
            reason: Reason::Fallback(reason),
        };
        self.deadline = None;
    }

    fn advance(&mut self, input: &Event) -> bool {
        if matches!(input.op, Operation::Close) {
            self.status = Status {
                state: Phase::Closed,
                reason: Reason::Closed,
            };
            self.deadline = None;
            return true;
        }
        self.now = self.now.max(input.at_ms);
        if self.deadline.is_some_and(|end| i128::from(self.now) >= end) {
            self.degrade(Degradation::IceTimeout);
        }
        if matches!(input.op, Operation::Tick) {
            return true;
        }
        let pair = (input.epoch, input.generation);
        if self.status.state == Phase::Closed || pair.0 == 0 || pair.1 == 0 || pair <= self.pair {
            return false;
        }
        self.pair = pair;
        match (&input.op, self.status.state) {
            (Operation::Offer | Operation::Answer, Phase::Idle) => {
                self.status.state = Phase::Connecting;
                self.deadline = Some(i128::from(self.now) + i128::from(self.timeout));
            }
            (Operation::Connected, Phase::Idle | Phase::Connecting) => {
                self.status.state = Phase::Webrtc;
                self.deadline = None;
            }
            (Operation::Degrade, Phase::Idle | Phase::Connecting | Phase::Webrtc) => {
                self.degrade(Degradation::parse(&input.degrade_reason).unwrap_or(Degradation::Error));
            }
            // Trickle candidates never start or extend the connection window.
            _ => {}
        }
        true
    }

    fn step(&mut self, input: &Event) -> Step {
        let from = self.status.state;
        let accepted = self.advance(input);
        Step {
            from,
            status: self.status,
            accepted,
            changed: from != self.status.state,
            epoch: self.pair.0,
            generation: self.pair.1,
        }
    }
}

pub(super) fn replay(input: &str) -> Result<String, &'static str> {
    let timeline: Timeline = record(input).ok_or(INVALID)?;
    let mut machine = Machine {
        status: Status {
            state: Phase::Idle,
            reason: Reason::None,
        },
        pair: (0, 0),
        now: i64::MIN,
        timeout: if timeline.timeout_ms > 0 {
            timeline.timeout_ms
        } else {
            4000
        },
        deadline: None,
    };
    if !timeline.capable {
        machine.degrade(Degradation::CapabilityAbsent);
    }
    let trace = Trace {
        initial: machine.status,
        steps: timeline.steps.iter().map(|event| machine.step(event)).collect(),
    };
    serde_json::to_string(&trace).map_err(|_| INVALID)
}
