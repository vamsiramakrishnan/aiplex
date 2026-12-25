# Alert webhooks

An alert webhook receives an HTTP `POST` when something needs an operator: a
budget reaches a threshold, provider limit evidence expires, a quota binding is
quarantined, a policy refuses a request. An alert holds identifiers (also those
of callers), amounts and states. It never holds prompts, responses or
credentials.

A webhook belongs to one tenant. Administrators manage it with `aiplex alerts`,
on the Console's **Alerts** page or through `/api/v1/alerts/webhooks`.

## Create a webhook

```yaml
id: ops
display_name: Operations
format: generic
url: https://alerts.example.com/aiplex
signing_secret_ref: aiplex-alert-hmac-key
events:
  - budget.threshold.80
  - quota.binding_exposure_changed
  - quota.provider_limit_expiry
```

```bash
aiplex alerts apply -f webhook.yaml
aiplex alerts test ops
```

| Field | Meaning |
| --- | --- |
| `enabled` | A webhook is on unless the file says `enabled: false`. One that release 2.2 or earlier saved without this field stays off until you save it again. |
| `format` | `generic` (the default), `slack` or `pagerduty`. |
| `url` | An `https` address that resolves to a public IP address. Redirects are not followed. |
| `signing_secret_ref` | The ID of a Secret Manager secret, which starts with `aiplex-`. The secret's value is never part of the configuration. |
| `events` | One or more of the events below. |
| `budget_ids` | Limits budget events to these budgets. Events that name no budget still arrive. |
| `timeout_ms` | How long AIPlex waits for an answer: 500 to 30000, 5000 by default. |

`aiplex alerts test` sends one `alert.test` event at once, without a retry, and
prints the receiver's status code.

## Events

`aiplex alerts events` prints the first three columns of this table.

| Event | Severity | Sent when | Keys in `details` |
| --- | --- | --- | --- |
| `budget.threshold.50` | info | A budget passed one of its thresholds from 50% to 79%. | `scope_key`, `window_id` |
| `budget.threshold.80` | warning | A budget passed one of its thresholds from 80% to 99%. | `scope_key`, `window_id` |
| `budget.threshold.100` | critical | A budget reached its limit. | `scope_key`, `window_id` |
| `budget.exhausted` | critical | A budget refused a request. | none |
| `budget.topup.requested` | info | Someone asked for a budget top-up. | `budget_id`, `currency`, `principal_id`, `request_id`, `requested_amount`, `unit` |
| `budget.topup.decided` | info, warning | A top-up request was approved or rejected. | `adjustment_entry_id`, `adjustment_id`, `approved_amount`, `budget_id`, `decided_by`, `principal_id`, `request_id`, `status` |
| `quota.unknown_exposure` | warning | Quota attempts have had an unknown outcome for longer than the warning age. Repeats every hour while it lasts. | `attempts`, `exposure`, `exposure_complete`, `oldest_age`, `threshold`, `undated_attempts`, `unreadable_attempts` |
| `quota.binding_exposure_changed` | warning, critical | A quota binding was quarantined, or now reserves the full provider limits. | `binding_id`, `reason`, `state` |
| `quota.provider_limit_expiry` | warning, critical | Provider limit evidence expires within seven days, or has expired. | `binding_id`, `expires_at`, `state` |
| `policy.denial` | warning | A policy refused a request. | none |
| `trust.quarantined` | warning, critical | A resource was quarantined, or a request to a quarantined agent was refused. | `digest` |
| `tool.schema_drift` | warning | A tool's schema differs from the pinned one. | `drift_kind`, `tool_name` |
| `approval.required` | warning | A request waits for a step-up approval. | `canonical_uri`, `elevation_id`, `policy_id`, `principal_id`, `rule_id` |
| `approval.decided` | info, warning | A step-up approval was approved, denied or revoked. | `canonical_uri`, `decided_by`, `elevation_id`, `status` |

`scope_key` says whose limit was reached when a budget counts every caller on its
own, for example `principal:...`. `window_id` names the window of a budget that
has several. Both are left out otherwise.

## The request

With `format: generic` the body is one JSON object:

```json
{
  "id": "alrt_5b1d0c9e3f7a42d68e10",
  "type": "quota.provider_limit_expiry",
  "timestamp": "2027-01-04T08:00:00Z",
  "tenant_id": "acme",
  "severity": "warning",
  "title": "Provider limit evidence expiring",
  "summary": "provider_limits for binding chat-model expiring (expires_at=2027-01-11T08:00:00Z)",
  "resource_kind": "provider-limit",
  "resource_id": "chat-model",
  "reason": "expiring",
  "details": {"binding_id": "chat-model", "expires_at": "2027-01-11T08:00:00Z", "state": "expiring"}
}
```

