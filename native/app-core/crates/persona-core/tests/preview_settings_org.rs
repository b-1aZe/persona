//! Fixture answers and case names never cross the projection boundary.
use persona_core::{REPLAY_LIMIT, organization_state, preview_rtc, settings_meta};
use serde_json::{Value, json};
use std::collections::BTreeSet;

const SIGNALS: &str = include_str!("../../../../../spec/fixtures/preview-rtc/signaling.json");
const FSM: &str = include_str!("../../../../../spec/fixtures/preview-rtc/fsm-cases.json");
const EVENTS: &str = include_str!("../../../../../spec/fixtures/preview-rtc/datachannel.json");
const ROLLING: &str = include_str!("../../../../../spec/fixtures/preview-rtc/rolling-upgrade.json");
const MACHINES: &str = include_str!("../../../../../spec/fixtures/preview-rtc/machine-projection.json");
const SETTINGS: &str = include_str!("../../../../../spec/fixtures/settings-meta/cases.json");
const STATES: &str = include_str!("../../../../../spec/fixtures/organization-snapshot/state-mapping.json");
const MANIFEST: &str = include_str!("../../../tests/preview_settings_org_manifest.json");
const FLAGS: &str = "module.screen-share";
const KINDS: [&str; 15] = [
    "mouse",
    "wheel",
    "key",
    "text",
    "cmd",
    "nav",
    "reload",
    "back",
    "forward",
    "select_choose",
    "select_close",
    "dialog",
    "resize",
    "degrade",
    "heartbeat",
];

fn parse(text: &str) -> Value {
    serde_json::from_str(text).unwrap()
}

fn rows(source: &str, key: &str, n: usize) -> Vec<Value> {
    let doc = parse(source);
    assert_eq!(doc[if key == "settings_meta" { "schema" } else { "version" }], 1);
    let cases = doc["cases"].as_array().unwrap();
    let names: Vec<_> = cases.iter().map(|c| c["name"].as_str().unwrap()).collect();
    let manifest = parse(MANIFEST);
    assert_eq!(manifest.as_object().unwrap().len(), 3);
    assert_eq!(manifest["preview_rtc"].as_object().unwrap().len(), 5);
    let expected = manifest.get(key).unwrap_or(&manifest["preview_rtc"][key]);
    assert_eq!(cases.len(), n);
    assert_eq!(names.iter().collect::<BTreeSet<_>>().len(), n);
    assert_eq!(&json!(names), expected);
    cases.clone()
}

fn fields(row: &Value, names: &[&str]) -> Value {
    Value::Object(
        names
            .iter()
            .filter_map(|&k| row.get(k).map(|v| (k.to_owned(), v.clone())))
            .collect(),
    )
}

fn request(op: &str, input: &Value) -> String {
    json!({"operation":op, "input":input}).to_string()
}

fn preview(op: &str, input: &Value) -> Value {
    parse(&preview_rtc::project_json(&request(op, input)).unwrap())
}

fn validation(got: &Value, row: &Value) {
    assert_eq!(got["valid"], row["valid"], "{}: {got}", row["name"]);
    if row["valid"] == false {
        assert_eq!(got.as_object().unwrap().len(), 2);
        assert!(
            got["error"].as_str().unwrap().contains(row["error"].as_str().unwrap()),
            "{got}"
        );
    } else {
        assert_eq!(got, &json!({"valid":true}));
    }
}

