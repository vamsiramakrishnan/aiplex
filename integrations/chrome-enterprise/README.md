# AIPlex Enterprise Browser Companion (Chrome / Edge MV3 Scaffold)

This directory contains a zero-secret Manifest V3 companion extension scaffold for managed Google Chrome and Microsoft Edge deployments alongside AIPlex `pkg/mdm` and `pkg/clientplex` (`antigravity-web`).

## Files

- `manifest.json` — Manifest V3 extension descriptor requesting minimal permissions (`storage`, `identity`), host permission scoped to `https://antigravity.google/*`, optional runtime hosts, and `storage.managed_schema`.
- `managed_schema.json` — Chrome/Edge managed storage schema matching `pkg/mdm/browser.go` (`aiplex_base_url`, `access_point_id`, `egress_callout_url`, `mode`, `allowed_workspace_domains`).
- `policy_bridge.js` — Service worker reading `chrome.storage.managed` and exposing fail-closed `evaluateEgressCall` (`/api/v1/egress/evaluate` using canonical `EvaluateRequest` with transformed body and RFC 9470 step-up challenge propagation), `settleEgressCall` (`/api/v1/egress/settle` with JSON or SSE `response_text`), and `checkHealth` (`/readyz`) helpers using a caller-supplied runtime OIDC bearer token. Never stores, logs, or fabricates credentials.

## Enterprise MDM Rollout

Generate zero-secret browser policies across macOS, Linux, and Windows with `pkg/mdm`:

- **Linux**: `/etc/opt/chrome/policies/managed/aiplex-browser-policy.json` and `/etc/opt/edge/policies/managed/aiplex-browser-policy.json`
- **macOS**: Jamf Pro / Kandji `.mobileconfig` embedding `com.google.Chrome` / `com.microsoft.Edge` and extension managed storage (`com.google.Chrome.extensions.<extension_id>` / `com.microsoft.Edge.extensions.<extension_id>`), plus staged JSON under `/Library/Application Support/aiplex/browser/`
- **Windows**: Intune ADMX-backed OMA-URI policy descriptors (`./Device/Vendor/MSFT/Policy/Config/Chrome~Policy~googlechrome/...` and `Edge~Policy~microsoft_edge/...`) plus staged `.reg` policy files under `C:\ProgramData\aiplex\browser\`

Configure `browser_policy.extension_id` (32-character lowercase `[a-p]` ID from your enterprise-packed extension or private Chrome Web Store / Edge Add-ons listing) and `browser_policy.extension_update_url` (or default Chrome Web Store update URL) so `ExtensionInstallForcelist`, `ExtensionSettings`, and `3rdparty` managed storage populate automatically.

## Verifying Managed Policy (`chrome://policy`)

1. Apply the MDM bundle to a test device and restart Chrome or Edge.
2. Open `chrome://policy` (or `edge://policy`), click **Reload policies**, and confirm:
   - `AllowedDomainsForApps` / `RestrictSigninToPattern` (if configured)
   - `ProxyMode` (`pac_script`) and `ProxyPacUrl` (in `managed-egress` mode)
   - `ExtensionInstallForcelist` and `ExtensionSettings`
   - Extension policy values for `aiplex_base_url`, `access_point_id`, `egress_callout_url`, `mode`, and `allowed_workspace_domains` (visible with **Show policies with no value set** unchecked).

## Security & Enforcement Boundary (Important)

- **Hosted `antigravity.google` has no native `gateway.enabled` setting.** Interactive Google Workspace sign-in and Workspace connectors continue to use Google's web auth flow.
- **This companion extension does not inspect or block raw browser network traffic on its own.** Full network inspection, payload evaluation, and blocking of raw browser or non-extension requests to `antigravity.google` require a **corporate forward proxy / Secure Web Proxy (SWP)** configured via `ProxyMode` / `ProxyPacUrl` (calling `/api/v1/egress/evaluate`) together with network-level egress enforcement blocking unproxied outbound traffic.
- **`URLBlocklist` caveat:** Chrome/Edge `URLBlocklist` is unconditional and cannot gate access on whether the companion extension or PAC proxy is healthy. Use `block_unmanaged_antigravity_web` alongside SWP egress rules rather than relying on `URLBlocklist` alone.
- **Validation status:** This scaffold has not been published to the Chrome Web Store or tested live inside an enrolled enterprise Chrome/Edge browser fleet from this repository.
