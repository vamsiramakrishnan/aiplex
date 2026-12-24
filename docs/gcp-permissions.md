# Google Cloud permissions

What the person or pipeline that deploys AIPlex needs on Google Cloud, what
the running platform's identities are granted, and how to check before you
apply.

**Not validated against a live project.** The permission table, the
preflight, the custom role and the narrowed runtime grants below are based
on Google's documentation and checked by unit tests with a fake Google API.
None of it has been run against a real Google Cloud project. Treat a first
deployment as a test.

## Optional device enrollment

For the [Linux endpoint broker](endpoint-broker.md), grant only the enrollment job `roles/cloudkms.signer` on a dedicated asymmetric CryptoKey. Run it with a separate workload identity. The API verifies public pins offline. The broker and the API need no signing grant. See [Cloud KMS setup](../cmd/aiplex-broker-enroll/README.md) and [Firestore retention](process-replay.md). The standard deployer does not provision the issuer.

## Check before you deploy

```bash
aiplex platform preflight                     # project from the current context
aiplex platform preflight --project my-project -o json
```

The preflight reads `deploy/terraform/terraform.tfvars` to see which features
are on, then, with your Application Default Credentials (the credentials
Terraform uses, from `gcloud auth application-default login`):

- calls `testIamPermissions` on the project for every permission the enabled
  features need, in batches of at most 100; on the organization for workforce
  identity pools; and on the Terraform state bucket when it already exists;
- lists enabled APIs, separating "disabled" from "cannot check";
- reads the project's billing state.

For each missing permission it shows the narrowest predefined role that holds
it and the `gcloud ... add-iam-policy-binding` command that grants that role to
the account it checked. It exits with status 3 when a required permission,
a bootstrap API or billing is missing, and 1 when a permission could not be
checked (fail closed). A permission whose need is *unverified* (see below) is
reported as a warning and does not fail the check.

`aiplex platform apply` runs the same check before it creates anything and
refuses on failure; `--skip-preflight` skips it with a warning. `aiplex init`
runs it as information (it does not ask for Owner or Editor), and
`aiplex doctor` reports its failures as warnings.

**The check is advisory.** `testIamPermissions` answers from allow policies.
Organization policy constraints, IAM deny policies, VPC Service Controls
perimeters, quotas and conditions on specific resources can still stop an apply
that the preflight passed. Equally, a resource that already exists is not
re-created, so an existing deployment may apply with fewer permissions.

Never paste the output of `gcloud auth print-access-token` anywhere; the
preflight does not print tokens and does not need you to.

## What the deployer needs

The single source of truth is the table in
[`internal/gcpsetup/requirements.go`](../internal/gcpsetup/requirements.go).
A test parses every `resource` and `data` block in `deploy/terraform/*.tf`
and fails when a resource type has no entry, so the table cannot fall behind
the Terraform. Another test fails when the API list in `main.tf` differs from
the table.

| Feature | On when | APIs Terraform enables | Predefined roles that cover it |
| --- | --- | --- | --- |
| `state` | always | storage | `roles/storage.admin` on the project (the CLI creates the bucket and turns on versioning); `roles/storage.objectUser` on the state bucket |
| `core` | always | alloydb, artifactregistry, certificatemanager, compute, container, firestore, iam, mesh, monitoring, privateca, secretmanager, servicenetworking | `alloydb.editor`, `artifactregistry.editor`, `certificatemanager.admin`, `compute.networkAdmin`, `compute.securityAdmin`, `container.clusterAdmin`, `container.developer`, `datastore.owner`, `iam.roleAdmin`, `iam.serviceAccountAdmin`, `iam.serviceAccountUser`, `iam.workloadIdentityPoolAdmin`, `monitoring.alertPolicyEditor`, `resourcemanager.projectIamAdmin`, `secretmanager.editor`, `secretmanager.secretAccessor`, `serviceusage.serviceUsageAdmin` |
| `dns` | `manage_dns = true` (default) | dns | `dns.editor` |
| `backup` | always | cloudscheduler, storage | `cloudscheduler.admin`, `iam.serviceAccountCreator`, `iam.serviceAccountDeleter` (plus roles already listed for core and state) |
| `binary-authorization` | always | binaryauthorization, cloudkms, containeranalysis | `binaryauthorization.attestorsAdmin`, `binaryauthorization.policyEditor`, `cloudkms.admin`, `cloudkms.publicKeyViewer`, `containeranalysis.admin` |
| `workforce-identity` | `organization_id` set | iam | `roles/iam.workforcePoolAdmin` **on the organization** (plus `iam.roleAdmin` and `resourcemanager.projectIamAdmin` on the project) |
| `alert-email` | `alert_email` set | monitoring | `monitoring.notificationChannelEditor` |
| `telemetry` | `otel_collector = true` (default; keep equal to Helm `otel.enabled` and `otel.collector`) | cloudtrace, monitoring | nothing beyond core (`iam.serviceAccountAdmin`, `resourcemanager.projectIamAdmin`) |
| `dedicated-network` | `cluster_network = "aiplex"` (default `"default"`; `aiplex init` writes `"aiplex"` for new installs) | compute | `compute.networkAdmin` (Cloud Router and NAT, Private Google Access on the subnet) |
| `external-agent-federation` | `aws_account_id` or `azure_agent_tenant_id` set | iam | nothing beyond core (`iam.workloadIdentityPoolAdmin`) |