#[test]
fn all_signals_routes_and_machine_gates() {
    for row in rows(SIGNALS, "signaling", 16) {
        validation(&preview("signaling", &row["payload"]), &row);
    }
    for row in rows(ROLLING, "rolling_upgrade", 4) {
        let input = fields(
            &row,
            &["hub_supports_rtc", "node_capabilities", "signal_route", "signal"],
        );
        assert_eq!(
            preview("rolling_upgrade", &input),
            fields(
                &row,
                &[
                    "negotiated_transport",
                    "fallback",
                    "routed",
                    "legacy_preview_route",
                    "http_status",
                    "node_calls"
                ]
            )
        );
    }
    for row in rows(MACHINES, "machine_projection", 3) {
        let mut input = fields(&row, &["node_protocol", "node_capabilities", "module_features"]);
        input["required_feature"] = json!(FLAGS);
        assert_eq!(
            preview("machine_projection", &input),
            fields(&row, &["preview_webrtc", "wire"])
        );
    }
    for protocol in [-1, 0, 1, 7] {
        for caps in [json!([]), json!(["preview"]), json!(["preview_webrtc_v1"])] {
            for features in [
                json!([]),
                json!(["modules", "module.other"]),
                json!(["modules", "module.host"]),
            ] {
                let input = json!({"node_protocol":protocol, "node_capabilities":caps,
                    "module_features":features, "required_feature":"module.host"});
                let live = protocol > 0 && caps[0] == "preview_webrtc_v1" && features[1] != "module.other";
                let wire = if live {
                    json!({"preview_webrtc":true})
                } else {
                    json!({})
                };
                assert_eq!(
                    preview("machine_projection", &input),
                    json!({"preview_webrtc":live,"wire":wire})
                );
            }
        }
    }
}

#[test]
fn signal_limits_are_bytes_and_only_recognized_shapes_can_negotiate() {
    let seed = &parse(SIGNALS)["cases"][0]["payload"];
    for (path, limit) in [("session", 128), ("tab", 128), ("sdp", 32768)] {
        for n in [limit - 1, limit, limit + 1] {
            let mut msg = seed.clone();
            msg[path] = json!("a".repeat(n));
            assert_eq!(preview("signaling", &msg)["valid"], n <= limit);
        }
    }
    let mut msg = seed.clone();
    msg["future"] = json!("");
    let n = 65536 - msg.to_string().len();
    for len in [n, n + 1] {
        msg["future"] = json!("x".repeat(len));
        assert_eq!(preview("signaling", &msg)["valid"], len == n);
    }
    let mut invalid = seed.clone();
    invalid["session"] = json!("invalid/session");
    let refusal = json!({"valid":false, "error":"session contains an invalid character"});
    assert_eq!(preview("signaling", &invalid), refusal);
    for route in ["present", "absent"] {
        let input = json!({"signal_route":route, "hub_supports_rtc":true,"node_capabilities":["preview_webrtc_v1"], "signal":invalid});
        assert_eq!(preview("rolling_upgrade", &input), refusal);
    }
    let mut ice = parse(SIGNALS)["cases"][2]["payload"].clone();
    for (key, max) in [("candidate", 2048), ("sdp_mid", 64), ("username_fragment", 256)] {
        ice["candidate"][key] = json!("é".repeat(max / 2));
        assert_eq!(preview("signaling", &ice)["valid"], true);
        ice["candidate"][key] = json!("é".repeat(max / 2 + 1));
        assert_eq!(preview("signaling", &ice)["valid"], false);
        ice["candidate"][key] = json!("x");
    }
    for index in [0, 255, 256, 65535, 65536] {
        ice["candidate"]["sdp_mline_index"] = json!(index);
        assert_eq!(preview("signaling", &ice)["valid"], index <= 255);
    }
    for (key, value) in [
        ("candidate", json!([])),
        ("degrade", json!({})),
        ("kind", json!({"offer":null})),
        ("tab", json!("a\u{7f}")),
        ("generation", json!(-1)),
        ("epoch", json!(0.1)),
        ("sdp", json!("\r\n")),
    ] {
        let mut msg = seed.clone();
        msg[key] = value;
        assert_eq!(preview("signaling", &msg)["valid"], false);
    }
}

