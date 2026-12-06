use std::collections::{HashMap, HashSet};
use std::path::PathBuf;

use aiplex_authz::check_authorization;
use serde::Deserialize;

#[derive(Debug, Deserialize)]
struct ScopeVectorsFile {
    scope_vectors: Vec<ScopeVector>,
}

#[derive(Debug, Deserialize)]
struct ScopeVector {
    id: String,
    method: String,
    path: String,
    #[serde(default)]
    headers: HashMap<String, String>,
    body: Option<serde_json::Value>,
    scopes: Vec<String>,
    expect: bool,
    reason: String,
}

#[derive(Debug, Deserialize)]
struct KnownDeviationsFile {
    known_deviations: Vec<KnownDeviation>,
}

#[derive(Debug, Deserialize)]
struct KnownDeviation {
    id: String,
    engine: String,
    actual: bool,
    reason: String,
}

fn policies_dir() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
        .join("..")
        .join("policies")
}

fn load_vectors() -> (Vec<ScopeVector>, Vec<KnownDeviation>) {
    let dir = policies_dir();
    let vectors_raw = std::fs::read_to_string(dir.join("scope_vectors.json"))
        .expect("read policies/scope_vectors.json");
    let deviations_raw = std::fs::read_to_string(dir.join("known_deviations.json"))
        .expect("read policies/known_deviations.json");

    let vectors: ScopeVectorsFile =
        serde_json::from_str(&vectors_raw).expect("parse policies/scope_vectors.json");
    let deviations: KnownDeviationsFile =
        serde_json::from_str(&deviations_raw).expect("parse policies/known_deviations.json");

    (vectors.scope_vectors, deviations.known_deviations)
}

fn evaluate_rust_vectors(
    vectors: &[ScopeVector],
    deviations: &[KnownDeviation],
) -> Result<(), Vec<String>> {
    let mut errors = Vec::new();
    if vectors.is_empty() {
        errors.push("scope_vectors must not be empty".to_string());
        return Err(errors);
    }

    let mut vectors_by_id: HashMap<&str, &ScopeVector> = HashMap::new();
    for v in vectors {
        if v.id.trim().is_empty() {
            errors.push("vector has empty id".to_string());
            continue;
        }
        if v.method.trim().is_empty() {
            errors.push(format!("vector {} has empty method", v.id));
        }
        if v.path.trim().is_empty() {
            errors.push(format!("vector {} has empty path", v.id));
        }
        if v.reason.trim().is_empty() {
            errors.push(format!("vector {} has empty reason", v.id));
        }
        if vectors_by_id.insert(v.id.as_str(), v).is_some() {
            errors.push(format!("duplicate vector id {}", v.id));
        }
    }

    let mut seen_deviations: HashSet<(&str, &str)> = HashSet::new();
    let mut rust_deviations: HashMap<&str, &KnownDeviation> = HashMap::new();
    for d in deviations {
        if d.engine != "rust" && d.engine != "opa" {
            errors.push(format!(
                "deviation {} has invalid engine {:?}",
                d.id, d.engine
            ));
            continue;
        }
        if d.reason.trim().is_empty() {
            errors.push(format!(
                "deviation {} ({}) has empty reason",
                d.id, d.engine
            ));
        }
        if !seen_deviations.insert((d.id.as_str(), d.engine.as_str())) {
            errors.push(format!(
                "duplicate deviation entry for {} ({})",
                d.id, d.engine
            ));
            continue;
        }
        match vectors_by_id.get(d.id.as_str()) {
            None => errors.push(format!(
                "deviation {} ({}) references unknown vector id",
                d.id, d.engine
            )),
            Some(v) => {
                if d.actual == v.expect {
                    errors.push(format!(
                        "deviation {} ({}) has actual == expect ({}); remove it",
                        d.id, d.engine, d.actual
                    ));
                }
                if d.engine == "rust" {
                    rust_deviations.insert(d.id.as_str(), d);
                }
            }
        }
    }

    for v in vectors {
        let scopes: HashSet<&str> = v.scopes.iter().map(String::as_str).collect();
        // Headers are part of the shared vector schema (OPA reads x-model-id);
        // Rust check_authorization ignores headers by design.
        let _ = &v.headers;
        let (allowed, reason) = check_authorization(&scopes, &v.path, v.body.as_ref());

        if let Some(dev) = rust_deviations.get(v.id.as_str()) {
            if allowed != dev.actual {
                errors.push(format!(
                    "stale rust deviation for {}: listed actual={} (expect={}), but Rust now returned {} ({:?}); update policies/known_deviations.json",
                    v.id, dev.actual, v.expect, allowed, reason
                ));
            }
        } else if allowed != v.expect {
            errors.push(format!(
                "vector {} mismatch: expect={}, rust returned {} ({:?})",
                v.id, v.expect, allowed, reason
            ));
        }
    }

    if errors.is_empty() {
        Ok(())
    } else {
        Err(errors)
    }
}

#[test]
fn shared_scope_vectors_and_known_deviations_match() {
    let (vectors, deviations) = load_vectors();
    if let Err(errors) = evaluate_rust_vectors(&vectors, &deviations) {
        panic!("scope vector check failed:\n{}", errors.join("\n"));
    }
}

#[test]
fn stale_deviation_is_rejected_bidirectionally() {
    let (vectors, mut deviations) = load_vectors();
    let sample = vectors
        .iter()
        .find(|v| v.id == "mcp-tools-call-allowed")
        .expect("find mcp-tools-call-allowed");
    // Pretend Rust deviates to !expect when it actually matches expect.
    deviations.push(KnownDeviation {
        id: sample.id.clone(),
        engine: "rust".to_string(),
        actual: !sample.expect,
        reason: "synthetic stale deviation".to_string(),
    });
    let errs =
        evaluate_rust_vectors(&vectors, &deviations).expect_err("expected stale deviation to fail");
    assert!(
        errs.iter()
            .any(|e| e.contains("stale rust deviation for mcp-tools-call-allowed")),
        "unexpected errors: {errs:?}"
    );
}
