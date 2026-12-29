---
name: aiplex-gcp-setup
description: Walk the user through deploying AIPlex on Google Cloud with aiplex init and aiplex platform, then through the administrator setup that follows (setup checks, model prices synced from the billing account, the quota file, reconciliation with the billing export, the MDM bundle and the egress bridge). Use when the user wants to host their own AIPlex on a GCP project or finish setting one up.
---

# Set up AIPlex on Google Cloud

This deploys real infrastructure and costs money. Explain each step before running it, and never run `aiplex platform apply` or `aiplex platform destroy` without the user's explicit yes in this conversation.

## 1. Prerequisites

Ask for the GCP project ID and region. Check that `gcloud`, `terraform`, `helm` and `kubectl` are installed and that `gcloud auth list` shows the right account. `aiplex init` validates these and says what is missing.

## 2. Validate without writing anything

```bash
aiplex init --project my-project --region us-central1 --dry-run
```

Read the output with the user: account, project, billing, enabled APIs, and the permission check. `aiplex init` reports which permissions the Terraform needs and the account lacks; it does not require Owner or Editor. Say what it reports rather than skipping it.

## 3. Generate the configuration

```bash
aiplex init --project my-project --region us-central1
```

This writes the Terraform variables and a CLI context. It prints the exact next command.

## 4. Check permissions before applying

```bash
aiplex platform preflight
```

`aiplex platform preflight` checks every required GCP permission before Terraform runs and names the narrowest role that grants each missing permission. Fix any gaps before applying.

## 5. Deploy, with the user's approval

```bash
aiplex platform apply
```

Then check it:

```bash
aiplex platform status
aiplex health
aiplex whoami
```

## 6. Find and fix setup mistakes

The rest of this skill needs the admin role in the tenant (`aiplex whoami --server` shows the roles). Every step below that reads is safe to run; every step that writes needs the user's yes first.

```bash
aiplex doctor --setup
```

It lists the mistakes that otherwise fail silently: role bindings that match nobody, operations without a quota binding, budgets QuotaPlex cannot enforce or that match no call, models without a price, missing identity sources. Each finding names the command that fixes it. The command exits non-zero while any finding is an error. With the `aiplex` MCP tools, `setup_checks` returns the same report.

Go through the findings one at a time: read the fix with the user, run it only when they agree (it changes AIPlex), then run `aiplex doctor --setup` again. A model without a price has unknown cost, not zero cost; the next step fixes most of those.

## 7. Sync model prices from the billing account

AIPlex prices calls only from saved model prices. `aiplex usage prices sync` reads what the Google Cloud billing account pays (contract prices where it has them) and turns accepted SKU mappings into prices. It runs on the user's machine with Application Default Credentials, which need read access to the billing account's prices (a billing account viewer role is the usual grant).

```bash
# Plan only: reads SKUs and prices, writes nothing to AIPlex.
aiplex usage prices sync --billing-account 012345-6789AB-CDEF01 --mapping prices-mapping.yaml

# Ask a model, through one of your access points, to propose entries for unmapped SKUs.
aiplex usage prices sync --billing-account 012345-6789AB-CDEF01 --mapping prices-mapping.yaml --draft-with <access-point>/<model>
```

Drafts are written to the mapping file as `status: proposed` and are never applied. Review each proposed entry with the user (SKU text, model, meter); change the right ones to `status: accepted`, or name them with `--accept <sku-id>`. Run the plan again and read it: new, changed and unchanged prices, and the models left unpriced with the reason. Then, with the user's yes:

```bash
aiplex usage prices sync --billing-account 012345-6789AB-CDEF01 --mapping prices-mapping.yaml --apply
```

The Console offers the same flow on the server (Usage, Model prices, Sync from Google Cloud), using the server's own Google identity and a mapping stored in AIPlex, once an operator sets `AIPLEX_BILLING_ACCOUNT` on every replica (reconciliation on the server needs `AIPLEX_BILLING_EXPORT_TABLE` instead; each works without the other). The MCP tools `billing_config` and `price_sync_plan` show whether the server is configured for it and what a sync would write; they never write. A plan made on the server is applied by an administrator in the Console; the `--apply` above applies the local plan instead.

Not validated against a live billing account: the Pricing API is a beta and was tested against a fake server only. Tiered and non-token prices stay unpriced.

## 8. Write the quota file

```bash
aiplex quota deployment-file --out quota.yaml
```

It writes the next policy revision with a request-count binding for every operation of the saved model surfaces, tool connections and agent connections, and price books from the saved model prices (so run it after step 7). Models it cannot price are listed with the reason; their cost stays unknown. Add `--from <current quota file>` to keep its other sections and tenants, and `--concurrency <n>` to cap concurrent calls in a first policy. Nothing is activated: mount the file as `AIPLEX_QUOTA_FILE` on every replica, with `quotaplex` in `AIPLEX_MODULES`, and restart them. The MCP tool `quota_deployment_plan` shows the same plan without writing a file.

## 9. Reconcile with the Cloud Billing export

Once the billing export to BigQuery is on and there is a few days of traffic:

```bash
aiplex usage reconcile --bigquery-table <project>.<dataset>.<table> --since 72h --tolerance 2%
```

It compares AIPlex's cost with the export per UTC day, access point and surface. The identity needs `bigquery.jobs.create` in the job project (`--job-project`, default the table's project) and read access to the export dataset; `--maximum-bytes-billed` caps what the query may bill. Rows with AIPlex records of unknown cost are `unverified`, never counted as zero. Today and yesterday are incomplete (the export lags 24 to 48 hours) and never fail. The MCP tool `billing_reconcile` runs the same comparison on the server when `AIPLEX_BILLING_EXPORT_TABLE` is set there. Tested against fakes of the BigQuery API only, not a live export.

## 10. Hand laptops to MDM

```bash
aiplex mdm bundle --access-point <access-point> --out ./aiplex-mdm
```

It writes the macOS, Windows and Linux payloads plus `README.txt` with the upload steps, checked against the access point. No token, API key or client secret is written; laptops get their credential from `aiplex auth print-token` after the developer signs in. Use `--clients`, `--os` and the `--macos-target`, `--windows-target`, `--linux-target` flags to match the user's MDM. Uploading to the MDM is the user's step; live enrollment has not been validated here.

## 11. The egress bridge

The Helm chart runs the egress bridge by default (`egress.enabled: true`): harnesses that keep their native provider sign-in send model calls through it, and each call is admitted, policy-checked, quota-reserved and settled through the API. It listens on plain HTTP inside the cluster, is not a CONNECT proxy and is published on no Gateway, so direct provider paths must also be blocked in the network. Set `egress.enabled: false` to leave it out. `docs/enforced-egress.md` says what has and has not been validated; the pod has not been run in a live cluster.

## 12. Connect a harness

Hand over to the `aiplex-onboard` skill with the new context and an access point ID.

## Tearing down

`aiplex platform destroy` removes everything. Only run it when the user asks for it by name, and show them what it will remove first.