#[test]
fn all_transitions_include_current_high_water_and_rejections() {
    for row in rows(FSM, "fsm", 5) {
        let steps = row["steps"].as_array().unwrap();
        let events: Vec<_> = steps
            .iter()
            .map(|s| fields(s, &["op", "at_ms", "epoch", "generation", "degrade_reason"]))
            .collect();
        let trace = preview(
            "fsm",
            &json!({"capable":row["capable"], "timeout_ms":row["timeout_ms"], "steps":events}),
        );
        assert_eq!(trace["initial"], row["initial"]);
        assert_eq!(trace["steps"].as_array().unwrap().len(), steps.len());
        let mut last = &row["initial"];
        let (mut epoch, mut generation) = (json!(0), json!(0));
        for (i, want) in steps.iter().enumerate() {
            let accepted = want["accepted"] != false;
            if accepted && want.get("epoch").is_some() {
                epoch = want["epoch"].clone();
                generation = want["generation"].clone();
            }
            let changed = last["state"] != want["state"];
            if let Some(pinned) = want.get("changed") {
                assert_eq!(pinned, changed);
            }
            let expected = json!({"from":last["state"], "state":want["state"], "accepted":accepted, "changed":changed,
                "reason":want["reason"].as_str().unwrap_or_default(), "epoch":epoch, "generation":generation});
            assert_eq!(trace["steps"][i], expected, "{} step {i}", row["name"]);
            last = want;
        }
    }
}

#[test]
fn bounded_timeline_laws_for_stale_pairs_clock_reversal_and_terminal_states() {
    for capable in [true, false] {
        for start in ["offer", "answer", "candidate", "connected", "degrade", "close"] {
            for next in ["tick", "offer", "candidate", "connected", "degrade", "close"] {
                for at in [-100, 0, 3999, 4000, 4001] {
                    for (e, g) in [(0, 1), (1, 0), (1, 9), (2, 1), (2, 2), (2, 3), (3, 1)] {
                        let trace = preview(
                            "fsm",
                            &json!({"capable":capable, "steps":[
                            {"op":start,"at_ms":0,"epoch":2,"generation":2},
                            {"op":next,"at_ms":at,"epoch":e,"generation":g},
                            {"op":"connected","at_ms":0,"epoch":4,"generation":1},
                            {"op":"close","at_ms":3},{"op":"close","at_ms":4}]}),
                        );
                        let steps = &trace["steps"];
                        let local = matches!(next, "tick" | "close");
                        let fresh = start != "close" && (e, g) > (2, 2) && g != 0;
                        assert_eq!(steps[1]["accepted"], local || fresh);
                        let ranks = ["idle", "connecting", "webrtc", "degraded_cdp", "closed"];
                        let rank = |s: &Value| ranks.iter().position(|p| s == *p).unwrap();
                        for s in steps.as_array().unwrap() {
                            assert!(rank(&s["from"]) <= rank(&s["state"]));
                            assert_eq!(s["changed"], s["from"] != s["state"]);
                        }
                        if steps[0]["state"] == "connecting" && at >= 4000 && next != "close" {
                            assert_eq!(steps[2]["reason"], "ice_timeout");
                        }
                        assert_eq!(steps[4]["state"], "closed");
                        assert_eq!(steps[4]["changed"], false);
                        assert_eq!(steps[4]["epoch"], steps[3]["epoch"]);
                    }
                }
            }
        }
    }
}

#[test]
fn all_events_round_trip_with_independently_pinned_tags_and_big_endian_lengths() {
    assert_eq!(parse(EVENTS)["max_message_bytes"], 65536);
    let mut tags = BTreeSet::new();
    for row in rows(EVENTS, "datachannel", 29) {
        let input = fields(&row, &["channel", "payload"]);
        let got = preview("datachannel", &input);
        validation(&got, &row);
        let encoded = preview("encode", &input);
        if row["valid"] == false {
            assert_eq!(got, encoded);
            continue;
        }
        let payload = row["payload"].to_string();
        let tag = (KINDS.iter().position(|t| row["payload"]["t"] == *t).unwrap() + 1) as u8;
        tags.insert(tag);
        let channel = row["channel"].as_str().unwrap();
        let frame = preview_rtc::encode(channel, &payload).unwrap();
        assert_eq!(&frame[..2], &[1, tag]);
        assert_eq!(&frame[2..6], &(payload.len() as u32).to_be_bytes());
        assert_eq!(&frame[6..], payload.as_bytes());
        assert_eq!(preview_rtc::decode_binary(channel, &frame).unwrap(), payload);
        assert_eq!(preview("decode", &encoded), json!({"payload":row["payload"]}));
    }
    assert_eq!(tags.len(), 15);
}

