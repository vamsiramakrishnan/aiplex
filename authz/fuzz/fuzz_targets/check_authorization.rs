//! Fuzzes the scope check that decides every data-plane request.
//!
//! Input: scopes, path and body separated by 0xff bytes. Besides "no panic",
//! the decision must be consistent:
//! - an allow carries no reason and a deny always carries one;
//! - a path with a traversal sequence is never allowed (health probes match
//!   exactly and cannot contain one);
//! - granting the scope a "missing scope: X" denial names makes that request
//!   allowed, so denial reports always point at the grant that would fix them;
//! - adding scopes never turns an allow into a deny.
#![no_main]

use std::collections::HashSet;

use aiplex_authz::{check_authorization, missing_scope_from, plane_for_scope};
use libfuzzer_sys::fuzz_target;

fn traversal(path: &str) -> bool {
    let base = path.split('?').next().unwrap_or(path).to_ascii_lowercase();
    ["//", "\\", "%2e", "%2f", "%5c"]
        .iter()
        .any(|n| base.contains(n))
        || base.split('/').any(|seg| seg == "." || seg == "..")
}

fuzz_target!(|data: &[u8]| {
    let mut parts = data.split(|b| *b == 0xff);
    let scopes_raw = String::from_utf8_lossy(parts.next().unwrap_or_default()).into_owned();
    let path = String::from_utf8_lossy(parts.next().unwrap_or_default()).into_owned();
    let body: Option<serde_json::Value> = parts
        .next()
        .and_then(|raw| serde_json::from_slice(raw).ok());

    let scopes: HashSet<&str> = scopes_raw.split(' ').filter(|s| !s.is_empty()).collect();
    let (allowed, reason) = check_authorization(&scopes, &path, body.as_ref());

    assert_eq!(
        allowed,
        reason.is_none(),
        "allow/reason mismatch: {reason:?}"
    );
    if allowed && traversal(&path) {
        panic!("allowed a traversal path {path:?}");
    }

    if let Some(reason) = &reason {
        if let Some(required) = reason.strip_prefix("missing scope: ") {
            let _ = plane_for_scope(required);
            let _ = missing_scope_from(reason);
            let mut granted = scopes.clone();
            granted.insert(required);
            let (now, why) = check_authorization(&granted, &path, body.as_ref());
            assert!(now, "granting {required:?} did not allow {path:?}: {why:?}");
        }
    } else {
        let mut more = scopes.clone();
        more.insert("unrelated:scope");
        more.insert("mcp:tools:*");
        assert!(
            check_authorization(&more, &path, body.as_ref()).0,
            "extra scopes denied a request that was allowed"
        );
    }
});
