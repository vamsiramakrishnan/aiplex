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
aiplex skills record-invocation --help    # record a reported invocation; does not run the skill
```

Each deployed skill instance serves a manifest at `/skills/{instanceId}/.well-known/skills.json`. Through an access point, exposed skills are listed at `GET /ap/{id}/skills`. SkillsPlex must be enabled in `AIPLEX_MODULES` for these routes.

Read [A2A and Skills discovery and reported history](../library/a2a-skills-audit.md) for the coordinates a record carries and the lifecycle.

## Recording a reported invocation

```bash
aiplex skills record-invocation --agent tutor-agent --instance skills-abc --skill summarize --status failed --error 'upstream timeout'
```

The command stores what was reported and prints the record's ID and status. It does not run the skill, and the record does not prove that the skill ran, succeeded or was authorized. Neither the CLI nor the API checks that the skill, agent or instance exists.

`--status` is `success` or `failed`; the CLI refuses any other value before sending anything (exit 2). If you leave `--status` out, no status is sent and the API records the invocation as `success`, whatever happened. The command still works that way for compatibility and says so on stderr. Pass `--status` so the record holds the reported outcome. `-o json` prints the stored record.

## In the Console

![The SkillsPlex Invocations tab: recent invocations reported by agents.](/img/console/skillsplex-invocations.webp)

Invocations lists what agents reported, under a note that these are reports, not verified calls.

![The SkillsPlex Servers tab: two skill servers with their bundle and skills.](/img/console/skillsplex-servers.webp)

Servers lists the skill servers deployed through AIPlex. Locally these are recorded instances, not running processes.

More screens are in the [Console tour](./console.md#skillsplex). Screenshots come from a local stack with mock upstreams and seeded example data; see [About these screenshots](./console.md#about-these-screenshots).