#[test]
fn fail_closed_for_every_header_byte_invalid_utf8_and_size_edges() {
    let channel = "input";
    let event = r#"{"t":"reload","extra":true}"#;
    let frame = preview_rtc::encode(channel, event).unwrap();
    for pos in 0..6 {
        for byte in 0..=255 {
            let mut bad = frame.clone();
            bad[pos] = byte;
            assert_eq!(preview_rtc::decode_binary(channel, &bad).is_ok(), byte == frame[pos]);
        }
    }
    for end in 0..frame.len() {
        assert!(preview_rtc::decode_binary(channel, &frame[..end]).is_err());
    }
    for raw in [
        "{}",
        "[]",
        "null",
        "  ",
        "{}{}",
        r#"{"t":"reload","seq":-1}"#,
        r#"{"t":"reload","t":"back"}"#,
        r#"{"t":"mouse","type":"up","x":1e400}"#,
        r#"{"t":"heartbeat","accept":"yes"}"#,
        r#"{"t":"reload","index":1.5}"#,
    ] {
        assert!(preview_rtc::decode_text(channel, raw.as_bytes()).is_err(), "{raw}");
    }
    assert!(preview_rtc::decode_text(channel, &[0xff]).is_err());
    assert!(preview_rtc::decode_text("future", event.as_bytes()).is_err());
    for n in 65529..=65537 {
        let raw = event.to_owned() + &" ".repeat(n - event.len());
        assert_eq!(preview_rtc::decode_text(channel, raw.as_bytes()).is_ok(), n <= 65536);
        let binary = preview_rtc::encode(channel, &raw);
        assert_eq!(binary.is_ok(), n <= 65530);
        if n > 65530 {
            assert_eq!(
                binary.unwrap_err(),
                format!("data channel message is too large: {} bytes", n + 6)
            );
        }
        let mut packet = vec![1, 7];
        packet.extend((n as u32).to_be_bytes());
        packet.extend(raw.as_bytes());
        assert_eq!(preview_rtc::decode_binary(channel, &packet).is_ok(), n <= 65530);
    }
}

#[test]
fn drift_fingerprint_and_exact_legacy_wire() {
    let doc = parse(SETTINGS);
    let entries = doc["fingerprint"]["keys"].as_array().unwrap();
    let hash = &doc["fingerprint"]["hash"];
    let catalog = json!({"schema":doc["schema"],"entries":entries});
    for row in rows(SETTINGS, "settings_meta", 8) {
        let mut keys = row["report"].as_array().cloned().unwrap_or_default();
        for e in entries {
            if !row["drop"].as_array().is_some_and(|v| v.contains(&e["key"]))
                && !keys.iter().any(|k| k["key"] == e["key"])
            {
                keys.push(e.clone());
            }
        }
        if row["reverse"] == true {
            keys.reverse();
        }
        let client = (row["legacy"] != true).then(|| json!({"schema":doc["schema"],"keys":keys}));
        let input = json!({"enabled":row["disabled"] != true, "catalog":catalog, "client":client});
        let mut want = row["expected"].clone();
        if !want.is_null() {
            want["catalog_hash"] = hash.clone();
        }
        assert_eq!(
            parse(&settings_meta::project_json(&request("compare", &input)).unwrap()),
            want
        );
    }
    let legacy = settings_meta::project_json(&request("legacy_setting", &doc["legacy_setting"])).unwrap();
    assert!(SETTINGS.contains(&legacy));
    let mut data = json!({"schema":doc["schema"], "keys":entries});
    let fingerprint = |data: &Value| parse(&settings_meta::project_json(&request("fingerprint", data)).unwrap());
    assert_eq!(&fingerprint(&data), hash);
    data["keys"][0]["impact"] = json!("reworded");
    data["keys"].as_array_mut().unwrap().reverse();
    assert_eq!(&fingerprint(&data), hash);
    data["keys"][0]["default"] = json!("changed");
    assert_ne!(&fingerprint(&data), hash);
}

