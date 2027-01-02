//! Stateless preview protocol replay. The host supplies the feature binding, live
//! capabilities and event times. This never opens a peer, dispatches input or authorizes a route.

mod datachannel;
mod fsm;
mod signal;

use crate::projection_input::{record, replay_request, word};
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

pub use datachannel::{decode_binary, decode_text, encode};

const INVALID: &str = "preview_rtc: invalid input";
const CAPABILITY: &str = "preview_webrtc_v1";
const MAX_MESSAGE: usize = 65536;

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Signaling,
    Fsm,
    Datachannel,
    Encode,
    Decode,
    RollingUpgrade,
    MachineProjection,
}

#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "snake_case")]
enum Degradation {
    CapabilityAbsent,
    IceTimeout,
    Error,
    Unsupported,
}

impl Degradation {
    fn parse(value: &str) -> Result<Self, String> {
        match value {
            "capability_absent" => Ok(Self::CapabilityAbsent),
            "ice_timeout" => Ok(Self::IceTimeout),
            "error" => Ok(Self::Error),
            "unsupported" => Ok(Self::Unsupported),
            _ => Err(format!("unknown fallback reason {}", quoted(value))),
        }
    }
}

// Protocol diagnostics use the hub's quoted token, never Rust debug escapes or
// a literal control character from the browser's interpolated error message.
fn quoted(token: &str) -> String {
    use std::fmt::Write;
    use unicode_general_category::get_general_category;
    let mut out = String::with_capacity(token.len() + 2);
    out.push('"');
    for c in token.chars() {
        match c {
            '"' | '\\' => {
                out.push('\\');
                out.push(c);
            }
            '\x07' => out.push_str("\\a"),
            '\x08' => out.push_str("\\b"),
            '\x0c' => out.push_str("\\f"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\x0b' => out.push_str("\\v"),
            c if c.is_ascii_control() => write!(out, "\\x{:02x}", c as u32).unwrap(),
            c if c.is_ascii()
                || !get_general_category(c).abbreviation().starts_with(['C', 'Z'])
                || crate::go_unicode::letter(c)
                || crate::go_unicode::digit(c) =>
            {
                out.push(c)
            }
            c if c <= '\u{ffff}' => write!(out, "\\u{:04x}", c as u32).unwrap(),
            c => write!(out, "\\U{:08x}", c as u32).unwrap(),
        }
    }
    out.push('"');
    out
}

fn printable(value: &str) -> bool {
    !value.bytes().any(|b| b.is_ascii_control())
}

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Route {
    Present,
    Absent,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Handshake<'a> {
    hub_supports_rtc: bool,
    node_capabilities: Vec<String>,
    #[serde(deserialize_with = "word")]
    signal_route: Route,
    #[serde(borrow)]
    signal: &'a RawValue,
}

#[derive(Serialize)]
#[serde(rename_all = "snake_case")]
enum Fallback {
    HubLegacy,
    CapabilityAbsent,
    #[serde(rename = "")]
    None,
}

#[derive(Serialize)]
#[serde(rename_all = "lowercase")]
enum Transport {
    Webrtc,
    Cdp,
}

#[derive(Serialize)]
struct Negotiation {
    negotiated_transport: Transport,
    fallback: Fallback,
    routed: bool,
    legacy_preview_route: bool,
    http_status: u16,
    node_calls: u8,
}

fn negotiate(env: Handshake<'_>) -> Negotiation {
    let present = matches!(env.signal_route, Route::Present);
    let fallback = if !present || !env.hub_supports_rtc {
        Fallback::HubLegacy
    } else if !env.node_capabilities.iter().any(|c| c == CAPABILITY) {
        Fallback::CapabilityAbsent
    } else {
        Fallback::None
    };
    let routed = matches!(fallback, Fallback::None);
    Negotiation {
        negotiated_transport: if routed { Transport::Webrtc } else { Transport::Cdp },
        fallback,
        routed,
        legacy_preview_route: env.node_capabilities.iter().any(|c| c == "preview"),
        http_status: if present { 200 } else { 404 },
        node_calls: u8::from(routed),
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct MachineInput {
    node_protocol: i64,
    node_capabilities: Vec<String>,
    module_features: Vec<String>,
    required_feature: String,
}

#[derive(Serialize)]
struct WireFlag {
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    preview_webrtc: bool,
}

#[derive(Serialize)]
struct Projection {
    preview_webrtc: bool,
    wire: WireFlag,
}

fn project_machine(input: MachineInput) -> Result<Projection, &'static str> {
    // The composition root, not the shared library, knows the capability's owner.
    if !input
        .required_feature
        .strip_prefix("module.")
        .is_some_and(|id| !id.is_empty())
    {
        return Err(INVALID);
    }
    let allowed = !input.module_features.iter().any(|f| f == "modules")
        || input.module_features.contains(&input.required_feature);
    let preview_webrtc = allowed && input.node_protocol > 0 && input.node_capabilities.iter().any(|c| c == CAPABILITY);
    Ok(Projection {
        preview_webrtc,
        wire: WireFlag { preview_webrtc },
    })
}

// A protocol refusal is a successful projection. Malformed host envelopes instead
// fail the binding, so an invalid peer message never asks the host to retry it.
fn validation(result: Result<(), String>) -> String {
    match result {
        Ok(()) => r#"{"valid":true}"#.into(),
        Err(error) => serde_json::json!({"valid":false, "error":error}).to_string(),
    }
}

pub fn project_json(json: &str) -> Result<String, &'static str> {
    let (operation, input) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Signaling => Ok(validation(signal::validate(input))),
        Operation::Fsm => fsm::replay(input),
        Operation::Datachannel => datachannel::text(input, false),
        Operation::Encode => datachannel::text(input, true),
        Operation::Decode => datachannel::binary(input),
        Operation::RollingUpgrade => {
            let env: Handshake<'_> = record(input).ok_or(INVALID)?;
            if let Err(error) = signal::validate(env.signal.get()) {
                return Ok(validation(Err(error)));
            }
            serde_json::to_string(&negotiate(env)).map_err(|_| INVALID)
        }
        Operation::MachineProjection => {
            serde_json::to_string(&project_machine(record(input).ok_or(INVALID)?)?).map_err(|_| INVALID)
        }
    }
}
