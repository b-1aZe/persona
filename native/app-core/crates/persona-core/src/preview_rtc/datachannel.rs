//! Both supported channels carry the same event vocabulary. Keep the validated
//! JSON bytes in the frame: explicit zeros, a zero index and extensions survive.

use super::{Degradation, INVALID, MAX_MESSAGE, printable, quoted, validation};
use crate::frame_replay::Octets;
use crate::projection_input::{finite_number, optional_word, record};
use serde::{Deserialize, Serialize};
use serde_json::value::RawValue;

const HEADER: usize = 6;
const VERSION: u8 = 1;
const TEXT_LIMIT: usize = 16 * 1024;
const EMPTY: &str = "empty data channel message";
const BAD_JSON: &str = "invalid data channel JSON";

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Mouse,
    Wheel,
    Key,
    Text,
    Cmd,
    Nav,
    Reload,
    Back,
    Forward,
    SelectChoose,
    SelectClose,
    Dialog,
    Resize,
    Degrade,
    Heartbeat,
    #[serde(untagged)]
    Unknown(String),
}

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Action {
    Down,
    Up,
    Move,
    #[serde(untagged)]
    Unknown(String),
}

#[derive(Deserialize)]
#[serde(rename_all = "lowercase")]
enum Button {
    #[serde(rename = "")]
    Unspecified,
    None,
    Left,
    Middle,
    Right,
    Back,
    Forward,
    #[serde(untagged)]
    Unknown(String),
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
enum EditCommand {
    SelectAll,
    Undo,
    Redo,
    Delete,
    Copy,
    Cut,
    #[serde(untagged)]
    Unknown(String),
}

#[derive(Deserialize)]
struct Finite(#[serde(deserialize_with = "finite_number")] f64);

#[derive(Deserialize)]
struct SelectId(u32);

// Check every recognized field's shape, including fields unused by this kind.
// Null scalar fields receive the same zero values as on a fresh node event.
#[derive(Default, Deserialize)]
#[serde(default)]
struct Event {
    #[serde(deserialize_with = "optional_word")]
    t: Option<Kind>,
    #[serde(deserialize_with = "optional_word")]
    r#type: Option<Action>,
    #[serde(deserialize_with = "optional_word")]
    button: Option<Button>,
    buttons: Option<i64>,
    clicks: Option<i64>,
    mods: Option<i64>,
    dx: Option<Finite>,
    dy: Option<Finite>,
    key: Option<String>,
    code: Option<String>,
    key_code: Option<i64>,
    location: Option<i64>,
    text: Option<String>,
    #[serde(deserialize_with = "optional_word")]
    name: Option<EditCommand>,
    url: Option<String>,
    id: Option<SelectId>,
    index: Option<i64>,
    w: Option<i64>,
    h: Option<i64>,
    dpr: Option<Finite>,
    reason: Option<String>,
    detail: Option<String>,
    #[serde(rename = "x")]
    _x: Option<Finite>,
    #[serde(rename = "y")]
    _y: Option<Finite>,
    #[serde(rename = "seq")]
    _seq: Option<u32>,
    #[serde(rename = "repeat")]
    _repeat: Option<bool>,
    #[serde(rename = "mobile")]
    _mobile: Option<bool>,
    #[serde(rename = "full")]
    _full: Option<bool>,
    #[serde(rename = "on")]
    _on: Option<bool>,
    #[serde(rename = "accept")]
    _accept: Option<bool>,
    #[serde(rename = "select")]
    _select: Option<bool>,
    #[serde(rename = "png")]
    _png: Option<bool>,
}

fn bounded(value: Option<i64>, max: i64, what: &str) -> Result<(), String> {
    if !(0..=max).contains(&value.unwrap_or_default()) {
        return Err(format!("{what} is out of range"));
    }
    Ok(())
}

impl Event {
    fn tag(self) -> Result<u8, String> {
        let action = self.r#type.unwrap_or_else(|| Action::Unknown(String::new()));
        let text = self.text.as_deref().unwrap_or_default();
        let id = self.id.map_or(0, |id| id.0);
        match self.t.unwrap_or_else(|| Kind::Unknown(String::new())) {
            Kind::Mouse => {
                if let Action::Unknown(action) = &action {
                    return Err(format!("mouse type {} is not down, up or move", quoted(action)));
                }
                if let Some(Button::Unknown(button)) = self.button {
                    return Err(format!("mouse button {} is not supported", quoted(&button)));
                }
                bounded(self.buttons, 31, "mouse buttons")?;
                bounded(self.clicks, 10, "mouse clicks")?;
                bounded(self.mods, 15, "mouse mods")?;
                Ok(1)
            }
            Kind::Wheel => {
                if [self.dx, self.dy].into_iter().flatten().any(|v| v.0.abs() > 1e6) {
                    return Err("wheel delta is out of range".into());
                }
                bounded(self.mods, 15, "wheel mods")?;
                Ok(2)
            }
            Kind::Key => {
                match action {
                    Action::Down | Action::Up => {}
                    Action::Move => return Err(r#"key type "move" is not down or up"#.into()),
                    Action::Unknown(raw) => return Err(format!("key type {} is not down or up", quoted(&raw))),
                }
                let key = self.key.as_deref().unwrap_or_default();
                let code = self.code.as_deref().unwrap_or_default();
                if key.len() > 64 || code.len() > 64 {
                    return Err("key or code is too large".into());
                }
                if key.is_empty() && code.is_empty() && self.key_code.unwrap_or_default() == 0 {
                    return Err("key event needs key, code or key_code".into());
                }
                bounded(self.key_code, 65535, "key_code")?;
                bounded(self.location, 7, "key location")?;
                bounded(self.mods, 15, "key mods")?;
                if text.len() > TEXT_LIMIT {
                    return Err("key text is too large".into());
                }
                Ok(3)
            }
            Kind::Text if text.is_empty() => Err("text event needs text".into()),
            Kind::Text if text.len() > TEXT_LIMIT => Err("text is too large".into()),
            Kind::Text => Ok(4),
            Kind::Cmd => match self.name.unwrap_or_else(|| EditCommand::Unknown(String::new())) {
                EditCommand::Unknown(name) => Err(format!("unknown edit command {}", quoted(&name))),
                EditCommand::SelectAll
                | EditCommand::Undo
                | EditCommand::Redo
                | EditCommand::Delete
                | EditCommand::Copy
                | EditCommand::Cut => Ok(5),
            },
            Kind::Nav => match self.url.as_deref().unwrap_or_default() {
                "" => Err("nav needs url".into()),
                url if url.len() > 4096 => Err("nav url is too large".into()),
                url if !printable(url) => Err("nav url contains a control character".into()),
                _ => Ok(6),
            },
            Kind::Reload => Ok(7),
            Kind::Back => Ok(8),
            Kind::Forward => Ok(9),
            Kind::SelectChoose if id == 0 => Err("select_choose needs id".into()),
            Kind::SelectChoose => match self.index {
                None => Err("select_choose needs index".into()),
                Some(0..=1_000_000) => Ok(10),
                Some(_) => Err("select_choose index is out of range".into()),
            },
            Kind::SelectClose if id == 0 => Err("select_close needs id".into()),
            Kind::SelectClose => Ok(11),
            Kind::Dialog if text.len() > TEXT_LIMIT => Err("dialog text is too large".into()),
            Kind::Dialog => Ok(12),
            Kind::Resize => {
                if ![self.w, self.h].iter().all(|v| matches!(v, Some(1..=16384))) {
                    return Err("resize dimensions are out of range".into());
                }
                if self.dpr.is_some_and(|v| !(0.0..=8.0).contains(&v.0)) {
                    return Err("resize dpr is out of range".into());
                }
                Ok(13)
            }
            Kind::Degrade => {
                Degradation::parse(self.reason.as_deref().unwrap_or_default())?;
                if self.detail.is_some_and(|s| s.len() > 512) {
                    return Err("degrade detail is too large".into());
                }
                Ok(14)
            }
            Kind::Heartbeat => Ok(15),
            Kind::Unknown(kind) => Err(format!("unknown data channel event {}", quoted(&kind))),
        }
    }
}

fn check_channel(channel: &str) -> Result<(), String> {
    match channel {
        "input" | "control" => Ok(()),
        _ => Err(format!("unsupported data channel {}", quoted(channel))),
    }
}

fn check_size(length: usize) -> Result<(), String> {
    match length {
        0 => Err(EMPTY.into()),
        1..=MAX_MESSAGE => Ok(()),
        _ => Err(format!("data channel message is too large: {length} bytes")),
    }
}

fn event(raw: &str) -> Result<u8, String> {
    record::<Event>(raw).ok_or(BAD_JSON)?.tag()
}

pub fn decode_text<'a>(channel: &str, message: &'a [u8]) -> Result<&'a str, String> {
    check_channel(channel)?;
    check_size(message.len())?;
    let raw = std::str::from_utf8(message).map_err(|_| "data channel message is not valid UTF-8")?;
    if raw.trim().is_empty() {
        return Err(EMPTY.into());
    }
    event(raw)?;
    Ok(raw)
}

/// Decode a complete frame, not a prefix. The returned JSON borrows the validated wire bytes.
pub fn decode_binary<'a>(channel: &str, message: &'a [u8]) -> Result<&'a str, String> {
    check_channel(channel)?;
    check_size(message.len())?;
    let (header, bytes) = message
        .split_first_chunk::<HEADER>()
        .ok_or("truncated data channel frame")?;
    let [version, tag, a, b, c, d] = *header;
    if version != VERSION {
        return Err(format!("unsupported data channel frame version {version}"));
    }
    if !(1..=15).contains(&tag) {
        return Err(format!("unknown data channel frame tag {tag}"));
    }
    let length = u32::from_be_bytes([a, b, c, d]);
    if length == 0 {
        return Err(EMPTY.into());
    }
    if length as usize != bytes.len() {
        return Err("invalid data channel frame length".into());
    }
    let raw = std::str::from_utf8(bytes).map_err(|_| BAD_JSON)?;
    if event(raw)? != tag {
        return Err("data channel frame tag does not match event".into());
    }
    Ok(raw)
}