#[test]
fn invalid_catalogs_and_clients_cannot_produce_partial_drift() {
    let mut comparison = json!({"enabled":true,"catalog":{"schema":1,"entries":[]},"client":{"schema":1,"keys":[]}});
    for (side, key) in [("client", "keys"), ("catalog", "entries")] {
        for bad in [
            json!({"schema":2,key:[]}),
            json!({"schema":1,key:[{"key":""}]}),
            json!({"schema":1,key:[{"key":"k"},{"key":"k","default":"other"}]}),
            json!({"schema":1,key:[["x"]]}),
        ] {
            let mut input = comparison.clone();
            input[side] = bad;
            assert!(settings_meta::project_json(&request("compare", &input)).is_err());
        }
    }
    for n in 0..64 {
        comparison["catalog"]["entries"] = json!(
            (0..n)
                .rev()
                .map(|i| json!({"key":format!("key{i:02}")}))
                .collect::<Vec<_>>()
        );
        let drift = parse(&settings_meta::project_json(&request("compare", &comparison)).unwrap());
        if n == 0 {
            assert!(drift.get("missing_keys").is_none());
        } else {
            assert_eq!(
                drift["missing_keys"],
                json!((0..n).map(|i| format!("key{i:02}")).collect::<Vec<_>>())
            );
        }
    }
}

#[test]
fn all_runtime_mappings_and_durable_precedence() {
    let project = |input: &Value| parse(&organization_state::project_json(&input.to_string()).unwrap());
    for row in rows(STATES, "organization_state", 14) {
        assert_eq!(project(&row["input"]), row["expected"], "{}", row["name"]);
    }
    let mut legacy = json!({"machine_status":"available","session_status":"future_status"});
    let idle = json!({"state":"stopped", "activity":"idle", "availability":"available"});
    assert_eq!(project(&legacy), idle);
    legacy["session_state"] = json!("");
    assert_eq!(project(&legacy), idle);
    legacy["session_state"] = json!("future_state");
    assert_eq!(
        project(&legacy),
        json!({"state":null,"activity":"","availability":"unknown"})
    );
    let missing_session = project(&json!({"machine_status":"available","accept_loaded":true}));
    assert_eq!(
        missing_session,
        json!({"state":null,"activity":"","availability":"unknown"})
    );
    for status in ["available", "unknown", "offline", "stale", "not_applicable", "future"] {
        for state in ["working", "needs_you", "unread", "idle", "offline", "unknown", "future"] {
            for loaded in [true, false] {
                let mut input = json!({"machine_status":status,"session_state":state,"accept_loaded":loaded});
                let projected = project(&input);
                input["supervisor_wait"] = json!(true);
                assert_eq!(project(&input), projected);
                if status != "available" || matches!(state, "future" | "unknown") {
                    assert_eq!(projected["state"], Value::Null);
                    assert_eq!(projected["activity"], "");
                }
                input["owner_decision"] = json!(true);
                input["planned"] = json!(true);
                let availability = if status == "future" { "unknown" } else { status };
                assert_eq!(
                    project(&input),
                    json!({"state":"needs_you", "activity":"owner_decision", "availability":availability})
                );
            }
        }
    }
}

#[test]
fn envelopes_reject_duplicates_wrong_types_and_excess_utf8_bytes() {
    type Project = fn(&str) -> bool;
    for (accepts, good, duplicate) in [
        (
            (|s: &str| preview_rtc::project_json(s).is_ok()) as Project,
            r#"{"operation":"signaling","input":{}}"#,
            r#"{"operation":"signaling","operation":"fsm","input":{}}"#,
        ),
        (
            |s| settings_meta::project_json(s).is_ok(),
            r#"{"operation":"fingerprint","input":{"schema":1,"keys":[]}}"#,
            r#"{"operation":"fingerprint","input":{"schema":1,"schema":1}}"#,
        ),
        (
            |s| organization_state::project_json(s).is_ok(),
            r#"{"machine_status":"stale"}"#,
            r#"{"machine_status":"offline","machine_status":"available"}"#,
        ),
    ] {
        let padded = good.to_owned() + &" ".repeat(REPLAY_LIMIT - good.len());
        assert!(accepts(&padded));
        for invalid in [duplicate, "null", "[]", "{}", "{", "{}{}", &format!("{padded} ")] {
            assert!(!accepts(invalid));
        }
    }
}
