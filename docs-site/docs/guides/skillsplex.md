---
title: SkillsPlex
description: Discover deployed skills and inspect reported invocation history.
---

# SkillsPlex

SkillsPlex exposes deployed skills and records reported invocation history. It publishes skill manifests and capabilities, and keeps attributed audit records.

An invocation report does not execute a skill or prove authorization. The record shows what was reported, not what was enforced.

```bash
aiplex skills servers                     # running SkillsPlex servers
aiplex skills invocations --limit 20     # recent invocations (default 100, at most 1000)
aiplex skills record-invocation --help    # record an invocation audit event
```

Each deployed skill instance serves a manifest at `/skills/{instanceId}/.well-known/skills.json`. Through an access point, exposed skills are listed at `GET /ap/{id}/skills`. SkillsPlex must be enabled in `AIPLEX_MODULES` for these routes.

Read [A2A and Skills discovery and reported history](../library/a2a-skills-audit.md) for the coordinates a record carries and the lifecycle.

## In the Console

![The SkillsPlex Invocations tab: recent invocations reported by agents.](/img/console/skillsplex-invocations.webp)

Invocations lists what agents reported, under a note that these are reports, not verified calls.

![The SkillsPlex Servers tab: two skill servers with their bundle and skills.](/img/console/skillsplex-servers.webp)

Servers lists the skill servers deployed through AIPlex. Locally these are recorded instances, not running processes.

More screens are in the [Console tour](./console.md#skillsplex). Screenshots come from a local stack with mock upstreams and seeded example data; see [About these screenshots](./console.md#about-these-screenshots).