Budget events also carry `budget_id`, `percent`, `spent`, `limit` and
`currency`. A field AIPlex does not know is left out. `slack` and `pagerduty`
send the same facts in those services' formats.

| Header | Value |
| --- | --- |
| `X-Aiplex-Event` | The event type. |
| `X-Aiplex-Delivery` | The event's ID, the same for every attempt. |
| `X-Aiplex-Signature-256` | `sha256=` and the hex HMAC-SHA256 of the raw body, when the webhook has a signing secret. |

Check the signature over the bytes you received, before you parse them:

```python
expected = "sha256=" + hmac.new(secret, raw_body, hashlib.sha256).hexdigest()
valid = hmac.compare_digest(expected, headers["X-Aiplex-Signature-256"])
```

Answer with any 2xx status. Every other answer means that the alert was not
delivered.

## Delivery

AIPlex delivers an alert at least once within the limits below. A receiver can
get the same alert twice, for example when its answer was lost, or did not come
within the 2 seconds that a replica waits for it when it shuts down. Drop an alert
whose `X-Aiplex-Delivery` you have already seen. Alerts can arrive out of order;
`timestamp` says when each was raised.

A replica sends one alert after another to a webhook. A slow or broken receiver
delays only itself. Every attempt goes to the webhook as it is saved at that
time, so a corrected address or secret also applies to alerts that already wait.

### Alerts about one event

Budget, policy, trust, tool schema and approval alerts report something that
happened once.

- AIPlex repeats the request after a network error, a timeout and the statuses
  408, 429 and 5xx, and when it cannot read the signing secret: up to ten
  attempts within 15 minutes. The wait starts at one to two seconds and doubles
  up to five minutes. A `Retry-After` header is followed up to five minutes.
- It does not repeat the request after any other status. A receiver that answers
  401 or 404 needs a correction, not another request. The alert is lost and the
  API logs `alert not delivered`.
- An alert that says the same as another one within 30 seconds is sent once per
  replica. Two alerts say the same when they differ only in ID, time, wording
  and amount spent. When several replicas refuse requests for the same reason,
  each of them sends the alert.
- These alerts wait in memory, up to 256 for one webhook and 4096 for one
  replica. When there is no room, the least severe ones go first. A replica that
  shuts down [tries once more](production-qualification.md#graceful-shutdown-and-drain)
  to send what is waiting. A replica that crashes loses it. What was refused, blocked or used up stays in the usage ledger, the
  budget's status and the API log.

### Alerts about a standing condition

`quota.provider_limit_expiry`, `quota.binding_exposure_changed` and
`quota.unknown_exposure` report a standing condition: it lasts until someone
acts. The database records which of them each webhook has accepted.

- Each webhook gets a condition once, whatever the number of replicas and
  restarts. `quota.unknown_exposure` repeats every hour while it lasts.
- An alert that is not accepted is offered again for as long as the condition
  lasts: after about 1, 2, 4 and 8 minutes, then every 15 minutes. This holds
  for every status, so the alert arrives after you have corrected the receiver.
- A webhook that is new, or that has a new URL, format or signing secret, gets the
  current conditions within about a minute. One that was switched off gets what it
  has not accepted yet once it is switched on again.
- `timestamp` is the time at which the binding changed or, for the other two, the
  time at which the alert was first due for this webhook. Every attempt carries
  the same one.
- A condition that ends before a receiver accepts it is not reported.

In development mode without a database, these alerts are sent once after each
start.

## Find out why an alert did not arrive

Send a test with `aiplex alerts test <id>`, then look for these lines in the
API log. Each names `tenant_id` and `event`, and, where they are known,
`webhook_id`, `event_id`, `severity` and `attempt`. A failure adds `reason` and,
when there was an answer, `status_code`. The URL, the signing secret and the
answer's body are not logged.

| Log message | Level | Meaning |
| --- | --- | --- |
| `alert delivered` | info | The receiver answered 2xx. |
| `alert delivery failed` | warn | Another attempt follows after `retry_in`. |
| `alert not delivered` | error | The receiver refused the alert or the attempts are used up. `action` says what to check. An alert about a standing condition also has `retry_in`. |
| `alert dropped` | error | The alert was not sent: `queue_full`, `shutdown` or `invalid_alert`. |

`aiplex.alerts.deliveries` counts the same results by event and outcome, and the
bundled Prometheus rule `AIPlexAlertDeliveryFailed` fires when an alert was lost
or a condition could not be delivered. See
[observability](observability.md#metrics).

## Limits

- The receiver must be reachable from the API over HTTPS. The network policy in
  `deploy/k8s/network-policies.yaml` lets API pods reach port 443 only.
- With no replica running, nothing is sent.
- Delivery is tested against local HTTP servers. It has not been validated
  against live Slack or PagerDuty services.
