//! Compare supplied catalog snapshots. No built-in registry, preference values or writes.

use crate::projection_input::{Record, escape_json, nullable, record, replay_request};
use crate::sha256;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

const SCHEMA: i64 = 1;
const INVALID: &str = "settings_meta: invalid input";

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Operation {
    Compare,
    Fingerprint,
    LegacySetting,
}

#[derive(Deserialize)]
struct Entry {
    #[serde(default, deserialize_with = "nullable")]
    key: String,
    #[serde(default, deserialize_with = "nullable")]
    default: String,
}

#[derive(Deserialize)]
struct Catalog {
    schema: i64,
    entries: Vec<Record<Entry>>,
}

#[derive(Deserialize)]
struct Client {
    schema: i64,
    #[serde(default, deserialize_with = "nullable")]
    keys: Vec<Record<Entry>>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Comparison {
    enabled: bool,
    catalog: Record<Catalog>,
    client: Option<Record<Client>>,
}

#[derive(Serialize, Default)]
struct Drift<'a> {
    catalog_hash: String,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    missing_keys: Vec<&'a str>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    extra_keys: Vec<&'a str>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    default_drift_keys: Vec<&'a str>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    unchecked_defaults: Vec<&'a str>,
}

// Keep the legacy wire order, including the original omission rules.
#[derive(Deserialize, Serialize)]
struct LegacySetting {
    key: String,
    title: String,
    about: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    value: String,
    actions: Vec<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    category: String,
}

type Defaults<'a> = BTreeMap<&'a str, &'a str>;

fn index(schema: i64, entries: &[Record<Entry>]) -> Result<Defaults<'_>, String> {
    if schema != SCHEMA {
        return Err(format!("unsupported settings schema version {schema}"));
    }
    let mut keys = Defaults::new();
    for entry in entries {
        if entry.key.is_empty() {
            return Err("settings schema contains an empty key".into());
        }
        if keys.insert(&entry.key, &entry.default).is_some() {
            return Err("settings schema contains a duplicate key".into());
        }
    }
    Ok(keys)
}

fn fingerprint(catalog: &Defaults<'_>) -> String {
    let mut bytes = format!("{SCHEMA}\n").into_bytes();
    for (key, value) in catalog {
        bytes.extend_from_slice(key.as_bytes());
        bytes.push(b'\t');
        bytes.extend_from_slice(value.as_bytes());
        bytes.push(b'\n');
    }
    sha256::hex(&bytes)
}

fn compare(input: &Comparison) -> Result<Option<Drift<'_>>, String> {
    // A disabled sidecar or an old client is not a client reporting zero keys.
    let Some(client) = input.client.as_ref().filter(|_| input.enabled) else {
        return Ok(None);
    };
    let mut reported = index(client.schema, &client.keys)?;
    let catalog = index(input.catalog.schema, &input.catalog.entries)?;
    let mut drift = Drift {
        catalog_hash: fingerprint(&catalog),
        ..Default::default()
    };
    for (key, baseline) in catalog {
        match reported.remove(key) {
            None => drift.missing_keys.push(key),
            Some("") => drift.unchecked_defaults.push(key),
            Some(value) if value != baseline => drift.default_drift_keys.push(key),
            Some(_) => {}
        }
    }
    drift.extra_keys = reported.into_keys().collect();
    Ok(Some(drift))
}

pub fn project_json(json: &str) -> Result<String, String> {
    let (operation, input) = replay_request(json).ok_or(INVALID)?;
    match operation {
        Operation::Compare => {
            let request = record(input).ok_or(INVALID)?;
            serde_json::to_string(&compare(&request)?).map_err(|_| INVALID.to_owned())
        }
        Operation::Fingerprint => {
            let client: Client = record(input).ok_or(INVALID)?;
            let hash = fingerprint(&index(client.schema, &client.keys)?);
            serde_json::to_string(&hash).map_err(|_| INVALID.to_owned())
        }
        Operation::LegacySetting => {
            let setting: LegacySetting = record(input).ok_or(INVALID)?;
            if setting.key.is_empty() {
                return Err(INVALID.to_owned());
            }
            serde_json::to_string(&setting)
                .map(escape_json)
                .map_err(|_| INVALID.to_owned())
        }
    }
}
