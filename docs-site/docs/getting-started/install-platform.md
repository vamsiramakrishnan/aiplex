---
title: Deploy to Google Cloud
description: Install the AIPlex platform onto Cloud Run or GKE with Terraform, Helm, and aiplex platform apply.
---

<div class="guide-meta">
  <span class="guide-meta__item"><strong>Target</strong> Cloud Run or GKE</span>
  <span class="guide-meta__item"><strong>Prerequisites</strong> <code>gcloud</code>, <code>terraform</code>, <code>helm</code>, <code>kubectl</code></span>
</div>

Deploy the managed AIPlex platform to Google Cloud using `aiplex platform preflight` and `aiplex platform apply`. If you only want a quick local environment without GCP, use the [5-minute quickstart](./local-development.mdx) instead.

## Step 1: Install the `aiplex` CLI

Install via [Homebrew](./index.mdx) (`brew install vamsiramakrishnan/tap/aiplex`), the release install script, or build from source:

```bash
git clone https://github.com/vamsiramakrishnan/aiplex.git
cd aiplex
make console && make build
export PATH="$PWD/bin:$PATH"
```

## Step 2: Check prerequisites in your GCP project

`aiplex init` checks the local tools, writes `terraform.tfvars` and a CLI context for your project, and names the next command. `aiplex platform preflight` checks APIs, billing and IAM permissions before anything is created:

```bash
aiplex init --project <your-gcp-project> --region <region>
aiplex platform preflight
```

See [Google Cloud permissions](../library/gcp-permissions.md) if any IAM check reports a missing role.

## Step 3: Apply the platform

Provision infrastructure and install AIPlex:

```bash
aiplex platform apply
```

For day-two upgrades and health checks:

- `aiplex platform status` — verify deployed services and endpoints
- `aiplex doctor` — validate database, secret store, and identity connectivity
- `aiplex upgrade` — alias for `aiplex platform apply`

## Next steps after deployment

1. Configure your deployment's domain, storage, and SSO providers in [Environment & storage](../operations/configuration.md) and [Sign in with SSO & agent identity](../guides/identity.mdx).
2. Review [Production readiness checklist](../library/production-qualification.md) before enabling hard budget limits.
3. Point your team's CLI contexts at the deployed URL:

```bash
aiplex config set-context prod --url https://aiplex.example.com
aiplex login --context prod
```
