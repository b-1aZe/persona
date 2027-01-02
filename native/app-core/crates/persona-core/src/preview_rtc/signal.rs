//! Parse all recognized fields before deciding a signal kind. Unknown additive
//! fields are not part of the binding or the request sent to an older peer.

use super::{Degradation, MAX_MESSAGE, printable};
use crate::projection_input::{Record, nullable, optional_word, record};
use serde::Deserialize;

#[derive(Default, Deserialize)]
#[serde(default)]
struct Candidate {
    #[serde(deserialize_with = "nullable")]
    candidate: String,
    #[serde(deserialize_with = "nullable")]
    sdp_mid: String,
    sdp_mline_index: Option<u16>,
    #[serde(deserialize_with = "nullable")]
    username_fragment: String,
}

impl Candidate {
    fn validate(&self) -> Result<(), String> {
        if self.candidate.trim().is_empty() {
            return Err("candidate requires a candidate string".into());
        }
        if self.candidate.len() > 2048 {
            return Err("candidate is too large".into());
        }
        if !printable(&self.candidate) || !printable(&self.sdp_mid) || !printable(&self.username_fragment) {
            return Err("candidate contains a control character".into());
        }
        if self.sdp_mid.len() > 64 || self.username_fragment.len() > 256 {
            return Err("candidate attributes are too large".into());
        }
        if self.sdp_mline_index.is_some_and(|index| index > 255) {
            return Err("candidate sdp_mline_index is out of range".into());
        }
        Ok(())
    }
}

#[derive(Deserialize)]
struct Fallback {
    #[serde(default, deserialize_with = "nullable")]
    reason: String,
    #[serde(default, deserialize_with = "nullable")]
    detail: String,
}

#[derive(Default, Deserialize)]
struct SessionBinding(String);
#[derive(Default, Deserialize)]
struct TabBinding(String);

fn binding(field: &str, value: &str) -> Result<(), String> {
    if value.is_empty() {
        return Err(format!("{field} is required"));
    }
    if value.len() > 128 {
        return Err(format!("{field} is too long"));
    }
    if !value.bytes().all(|c| c.is_ascii_alphanumeric() || b"-_.:".contains(&c)) {
        return Err(format!("{field} contains an invalid character"));
    }
    Ok(())
}

#[derive(Default, Deserialize)]
#[serde(default)]
struct Signal {
    #[serde(deserialize_with = "nullable")]
    version: i64,
    #[serde(deserialize_with = "nullable")]
    session: SessionBinding,
    #[serde(deserialize_with = "nullable")]
    tab: TabBinding,
    #[serde(deserialize_with = "nullable")]
    epoch: u64,
    #[serde(deserialize_with = "nullable")]
    generation: u64,
    #[serde(deserialize_with = "optional_word")]
    kind: Option<Kind>,
    #[serde(deserialize_with = "nullable")]
    sdp: String,
    candidate: Option<Record<Candidate>>,
    degrade: Option<Record<Fallback>>,
}

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Kind {
    Offer,
    Answer,
    Candidate,
    Degrade,
    #[serde(untagged)]
    Unknown(String),
}

pub(super) fn validate(raw: &str) -> Result<(), String> {
    if raw.len() > MAX_MESSAGE {
        return Err(format!("request body is larger than {MAX_MESSAGE} bytes"));
    }
    let sig: Signal = record(raw).ok_or("invalid signaling JSON")?;
    if sig.version != 1 {
        return Err(format!("unsupported signaling version {}", sig.version));
    }
    binding("session", &sig.session.0)?;
    binding("tab", &sig.tab.0)?;
    if sig.epoch == 0 || sig.generation == 0 {
        return Err("epoch and generation must be positive".into());
    }
    match sig.kind.unwrap_or_else(|| Kind::Unknown(String::new())) {
        kind @ (Kind::Offer | Kind::Answer) => {
            let name = if matches!(kind, Kind::Offer) { "offer" } else { "answer" };
            if sig.candidate.is_some() || sig.degrade.is_some() {
                return Err(format!("{name} must not carry candidate or degrade"));
            }
            if sig.sdp.trim().is_empty() {
                return Err(format!("{name} requires sdp"));
            }
            if sig.sdp.len() > 32 * 1024 {
                return Err("sdp is too large".into());
            }
        }
        Kind::Candidate => {
            if !sig.sdp.is_empty() || sig.degrade.is_some() {
                return Err("candidate must not carry sdp or degrade".into());
            }
            sig.candidate.ok_or("candidate requires candidate")?.validate()?;
        }
        Kind::Degrade => {
            let Some(fallback) = sig.degrade.filter(|_| sig.sdp.is_empty() && sig.candidate.is_none()) else {
                return Err("degrade requires degrade and no sdp or candidate".into());
            };
            Degradation::parse(&fallback.reason)?;
            if fallback.detail.len() > 512 {
                return Err("degrade detail is too large".into());
            }
        }
        Kind::Unknown(kind) => return Err(format!("unknown signaling kind {}", super::quoted(&kind))),
    }
    Ok(())
}