The Helm step of `aiplex platform apply` installs the Gateway, routes and Cloud
Armor attachment (Gateway API custom resources) and creates namespaced Roles
and RoleBindings for the API. Kubernetes lets you create a Role only when you hold
its permissions yourself; `roles/container.developer` covers the objects in
those Roles. The table covers Terraform and the state bucket, not the Helm
step.

`cloudresourcemanager.googleapis.com` and `serviceusage.googleapis.com` must
be enabled before Terraform runs (Terraform enables every other API through
them); the preflight fails when either is disabled.

`aiplex platform preflight --print-bindings` prints the role grants above as
`gcloud` commands for your account and enabled features.
`aiplex platform preflight -o json` lists every permission it found missing.

### How the table is built, and what is unverified

Permission names, and which predefined roles contain them, come from Google's
IAM role reference (`https://docs.cloud.google.com/iam/docs/roles-permissions/<service>`),
each table entry cites its page. "Narrowest role" means the
predefined role that contains the permission with the fewest other
permissions, preferring a role of the same service and skipping basic, legacy
and service-agent roles.

Every permission in the table exists in that reference. A permission is marked
**unverified** when Google's documentation does not confirm that the Terraform
operation needs it:

| Permission | Resource | Why unverified |
| --- | --- | --- |
| `iam.serviceAccounts.actAs` | `google_container_cluster` | GKE documents Service Account User for a user-managed node service account; Autopilot with the default Compute Engine service account is not covered. (It is verified for the Cloud Scheduler job, which attaches a service account.) |
| `compute.networks.addPeering` | `google_service_networking_connection` | The private services access guide names `roles/compute.networkAdmin`, not individual permissions. |
| `compute.networks.updatePolicy` | `google_compute_firewall` | Not stated for firewall rule creation. |
| `containeranalysis.notes.attachOccurrence` | `google_binary_authorization_attestor` | The permission checked on the note when an attestor references it is not stated. |
| `datastore.schemas.get`, `datastore.schemas.update` | `google_firestore_field` (TTL) | The role reference names index permissions `datastore.schemas.*`; the exact check for field TTL updates is not stated. |
| `container.*` (namespaces, deployments, services, config maps, jobs, secrets, service accounts) | `helm_release`, `kubernetes_namespace`, `kubernetes_service_account`, `kubernetes_deployment`, `kubernetes_service` | For the Helm releases it depends on what the Ory charts render; for all of them the GKE mapping from Kubernetes calls to these permissions was not validated against a live cluster. |
| `container.thirdPartyObjects.*` | `helm_release` | The chart's Gateway, HTTPRoute, ReferenceGrant, GCPBackendPolicy and HealthCheckPolicy are custom resources. Google's reference names no Gateway kinds, so they are assumed to be authorized as `thirdPartyObjects`; the mapping was not confirmed. |
| `compute.subnetworks.use` | `google_container_cluster` (dedicated network) | GKE docs name Compute Network User on the host project for Shared VPC; whether creating a cluster on a same-project custom subnetwork checks this permission is not stated. |
| `storage.objects.*` on the state bucket | Terraform GCS backend | Not stated as a permission list by Google. |

## The custom deployer role (optional)

[`deploy/iam/aiplex-deployer-role.yaml`](../deploy/iam/aiplex-deployer-role.yaml)
holds every project-level permission in the table and nothing else. It is
generated (`aiplex platform preflight --print-role` prints the same file) and a
test fails when it is stale.

```bash
gcloud iam roles create aiplexDeployer --project PROJECT --file deploy/iam/aiplex-deployer-role.yaml
gcloud projects add-iam-policy-binding PROJECT --member=user:YOU \
  --role=projects/PROJECT/roles/aiplexDeployer --condition=None
```

Workforce pools are organization resources, so their permissions are not in
the project role; grant `roles/iam.workforcePoolAdmin` on the organization when
`organization_id` is set.

Trade-offs:

- **It needs maintenance.** When the Terraform gains a resource, the table and
  the file change, and every project's role must be updated
  (`gcloud iam roles update aiplexDeployer --project PROJECT --file ...`).
  Predefined roles follow Google's changes automatically.
- **Whoever can edit the role can widen it.** Anyone with
  `iam.roles.update` in the project can add permissions to `aiplexDeployer`.
  Keep `roles/iam.roleAdmin` away from people who should not decide what the
  deployer may do.
- **Some permissions may not be allowed in custom roles.** `gcloud` reports them
  when you create the role; this has not been tried.
- The deployer can still grant roles (`resourcemanager.projects.setIamPolicy`
  is needed for the runtime bindings), so the deployer role is privileged in
  either form. Run applies from a pipeline identity, not a person's account,
  where you can.

