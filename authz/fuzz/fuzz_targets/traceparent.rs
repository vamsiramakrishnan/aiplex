//! Fuzzes W3C traceparent parsing used to correlate policy denials.
//! A parsed trace id is always 32 lowercase hex digits, not all zero, and
//! appears in the input.
#![no_main]

use aiplex_authz::denial::trace_id_from_traceparent;
use libfuzzer_sys::fuzz_target;

fuzz_target!(|data: &[u8]| {
    let Ok(value) = std::str::from_utf8(data) else {
        return;
    };
    if let Some(trace) = trace_id_from_traceparent(value) {
        assert_eq!(trace.len(), 32);
        assert!(trace
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b)));
        assert!(trace.bytes().any(|b| b != b'0'));
        assert!(value.contains(&trace));
    }
});
