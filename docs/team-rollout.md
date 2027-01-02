# Roll out to a team

One link connects a whole team. Each person opens it, runs one command and signs in with the company account. Claude Code and Codex then work through an access point, with every call recorded under that person's name.

This guide is for a deployment that is already running. People who are connected today keep working, and can run the same command.

## What you set up once

You need a deployment with an HTTPS address in `AIPLEX_PUBLIC_URL`, and the `admin` role.

### 1. A company sign-in that lasts

Add your identity provider as a [user identity provider](user-identity-federation.md), with a `login` block:

```json
{
  "id": "company",
  "preset": "okta",
  "inputs": {
    "issuer": "https://example.okta.com/oauth2/default",
    "jwks_url": "https://example.okta.com/oauth2/default/v1/keys",
    "audience": "aiplex"
  },
  "login": {
    "enabled": true,
    "authorization_endpoint": "https://example.okta.com/oauth2/default/v1/authorize",
    "token_endpoint": "https://example.okta.com/oauth2/default/v1/token",
    "client_id": "aiplex",
    "scopes": ["openid", "email", "groups", "offline_access"],
    "token_use": "id_token"
  }
}
```

```bash
aiplex identity user-providers apply -f company.json
```

`offline_access` matters. It asks the provider for a refresh token, so that `aiplex` can renew the sign-in by itself. Without one, people sign in again each time a token runs out, often every hour. Also allow refresh tokens for the client at the provider, and the loopback address `http://127.0.0.1` with any port as a redirect address. Google has no such scope; `aiplex` asks Google in its own way.

`aiplex doctor --setup` reports `SIGN_IN_NOT_RENEWED` for a provider that does not ask.

### 2. An access point for the group

```bash
aiplex access-points create engineering \
  --model claude-sonnet=anthropic:claude-sonnet-5 --model gpt=openai:gpt-5 \
  --allow-groups engineering --group-provider company
```

Claude Code needs a model that answers the Anthropic Messages protocol, and Codex one that answers OpenAI Responses. `aiplex join` leaves a client alone, and says why, if the access point has no model for it.

### 3. One grant for the group

Admission is not a grant. Bind the group to the models, once, rather than granting each person:

```json
{
  "id": "engineering-models",
  "group": "engineering",
  "provider": "https://example.okta.com/oauth2/default",
  "pool_id": "user-federation/TENANT_ID",
  "role": "agent",
  "scopes": ["llm:model:*", "llm:surface:anthropic:*", "llm:surface:openai:*"]
}
```

```bash
aiplex iam role-bindings apply -f engineering-models.json
```

`provider` is the issuer, not the provider's ID. The role `agent` adds no access to the control plane; do not use `deployer` or `admin` here. To give tools as well, add their scopes: see [authorization](authorization.md).

From now on the company directory decides. A person who is added to the group can use the link, with no step in AIPlex.

### 4. The link

```text
https://aiplex.example.com/join/engineering
```

The access point's page in the Console shows it under **Invite people**, and `aiplex connect engineering` prints it. The link holds no secret and grants nothing, so you can post it in a channel or a wiki.

- `https://aiplex.example.com/join` works too. It picks the access point if the person has exactly one, and otherwise lists the links to choose from.
- With several identity providers, name the one to use: `https://aiplex.example.com/join/engineering?provider=company`. Otherwise the command asks.

Try it yourself, with an account that is not an administrator, before you send it.

## What each person does

The link opens a page with two commands: install `aiplex`, then

```bash
aiplex join https://aiplex.example.com/join/engineering
```

The command:

1. opens the browser to sign in;
2. asks the access point, as that person, whether it serves them. If not, it says so and changes nothing;
3. shows the files it will change, asks, backs them up and writes them. Other settings stay.

Then they start `claude` or `codex` as usual. There is no variable to export and no token to copy: both clients run `aiplex` when they need a token, for models and for tools. No token is written to their files. [Harness onboarding](harness-onboarding.md#aiplex-join) has the details.

Running it again is safe. Do so after being added to a group, after installing the other client, or on a machine that was set up by hand with `aiplex connect`.

## Managed laptops

Ship the `aiplex` binary through your software channel, and people need only the second command. Sign-in needs the person and a browser, so run `aiplex join LINK --yes` in the person's session, not as root. It sets up the clients that it detects; `--client claude-code --client codex` sets up both regardless.

To enforce settings that people cannot change, use the [managed profiles](integrations-iap-wif-envoylite-mdm.md#4-enterprise-mdm-fleet-distribution) instead.

## When everybody joins on one morning

AIPlex counts people who have not signed in by their network address, which an office or a load balancer shares. Each replica answers 600 sign-in lookups a minute for one address. Beyond that `aiplex join` tells the person that the deployment is busy, waits as long as the server asks, and tries again, up to ten times. If the server asks for more than ten minutes, it stops and says so. The join page itself is not limited and does not use the database. To shorten the wait, raise `AIPLEX_ADMIN_RATE_LIMIT_RPM`, and set [`TRUSTED_PROXY_HOPS`](authorization.md#rate-limits) so that people behind a load balancer are told apart.

Once signed in, each person has limits of their own.

Starting with one group and adding others to the access point is still the better plan: it shows a wrong grant before thousands of people see it.

## When somebody leaves

Nothing to do in AIPlex. Once the company account is closed, the provider stops renewing the sign-in, and access ends when the last token runs out: as long as the provider makes its tokens last, often an hour. To stop one person at once, deny their principal with an [access policy](access-policies.md).

A change of group takes effect in the same way, with the next token, or within the cache time of a [directory lookup](user-identity-federation.md#the-directory-block).

## Limits

- `aiplex join` sets up Claude Code and Codex. For Gemini CLI, Antigravity and Branchyard use [`aiplex connect`](harness-onboarding.md#aiplex-connect---write).
- On a machine without a browser, `--device` signs in with a code at AIPlex's own sign-in service, not at the company's provider. Without that service, sign in elsewhere.
- An access point that offers only tools is not set up by `aiplex join`.
- On Windows the clients find `aiplex` through `PATH`. That was not tested on a Windows machine.

What was tested: the whole flow runs in `tests/e2e/join_test.go` against the real binaries, with a stand-in for the company's provider, including 24 people at once on one machine, people without access or with access for one of the two clients, and one who leaves. Claude Code 2.1.358 and Codex 0.180.0 answered through the configuration it writes, with mock models. It has not been tested with a live company provider, or at the size of thousands of people.