pub fn encode(channel: &str, payload: &str) -> Result<Vec<u8>, String> {
    // Encoding has its own bound: even when the payload alone is too large,
    // report the size of the complete frame, not the text-channel length.
    check_channel(channel)?;
    if payload.len() > crate::REPLAY_LIMIT {
        return Err(format!(
            "data channel message is too large: {} bytes",
            HEADER + payload.len()
        ));
    }
    let tag = event(payload)?;
    check_size(HEADER + payload.len())?;
    let mut frame = Vec::with_capacity(HEADER + payload.len());
    frame.extend([VERSION, tag]);
    frame.extend((payload.len() as u32).to_be_bytes());
    frame.extend_from_slice(payload.as_bytes());
    Ok(frame)
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct TextMessage<'a> {
    channel: String,
    #[serde(borrow)]
    payload: &'a RawValue,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct BinaryMessage {
    channel: String,
    frame_hex: Octets<'static>,
}

pub(super) fn text(input: &str, binary: bool) -> Result<String, &'static str> {
    let TextMessage { channel, payload } = record(input).ok_or(INVALID)?;
    if !binary {
        return Ok(validation(decode_text(&channel, payload.get().as_bytes()).map(|_| ())));
    }
    match encode(&channel, payload.get()) {
        Ok(bytes) => serde_json::to_string(&BinaryMessage {
            channel,
            frame_hex: Octets(bytes.into()),
        })
        .map_err(|_| INVALID),
        Err(error) => Ok(validation(Err(error))),
    }
}

pub(super) fn binary(input: &str) -> Result<String, &'static str> {
    let message: BinaryMessage = record(input).ok_or(INVALID)?;
    match decode_binary(&message.channel, &message.frame_hex.0) {
        Ok(payload) => Ok(format!(r#"{{"payload":{payload}}}"#)),
        Err(error) => Ok(validation(Err(error))),
    }
}
