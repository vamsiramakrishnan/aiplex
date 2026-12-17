//! Fuzzes JWT verification against a fixed public key set.
//!
//! The fuzzer holds no private key, so no input may verify. The verifier must
//! not panic on any header, payload or signature and must refuse every input.
#![no_main]

use std::sync::OnceLock;

use aiplex_authz::jwt::{Config, Verifier};
use jsonwebtoken::Algorithm;
use libfuzzer_sys::fuzz_target;

const EC_JWKS: &str = include_str!("../../tests/fixtures/jwks-ec.json");

fn runtime() -> &'static tokio::runtime::Runtime {
    static RT: OnceLock<tokio::runtime::Runtime> = OnceLock::new();
    RT.get_or_init(|| {
        tokio::runtime::Builder::new_current_thread()
            .build()
            .expect("tokio runtime")
    })
}

fn verifier() -> &'static Verifier {
    static V: OnceLock<Verifier> = OnceLock::new();
    V.get_or_init(|| {
        let config = Config {
            issuer: "https://issuer.test".into(),
            audience: "aiplex-api".into(),
            jwks_url: "https://issuer.test/jwks".into(),
            allowed_algorithms: vec![Algorithm::ES256],
        };
        // Constructed inside the runtime: the verifier's HTTP client needs one.
        runtime()
            .block_on(async { Verifier::from_static_jwks(config, EC_JWKS).expect("static jwks") })
    })
}

fuzz_target!(|data: &[u8]| {
    let Ok(token) = std::str::from_utf8(data) else {
        return;
    };
    // An unknown kid would trigger a JWKS refresh over the network. Keep such
    // inputs to header parsing, and send the rest through full verification.
    if let Ok(header) = jsonwebtoken::decode_header(token) {
        if header
            .kid
            .as_deref()
            .is_some_and(|kid| kid != "iap-es256-1")
        {
            return;
        }
    }
    let v = verifier();
    let result = runtime().block_on(v.verify(token));
    assert!(
        result.is_err(),
        "an unsigned fuzz input verified: {token:?}"
    );
});
