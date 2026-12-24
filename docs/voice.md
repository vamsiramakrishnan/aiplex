# Choose how to use voice with Antigravity

**For the microphone inside Hub, start with managed Gemini Enterprise sign-in.**
AIPlex can render the administrator policy without running a gateway, a
loopback token proxy or a delegated OAuth session store on this path.
[Google disables voice input and dictation in Enterprise Gateway mode](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/connect-enterprise-gateway).
Changing the gateway's upstream provider cannot enable a control that Hub
has disabled. Business AI Code (BAIC) documents enterprise model inference.
AIPlex has no verified BAIC transport for Hub speech.

| Requirement | Route | Where AIPlex can enforce |
| --- | --- | --- |
| Use the built-in microphone | Hub with managed business sign-in | No inline control from sign-in alone. Confirm speech availability on the installed build. |
| Keep native sign-in and cap supported BAIC calls | Business sign-in plus [mandatory enterprise egress](egress-identity.md) | Only calls inspected, attributed and admitted by the approved route. Qualify speech separately. |
| Require every model request to use the team access point | Keep Enterprise Gateway. Use the [local companion](#record-a-prompt) if separate audio is approved. | AIPlex governs the team route and the separate Vertex Live session. The latter can incur its own charges. |

## Prepare a managed Hub pilot

For a new, approved cohort, an administrator can generate the
[Google sign-in controls](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/restrict-account-and-project-access)
offline. Use the licence's location (`global`, `us` or `eu`). Select `macos`,
`windows` or `linux` for the target device.

```bash
aiplex mdm hub-enterprise --os macos --project example-project --location global --out-dir pilot
aiplex mdm plan --bundle pilot/enrollment.json
```

Choose a new output directory. Run the plan on the target OS. The renderer makes no device changes.
Review `admin_settings.json` before MDM distribution. It blocks personal
sign-in and pins the enterprise licence, project and location. A licence
pin prevents pay-as-you-go fallback. Review enterprise overages separately.
No licence is provisioned and no microphone permission is granted.

Use the organization's MDM to deploy the reviewed administrator settings.
If a policy already exists, stop and have its owner reconcile the settings.
Do not replace unrelated restrictions or use the pilot as a transition from
a broader fleet enrollment. The renderer neither sets nor clears the gateway
switch. A gateway enabled elsewhere still matters. Run
`aiplex mdm verify --bundle pilot/enrollment.json` for an exact deployment
and check the effective route on each pilot device. The Hub policy cannot
establish coverage of interactive CLI, API key or ADC traffic.

Where per-user limits are mandatory, require approved egress, a trusted
identity verifier and an attributed denial test **before** enrolling users.
A policy file or a successful login cannot establish that coverage. If the
organization cannot approve that path, keep the existing enforced route.

## Check native Antigravity Hub first

Run this on a workstation before deploying a gateway bundle. The check works
without signing in, a microphone or network access.

```bash
aiplex doctor --voice
aiplex doctor --voice -o json
```

The report checks the administrator file, the presence of
`AGY_LLM_GATEWAY_URL` in the current process and `~/.gemini/config/config.json`
using [Google's settings precedence](https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/connect-enterprise-gateway).
A desktop launcher can have a different environment. The output omits
endpoints, credentials and account identifiers. Exit zero means the report
was generated. Read `native_voice` before making a rollout decision.

| Result | Action |
| --- | --- |
| `unsupported` | Enterprise Gateway disables native voice and dictation. Selecting delegated OAuth upstream leaves that client restriction in place. Keep the approved policy. If native speech is required, stop the rollout for this group. |
| `unknown` | Review the suggested next step. A licence pin only describes the intended account. Confirm sign-in and test the installed app. |

### Qualify the three journeys separately

For a native pilot, use an approved Gemini Enterprise business sign-in on a
managed test device. Have an administrator confirm the expected project,
licence and network route. Never disable the production gateway to try voice.
Use synthetic phrases in a local conversation after approval for any
billable activity. [Voice mode](https://antigravity.google/docs/voice-mode/)
can include audio with a task. [Dictation](https://antigravity.google/docs/features/#voice-transcription)
can send surrounding context to the recognizer. Use an empty test project.

| Journey | Success condition | Evidence to keep |
| --- | --- | --- |
| Typed text | Send an approved test request. Observe the answer. | Match the model request to an AIPlex receipt if governance is required. |
| Dictation | Dictate, edit, then discard without submitting. Repeat and submit only if approved. | Compare the two time windows. A receipt after submission proves nothing about the recognition service. |
| Live conversation | Hear a reply, interrupt it, ask the agent for a harmless task, then end the session. | Verify interruption and session end. Record the speech service separately from the agent action and its model request. |

Use approved service logs and existing device diagnostics. Record the app
build, sign-in mode, UTC window, service, method, result and pseudonymous
correlation ID per leg. Omit credentials, audio, prompts and transcripts.
If the service or identity cannot be attributed, leave speech governance
unknown. For a managed claim, reconcile the corresponding quota entry and
billing source. Exercise a denied test policy in isolation. Confirm a denied
speech attempt never reaches the provider. A text receipt, a successful
`aiplex voice` test or a host name alone cannot satisfy that check.

## Record a prompt

The optional companion opens a separate local page. **Dictate** produces
an editable prompt. **Live** adds spoken replies. Only the user's words
enter the draft. Review it before pasting anything into Antigravity. Both
modes use a separate, potentially billable Vertex Gemini Live connection.

Ask your administrator for the access point ID and the full Vertex model
resource. The example uses `talk`. Substitute your project, region and model.
Run the CLI on the machine with your microphone and browser.

```bash
aiplex login
VOICE_MODEL=projects/PROJECT/locations/us-central1/publishers/google/models/gemini-live-2.5-flash-native-audio
aiplex voice talk --model "$VOICE_MODEL"
```

1. Check the access point and model shown on the page. Choose **Start** and
   allow microphone access. Opening the page alone makes no model call.
2. Speak when the page shows **Listening**. **Mute** stops sending audio and
   keeps the session open. **Cancel** stops the session. Work already sent
   can still count against your budget.
3. Choose **Finish**. Wait for the last captions, check names and code
   identifiers, then edit and copy the prompt into Antigravity.
4. Press Ctrl+C in the terminal when done. To start with spoken replies,
   run `aiplex voice talk --model "$VOICE_MODEL" --mode live`.

The local page needs a browser with microphone permission and AudioWorklet
support. Use `--no-open` to print a private loopback link. Keep it out of
logs and chats. Reloading the page discards the local key. Reopen the
original link or restart the command.

## Return one reviewed prompt

With `--print`, **Return prompt** sends the edited text to stdout once and
exits. Only a completed session enables the button. Cancellation, connection
loss and an unfinished turn cannot submit text. The page accepts up to
64 KiB of UTF-8 for return. For ordinary use, copy and paste.

This optional shell example runs your reviewed prompt immediately in an
[interactive Antigravity CLI session](https://antigravity.google/docs/cli/reference/).
Use it only for text you can expose in local process arguments.

```bash
if prompt="$(aiplex voice talk --model "$VOICE_MODEL" --print)" && [ -n "$prompt" ]; then
  agy --prompt-interactive="$prompt"
fi
```

AIPlex itself never runs an agent command or accepts a tool call from Live.
The CLI holds your signed-in AIPlex credential. The browser gets a local key
scoped to this invocation. The gateway holds the provider credential. The
companion writes no recordings to disk. Google receives the audio you send.
The usage ledger records session metadata and usage counts without the audio
or transcript.

## Set up a team access point

Upgrade the gateway to 1.7.0 for usage accounting in binary and text frames.
Verify [Live model availability](https://docs.cloud.google.com/gemini/platform/models/live-api/start-manage-session)
and grant a server-side [Google Cloud identity](model-providers.md) access
to the project and regional origin. In this example the existing identity is
`vertex-team`. Choose a matching project, location and available native audio
model throughout. Allow WebSocket upgrades on the gateway ingress.

Save as `voice-surface.yaml`.

```yaml
identity_ref: vertex-team
surface:
  id: vertex-voice
  protocol: google-genai
  origin: https://us-central1-aiplatform.googleapis.com
  api_version: v1
  project: replace-with-your-project
  location: us-central1
  publisher: google
  models: [gemini-live-2.5-flash-native-audio]
  operations: [live.connect]
```

Save as `talk.yaml`. This example admits verified human users. Restrict it
to your team's [subjects](access-points.md) before sharing. The voice CLI
requires the access point name for the model to match the native model ID.

```yaml
id: talk
caller_kinds: [user]
models:
  - name: gemini-live-2.5-flash-native-audio
    surface_ref: vertex-voice
    native_model: gemini-live-2.5-flash-native-audio
```

On a deployment with [quota accounting](quotaplex-integration.md), bind
`live.connect` on `vertex-voice` to the model, billing project, region,
funding account and `request-count` profile. For a new team access point
with a shared daily budget of 20 sessions, apply the files and budget.

```bash
aiplex llm surfaces apply -f voice-surface.yaml
aiplex access-points apply -f talk.yaml
aiplex budgets create voice-daily --unit requests --amount 20 --window day --access-point talk
aiplex access-points simulate talk --model gemini-live-2.5-flash-native-audio --expect eligible
```

A simulation checks the grants, the policies and the quota binding of
`live.connect` without opening a model session. Each
admitted session counts once regardless of turns. A session limit does
not cap minutes or the Google invoice. For token control, configure
[renewable allowance windows](model-providers.md#websocket-sessions) with
`gemini-live-allowance`. The gateway marks counts as a lower bound when
activity follows the last usage snapshot. An open token reservation can
remain uncertain after an interrupted session.

## Recover from interruptions

- **No microphone** — check permission for the local page and select a
  working input device. Audio starts flowing only after Live accepts setup.
- **Access denied** — verify the selected deployment with `aiplex whoami --server`.
  Sign in again and restart the CLI if the credential expired.
- **Limit reached** — check `aiplex me budgets` and `aiplex me usage`. The
  companion has no direct-to-Google retry.
- **Session stopped** — review and copy any partial text. Start again when
  ready. The CLI ends a session after 20 minutes or two minutes without
  audio. A gateway or provider can end it sooner. Finish waits up to nine
  seconds for the final turn and a quiet interval for late captions. Review
  the ending before using it.
- **Connection lost** — the CLI pings the page and the gateway every 15
  seconds. If either sends nothing and answers no ping for 45 seconds (a
  sleeping laptop, a dropped network), the CLI ends the session and closes
  the gateway connection, so the session stops counting against your
  limits. The gateway applies the same check to the CLI.

### Limits

The CLI defines every timeout and size the page uses and renders them into
the page. The page has no copies of its own; without them it does not
start a session. The page's timers wait three seconds longer than the
CLI's, so the CLI's specific message arrives first.

| Limit | CLI | Page |
| --- | --- | --- |
| Start: gateway handshake, then Live setup | 10 s, then 12 s | 25 s |
| Finish: final turn and late captions | 9 s | 12 s |
| Return prompt (`--print`) | 64 KiB, 10 s request read | 13 s |
| Microphone silence | 2 minutes | — |
| Session | 20 minutes | — |
| Unsent audio before the page stops | — | 1 s (32,000 bytes) |
| Reply audio queued for the speaker | — | 20 s or 512 buffers |