## What the running platform is granted

| Identity | Before | Now |
| --- | --- | --- |
| `aiplex-api` service account, secret payloads | `roles/secretmanager.secretAccessor` on the project (every secret) | `roles/secretmanager.secretAccessor` with the condition `resource.name.startsWith("projects/PROJECT_NUMBER/secrets/aiplex-")` (Terraform variable `api_secret_prefix`) |
| `aiplex-api` service account, secret writes and metadata | nothing, so writes failed | custom role `aiplexApiSecrets` (`secretmanager.secrets.create`, `secretmanager.secrets.get`, `secretmanager.versions.add`, `secretmanager.versions.destroy`, `secretmanager.versions.get`); condition: the same prefix, or a check on the project resource itself (see below) |
| `aiplex-api` service account, Firestore | `roles/datastore.user` on the project | `roles/datastore.user` with the condition `resource.name == "projects/PROJECT_ID/databases/(default)"` (variable `restrict_firestore_to_database`, default true) |
| `aiplex-api` Kubernetes service account | no RBAC | Role and RoleBinding `aiplex-api-deployer` in `aiplex-system`, `mcplex`, `a2aplex`, `llmplex` and `skillsplex` (Helm `api.rbac`): create, patch and delete (server-side apply and cleanup; no reads) on exactly the kinds `internal/deploy` renders. The API calls the Kubernetes API itself (a small built-in client, no `kubectl`); it finds each kind's resource name through API discovery, which every authenticated subject can read. No ClusterRole; every object is namespaced. |
| `aiplex-alloydb-proxy` (new) | the proxy ran as `aiplex-api`, which had no AlloyDB access | own Kubernetes and Google service accounts with `roles/alloydb.client` and `roles/serviceusage.serviceUsageConsumer` on the project, the roles Google's Auth Proxy guide lists |
| `aiplex-otel-collector` (new) | the chart's collector ran as `aiplex-api` | own Kubernetes and Google service accounts (`otel_collector = true`) with `roles/cloudtrace.agent` and `roles/monitoring.metricWriter` on the project, the only level these roles support. The collector's exports and its settings are in [observability](observability.md#turn-it-on-in-gke-helm) |
| `aiplex-firestore-export` service account | `roles/datastore.importExportAdmin` on the project; `roles/storage.admin` on the backup bucket | custom role `aiplexFirestoreExporter` (`datastore.databases.export`, `datastore.databases.getMetadata`, `datastore.operations.get`; no import); `roles/storage.legacyBucketWriter` on the backup bucket (bucket get, object create, delete, list) |
| Cloud Build service account | `roles/containeranalysis.notes.attacher` on the project | the same role on the attestor's note only |
| `aiplex-external-agent` service account | `roles/iam.serviceAccountTokenCreator` on itself, plus IAP access | no token creator: federated AWS and Azure principals get access and ID tokens through `roles/iam.workloadIdentityUser`, and nothing in AIPlex signs blobs or JWTs with it |
| `aiplex-external-agent` and workforce groups | `roles/iap.httpsResourceAccessor` on the project | unchanged: the Terraform defines no IAP-protected backend service to bind on. The role holds one permission (`iap.webServiceVersions.accessViaIAP`). |

Pods: the API, OPA, console and collector run as non-root with a read-only
root filesystem, all capabilities dropped and no privilege escalation. Only the
API mounts a Kubernetes service account token (its deploy engine uses it).

A test (`TestDeployGrantsNoBroadRoles`) fails the build when anything under
`deploy/` grants `roles/owner` or `roles/editor`, a project-level
`roles/*.admin` / `roles/*Admin` that is not on an explicit allowlist (empty
today), `secretAccessor` at project level without a condition, `cluster-admin`,
or Kubernetes RBAC with a `*` verb, resource or API group.
`TestHelmAPIRoleMatchesDeployEngine` fails when the API's Role and the kinds
`internal/deploy` renders differ.

### Secrets the API reads and writes

Every secret the API reads or writes is named by the API with the `aiplex-`
prefix: tool secret references become `aiplex-tool-<tenant hash>-<ref>`,
sealed tool sessions `aiplex-tool-session-<hash>`, and OAuth client
credentials `aiplex-oauth-<hash>`. You still create tool secrets under the
tenant secret namespace that `aiplex tools auth-types` prints ("Secret
namespace"). A test checks that the code's prefix and the Terraform default
agree.

LLM route provider registrations (`secret_ref` on a provider) name a secret the
operator chose. With Secret Manager configured, the API refuses a reference
that does not start with `aiplex-`, with an error that names the rule, and
reports a permission denial on the existence check the same way. Name those
secrets `aiplex-...`.

How the write condition works. Google documents resource-name conditions for
secrets and secret versions, but not whether `secretmanager.secrets.create` is
checked on the project (the parent) or on the new secret's name. The condition
admits both cases: secrets and versions must carry the prefix, and a check made
on the project resource itself (`resource.type ==
"cloudresourcemanager.googleapis.com/Project"`) is allowed. If creation is
checked on the project, the API can create a secret with any name, but it can
never read, add versions to, destroy or read metadata of a secret outside the
prefix. This follows Google's resource-type-scoped condition pattern
(https://docs.cloud.google.com/iam/docs/configuring-resource-based-access) and
has not been validated live.

The enforcement is in IAM. If you change `api_secret_prefix`, the code still
names its secrets `aiplex-...`, so reads and writes fail.

### Delegated OAuth session storage

The API stores the session of each tenant, principal and profile in a secret
named `aiplex-oauth-session-<sha256>`. To select a single storage location and a
[customer-managed encryption key (CMEK)](https://docs.cloud.google.com/secret-manager/docs/cmek),
set these API environment variables on every replica. In Helm, use `api.env`.

```yaml
api:
  env:
    AIPLEX_OAUTH_SESSION_LOCATION: asia-south1
    AIPLEX_OAUTH_SESSION_KMS_KEY: projects/key-project/locations/asia-south1/keyRings/apps/cryptoKeys/sessions
```

| Location | KMS CryptoKey | New delegated session secrets |
| --- | --- | --- |
| Unset | Unset | Automatic replication with Google-managed encryption |
| Unset | Global | Automatic replication with CMEK |
| Region | Unset | One user-managed replica in the region with Google-managed encryption |
| Region | Same region | One user-managed replica in the region with CMEK |

These settings control storage on Secret Manager's global API. The API
endpoint and tool, client-registration and model secrets stay unchanged.
Grant `roles/cloudkms.cryptoKeyEncrypterDecrypter` on the key to the
Secret Manager service agent of the **secret project**
(`service-PROJECT_NUMBER@gcp-sa-secretmanager.iam.gserviceaccount.com`).
Use the full CryptoKey resource name, without a key version. Check the
project and key coordinates against the values Secret Manager reports.
The API checks their exact spelling. When they differ, for example because the
setting has the project number instead of the project ID, every sign-in answers
`409 OAUTH_SESSION_STORAGE_POLICY_MISMATCH`. The log event
`oauth_session_policy_mismatch` then has the setting in `expected_storage` and
the value of Secret Manager in `actual_storage`. Correct the setting. Deleting
the secret does not help.

With either setting present, the API requires Secret Manager at startup. The
replication policy of a secret cannot change after it is created, and a secret
version keeps its location and key for life. The API therefore checks each
version once:

- When it writes, it checks the policy of the secret before and the location
  and key that Secret Manager reports for the new version after. A version in
  the wrong place is destroyed and never used.
- A version that 2.2.0 wrote is checked when it is first used, with one
  metadata request.

The result is kept in the [session record](identityplex.md#session-record), for
all replicas and across restarts. Reading a session needs no metadata request.
Only when Secret Manager refuses the payload, a replica asks why: a destroyed
version and a disabled key give the same answer. It asks at most every 30
seconds for each session, also when nobody answers.

When a session has moved to another secret, each replica that starts later reads
the old one once. 2.2.0 knows no other secret and may have used it during a
[rollback](compatibility.md#delegated-oauth-sessions). If a deletion marker is
there, one replica asks for its age.

**Changing the location or key.** Sessions that are stored elsewhere stop
working at once. Their users get `401 DELEGATED_OAUTH_REQUIRED` with
`details.reason = "session_storage_policy_mismatch"` and `authorize_path`, and
the API logs `oauth_session_policy_mismatch` with the secret and both storages.
Signing in again repairs the session: when the old secret cannot hold the new
version, the session moves to another secret, and the old versions are
destroyed. Until a user signs in again or signs out nothing is destroyed, so a
setting changed by mistake can be changed back. Keep old key versions enabled
until the users have signed in again or signed out: a sign-out reads the grant,
so that the provider can revoke it.

The empty old secret stays, because the API has no permission to delete secrets.
An administrator can delete it. That is necessary when Secret Manager cannot
read or destroy the old version any more, for example because the location is
gone. Until then the next refresh of the moved session is refused with
`session_cleanup_pending`, and replicas that start later answer `503` with
`session_storage_unavailable`.

This command lists the session secrets that are stored elsewhere, also those
whose users have not signed in again yet. Put the configured location in place
of `asia-south1`, or the key if that has changed:

```sh
gcloud secrets list --project example-project \
    --filter='name:aiplex-oauth-session-' \
    --format='value(name.basename(),replication)' | grep -v 'asia-south1'
```

Verify a new session and a refresh in staging before rolling out. Tests use a
local gRPC service; validate IAM, key access, replica placement and
availability against the target project.

### Version cleanup and offboarding

For native [business sign-in and mandatory egress](egress-identity.md), AIPlex
requires no stored delegated grant. For delegated OAuth, plan for one current
version per session, including sign-out markers. A session whose [sign-out is
not finished](identityplex.md#finish-a-sign-out) has two, the grant and the
marker. A refresh that changes only the access token, its lifetime or the ID
token stays in [the memory of the replica](identityplex.md#access-tokens) and
writes no version. A new consent, a changed `refresh_token` or scope and a
sign-out do. No historical versions disappear automatically on upgrade.

After each write AIPlex destroys the versions that the new one replaced, by
their exact
[version number](https://docs.cloud.google.com/secret-manager/docs/reference/rest/v1/projects.secrets.versions).
A failed write never starts cleanup. If an old version cannot be destroyed, the
new one stays in use and the
[session record](identityplex.md#session-record) remembers the old one. The
next refresh destroys it first, or fails before the provider can rotate the
grant again. After such a failure a replica tries again only once a second for
all its sessions together, because a refused request counts against the write
quota as well. A sign-in succeeds anyway. A sign-out takes effect and reports the
failure; repeating it tries again. Alert on `oauth_session_cleanup_failed`.

A version that no record names can belong to a sign-in that is about to record
it. No call uses it until 30 seconds after that sign-in began, and AIPlex leaves
it alone for 30 seconds after the next write. The first refresh or sign-in after
that destroys it, a sign-out at once if no sign-in is running. This reaches back
16 versions, or one at the first sign-in of a user and when a call found the
newest version before it was recorded. If more writes in a row were not
recorded, the rest stays until
[`reconcile-sessions`](#reconcile-older-delegated-sessions) removes it. After a
change of location or key, a sign-in that fails can leave its version in a
secret that the record does not name yet. It stays until the user signs in
again.

**Budget for both API quotas and storage.** A call that finds its token in
memory makes no Secret Manager request. Otherwise it makes one access request,
and a second one for the client secret when it has to ask the provider for a new
token. A refresh that has to be stored makes two write requests. A refused grant
and the new sign-in make three together, so 600 writes a minute are enough for
200 users who sign in again in the same minute. Metadata requests have a much
smaller quota per minute and project than access requests. With a location or key
policy the API makes one for each new version, and one per session when a version
of 2.2.0 is first used or a location or key is first set. Compare sustained demand
with the project's separate
[metadata, access and write quotas](https://docs.cloud.google.com/secret-manager/quotas).
While Secret Manager throttles or is unavailable, a replica repeats up to 64
requests at a time, each for up to 8 seconds. Any other request fails at once, so
that calls which need no secret keep their
[places](high-availability.md#load-shedding) on the replica.
Include the operator job and spread enrollment and refresh peaks.
[Enabled and disabled versions](https://cloud.google.com/secret-manager/pricing)
accrue storage charges per location. A scheduled destruction remains billable
until it finishes. A high version number alone says nothing about this cost.

#### Reconcile older delegated sessions

Upgrade all writers. Check the API's version metadata and destroy permissions
in staging. Existing versions keep their states on upgrade. Old releases,
inactive sessions, interrupted commits, lost answers to repeated writes and
overlapping writes can leave extra versions beyond the immediate predecessor.
Use one operator per project with Application Default Credentials. Keep list
permissions off the API.

| Task | Operator permissions |
| --- | --- |
| Audit | `secretmanager.secrets.list` on the project and `secretmanager.versions.list` and `secretmanager.versions.get` on the delegated session namespace |
| Apply | Audit permissions plus `secretmanager.versions.destroy` on that same namespace |

Reserve `aiplex-oauth-session-` followed by 64 lowercase hexadecimal digits
exclusively for this session store. The command covers **every tenant** in
the specified project and treats matching names as owned. Confirm ownership
before granting write access. Keep shared client registrations, pinned
versions and unrelated workloads outside this namespace. The operator
requires no payload access. Counts contain no names, token data or identities.

```sh
aiplex identity reconcile-sessions --project example-project -o json
```

Run audit first. Compare two settled reports. Check `complete` and `failed`
before using totals. `active` includes `pending`. Each healthy session has
one current version, including a sign-out marker. Investigate excess beyond
pending destruction. `empty` counts secrets without a live version. A session
leaves one behind when it moves after a change of location or key; an
administrator can delete it. A pass with an inconsistent history,
scheduled destruction overdue by more than the one-hour grace or any failed
operation exits nonzero. An incomplete pass can have made progress on other
sessions.

`failures` splits `failed` by kind. `list` and `read` mean a Secret Manager
request failed; check permissions and quotas. `ambiguous` means the metadata
was readable but did not prove one safe history; follow the steps for
ambiguous histories below. `unexpected_name` counts replies that named
another secret, project or an unparseable version. `destroy` counts destroy
requests that failed or were not confirmed. `other` covers the rest, such as
the request budget running past the deadline. A failure that stops the whole
pass, such as a failed project listing, appears only in the error. The error
names the kind and, for a failed request, its gRPC code. It never includes
provider messages, secret names or values.

After review, request at most 25 irreversible retirement attempts across
the project. Re-audit after [propagation](https://docs.cloud.google.com/secret-manager/docs/reference/consistency).

```sh
aiplex identity reconcile-sessions --project example-project --apply --max-destroy 25 -o json
```

Each pass reads all pages for a session before changing it. It protects
the newest listed version and requires an enabled head that agrees with
`latest` before cleanup. Only older numeric versions with a visible successor
at least one hour old qualify. Each request includes the observed version
ETag. Scheduled versions are left alone. The attempt limit includes failures
and lost responses. Rerunning starts from current metadata. `eligible` is the
pre-write count. `skipped` includes recent replacements and, in apply mode,
work beyond the cap. `destroyed` and `scheduled` count confirmed changes.

The command cannot read the [session record](identityplex.md#session-record).
It takes the newest version for the session, which is wrong in two cases:

- **A replica stopped between the secret write and the record write** of a
  sign-in or a refresh. The newest version is then one that no record names. The
  user's next sign-in, sign-out or stored refresh removes it. This command
  protects it, and an applied pass an hour later destroys the version in use.
  AIPlex goes on with the newest version if it holds the later session.
  Otherwise the user has to sign in again.
- **A sign-out is [not finished](identityplex.md#finish-a-sign-out).** The
  newest version is the deletion marker, and the grant counts as replaced. An
  applied pass destroys it once the marker is an hour old. AIPlex can no longer
  revoke it then. A secret outside the configured location or key gets no
  marker. This command protects the grant there.

The CLI paces page fetches, checks and writes at four per second before SDK
retries. That rate was chosen without a recorded measurement against Secret
Manager quotas or latency. Schedule [an optional audit](kubernetes.md#schedule-a-delegated-session-audit-on-gke)
outside traffic peaks. Stop the job and revoke its destroy permission to
return to read-only operation. Restoring older binaries cannot restore
destroyed data or remove expiration times set on new tool secrets.

For ambiguous histories, pause writers across replicas. Compare settled
metadata with the last confirmed commit. Preserve current versions and
tombstones. Do not retire anything until the discrepancy is resolved.
For offboarding, stop sign-ins and dispatch, revoke the upstream grant and
remove identity provider access. An authorized operator can then retire
the whole [session secret of the user](#secret-of-a-user) under the retention
policy. Deleting a local secret alone cannot invalidate an upstream grant.

Secret Manager has no compare-and-swap for appends. The revision check of the
session record decides which of two competing writes counts, and the version of
the other one is destroyed. 2.2.0 replicas do not take part in the revision
check, so check revocation and concurrent refresh while both versions run.

#### Secret of a user

The name of a session secret is a digest and shows no user. These lines print
it for one user and one OAuth profile. `PRINCIPAL` is the `principal_id` that
the audit log has for the user:

```sh
digest() { printf '%s' "$1" | sha256sum | cut -d' ' -f1; }
key=$(digest "[\"$TENANT\",\"$PRINCIPAL\",\"$PROFILE\"]")
echo "aiplex-oauth-session-$(digest "[\"$TENANT\",\"$key\"]")"
echo "aiplex-oauth-session-$(digest "[\"$TENANT\",\"$key\",\"$STORAGE\"]")"
```

The last line is for a session that has moved to
[another location or key](#delegated-oauth-session-storage). `STORAGE` is then
the `expected_storage` of the log event `oauth_session_policy_mismatch`. For the
tenant `acme`, the principal `https://idp.example.com|00u1abcd`, the profile
`google-ws` and the storage `user_managed(europe-west1:google-managed)` they
print:

```text
aiplex-oauth-session-e9924ab3af546ba7e5664c65dd39ebe2b25c689b907717826b6f964c99a69edd
aiplex-oauth-session-5e747e4881ded4bfae3af3d96d70445d8d3889235e4350895d2f86efe21422b6
```

### Known limits

- **Egress is not restricted.** The "Google APIs" egress rule allows that
  traffic, but nothing denies the rest (VPC firewalls allow egress by default).
  No deny-all egress rule is added because the API must reach
  operator-chosen model providers, MCP servers, agents and identity providers
  on the internet. Restricting egress means a deny rule plus allow rules, or a
  proxy, for your providers.
- **Existing clusters stay on the default network.** `cluster_network`
  defaults to `"default"`, so a deployment created before it existed keeps
  running outside `aiplex-network` and the firewall rules do not apply to it.
  Moving it replaces the cluster (see "Moving an existing cluster to the
  dedicated network" below). New installs from `aiplex init` use the dedicated
  network.
- **The firewall rule for health checks (`aiplex-allow-health-checks`) is
  inert.** It targets the network tag `gke-aiplex`, which GKE never assigns:
  GKE names node tags itself (`gke-CLUSTER-HASH-node`), and the cluster is
  Autopilot, where node tags cannot be set, so Terraform cannot target them. The
  rule matches no node and changes nothing. It is kept because the health
  checks do not rely on it: for a cluster in the project that owns the network,
  GKE creates and maintains the firewall rules that admit Google's health check
  probers (`35.191.0.0/16`, `130.211.0.0/22`). Google documents manual rules,
  with the node tag as the target, only for when automatic firewall rule
  creation is disabled or restricted, such as a Shared VPC service project
  ([Deploying Gateways](https://cloud.google.com/kubernetes-engine/docs/how-to/deploying-gateways),
  [container-native load balancing](https://cloud.google.com/kubernetes-engine/docs/how-to/container-native-load-balancing),
  [probe ranges](https://cloud.google.com/load-balancing/docs/health-check-concepts#ip-ranges)).
  In that case, set the real node tag as the rule's `target_tags` (or drop
  `target_tags` to cover every instance in the network). This comes from Google's
  documentation; it has not been tested against a live cluster, so check on the
  first dedicated-network install that the Gateway's backends report healthy.
- **Nothing here has been applied to a live project or cluster.** The Gateway,
  Cloud Armor attachment and health check follow Google's Gateway
  documentation but are only rendered (`helm template`); Terraform is parsed,
  not planned or applied.
- **Direct Workload Identity Federation.** The API still uses a Google service
  account with `roles/iam.workloadIdentityUser` rather than federated
  principals, because it mints Google ID tokens for `gcp-adc` identity profiles
  and that path has not been validated with federated tokens.

### Moving an existing cluster to the dedicated network

A GKE cluster's network is fixed at creation. Changing `cluster_network` from
`"default"` to `"aiplex"` on a deployed cluster makes Terraform replace the
cluster: every workload, the in-cluster state and the load balancer
attachments are deleted and recreated, and `deletion_protection = true` stops
the apply until you turn it off. The data in AlloyDB and Firestore is outside
the cluster, but expect downtime and plan it like a migration: create the new
cluster beside the old one (a second Terraform workspace with a different
cluster name), install the chart, move traffic, then remove the old one. Do not
set `cluster_network = "aiplex"` on a live deployment as a routine change.

## Upgrading an existing deployment

Run `terraform plan` (or `aiplex platform apply` without `--yes`) and read the
changes before approving. None of this has been run against a live project.

1. **Secrets.** The API's `secretAccessor` binding is replaced by one
   conditioned on the `aiplex-` prefix (created before the old one is removed),
   and a conditioned `aiplexApiSecrets` role is added for writes. The code only
   uses `aiplex-` secrets, so nothing it reads today breaks; it loses access to
   every other secret, including the AlloyDB password and the Hydra and Kratos
   secrets. LLM route providers whose `secret_ref` does not start with
   `aiplex-` are refused when saved: recreate those secrets under an `aiplex-`
   name.
2. **Firestore.** The API's `datastore.user` binding gets a database-name
   condition. If the API loses Firestore access, set
   `restrict_firestore_to_database = false` and apply again.
3. **Backups.** The export service account loses `datastore.databases.import`
   and bucket administration. Check that the next export (Cloud Scheduler job
   `aiplex-firestore-daily-export`) succeeds; if it fails on storage, grant
   `roles/storage.objectAdmin` on the backup bucket to
   `aiplex-firestore-export`.
4. **Cloud Armor.** The throttle rule counts per client IP; before, all clients
   shared one 500 requests per minute budget.
5. **DNS and certificate.** The certificate validation record carries the
   zone's `count` (a `moved` block keeps it in place). The second, wildcard DNS
   authorization and its record are removed, because one authorization covers
   the domain and its wildcard. Changing the certificate's
   `dns_authorizations` can make Terraform replace the certificate; TLS can be
   unavailable until the new one is `ACTIVE`.
6. **Apply refuses on a failed preflight.** `--skip-preflight` overrides it
   with a warning.
7. **Namespace.** Terraform now creates `aiplex-system` with Helm adoption
   metadata. If the namespace already exists, import it first
   (`terraform import kubernetes_namespace.aiplex_system aiplex-system`) and
   make sure it has the label `app.kubernetes.io/managed-by=Helm` and the
   annotations `meta.helm.sh/release-name=aiplex` and
   `meta.helm.sh/release-namespace=aiplex-system`.
8. **Terraform state bucket.** The fixed-name `aiplex-terraform-state` bucket is
   dropped from Terraform state by a `removed` block; the bucket itself is not
   deleted. The CLI keeps state in `PROJECT_ID-aiplex-tfstate` and now turns on
   versioning there. Delete the old bucket by hand once you have checked it
   holds nothing you need. `removed` blocks need Terraform 1.7, already the
   minimum.
9. **AlloyDB proxy identity.** The proxy moves to the new
   `aiplex-alloydb-proxy` service accounts; its pods restart.
10. **Collector identity.** The chart's collector moves to the `otel-collector`
    service account. Apply Terraform (`otel_collector = true`) before or with
    the Helm upgrade, or exports fail until the Google service account exists.
    If you run your own collector (`otel.collector: false`), set
    `otel_collector = false`. The Helm settings are in
    [observability](observability.md#turn-it-on-in-gke-helm).
11. **Console image.** The chart runs the console as uid 101 on port 8080 with a
    read-only root filesystem. Rebuild the console image from the new
    `console/Dockerfile` (unprivileged nginx) before upgrading the chart; the
    old `nginx:alpine` image will not start with these settings.
12. **External agent token creator.** The self-grant of
    `roles/iam.serviceAccountTokenCreator` is removed. A client that signed
    JWTs or blobs as `aiplex-external-agent` through the IAM API stops working;
    nothing in AIPlex does that.
13. **Kubernetes RBAC.** The chart adds Roles, RoleBindings and a `skillsplex`
    namespace. Set `api.rbac.create: false` to manage RBAC yourself.
14. **AlloyDB size.** `alloydb_cpu_count` is a declared variable (default
    2). A tfvars written by an older `aiplex init` with 4 or 8 resizes the
    instance on the next apply. `aiplex init` does not write `admin_email`,
    `registry_name` or `hydra_admin_url`, which nothing used; remove them from
    an existing `terraform.tfvars` to silence Terraform's undeclared-variable
    warnings.

15. **API deploys without `kubectl`.** The API now applies and deletes its
    Kubernetes objects through the Kubernetes API with its service account
    (server-side apply, field manager `aiplex-deploy`). The `aiplex-api-deployer`
    Roles lose `get`, `list` and `watch` and keep `create`, `patch` and
    `delete`. Objects an earlier `kubectl` run created keep the field manager
    `kubectl`; the new manager takes over any field the API sets, and fields
    only `kubectl` set are left alone. The distroless API image never contained
    `kubectl`, so in-cluster deploys could not have run before this; if you
    deployed with a custom image that did, nothing needs changing in it.
16. **Gateway in the chart.** `helm upgrade` now creates the Gateway, routes,
    a `ReferenceGrant`, the two `GCPBackendPolicy` objects (Cloud Armor) and a
    `HealthCheckPolicy` for the API. If you applied `deploy/k8s/gateway.yaml`
    by hand before (the file is gone), delete those objects first or let Helm
    adopt them: Helm refuses to take over objects it does not own (label them
    `app.kubernetes.io/managed-by=Helm` with the `meta.helm.sh/release-name`
    and `meta.helm.sh/release-namespace` annotations, or `kubectl delete` and
    let Helm recreate them, which briefly drops the load balancer rules).
    Differences from the old file: the GatewayClass is not applied (GKE
    provides it), the Envoy Gateway `SecurityPolicy` and `BackendTrafficPolicy`
    and the `ExtensionRef` filter on `/mcp/` are off unless
    `gateway.envoyGatewayPolicies: true` (the GKE controller ignores those
    kinds), `a2a-discovery-route` is gone (it matched the same path and backend
    as `a2aplex-route`), and the cross-namespace backends now have the
    `ReferenceGrant` they always needed. Hostnames come from `global.domain`
    (or `gateway.hostnames`) instead of the `DOMAIN` placeholder. Set
    `gateway.enabled: false` on clusters that are not GKE.
17. **External identity providers.** The AWS provider (placeholder account
    `123456789012`) and the Azure provider (placeholder tenant) existed in
    every deployment. They are now created only when `aws_account_id` or
    `azure_agent_tenant_id` is set, so `terraform plan` shows both being
    **destroyed** unless you set the variables (a `moved` block keeps them
    in place when you do). Both bindings of `aiplex-external-agent` go with
    them. Nothing could authenticate through a placeholder provider. If you
    had already pointed the provider at a real account or tenant by editing
    `identity_pool.tf`, put those values in `terraform.tfvars` before applying.
    The values are validated (12-digit account, tenant GUID).
18. **Cluster network.** `cluster_network` defaults to `"default"`; an
    existing deployment's plan shows no change to the cluster. Do not set it
    to `"aiplex"` unless you intend to replace the cluster. Re-running
    `aiplex init` over an existing `terraform.tfvars` keeps its network
    choice (and its AWS and Azure values); only a missing file gets `"aiplex"`.
    A new install also creates a Cloud Router and Cloud NAT and turns on
    Private Google Access on `aiplex-subnet`.
19. **Policy denials.** The authz sidecar's denial reports now go to
    `POST /internal/policy-denials`, guarded by a shared secret you create
    (`denialIngest.tokenSecret`); the route answers 503 until it exists. A
    Firestore TTL on `policy_denials.expires_at` (30 days) is added by
    Terraform; existing denial documents have no `expires_at` and are not
    expired. The dashboard's `policy_denials_24h` now counts the last 24 hours
    (it counted every denial ever stored). See
    [policy denials](policy-denials.md).
20. **Permissions.** `internal/gcpsetup` adds the `dedicated-network` and
    `external-agent-federation` features and `container.thirdPartyObjects.*`
    to the Helm step. Regenerate and update the custom role if you use it
    (`aiplex platform preflight --print-role`, then `gcloud iam roles update`).

## Limits

- Not run against a live Google Cloud project. `helm lint` and `helm template`
  are run on the chart; Terraform files are parsed with an HCL parser and
  checked for undeclared variables, but `terraform validate` and `plan` are
  not part of the repository's checks.
- The preflight checks permissions, enabled APIs and billing. It does not
  check quotas, organization policies, deny policies, VPC Service Controls,
  or that names (buckets, domains) are free.
- Role contents change over time. The narrowest-role suggestions and the
  custom role reflect Google's reference as of 2026-11-10.
