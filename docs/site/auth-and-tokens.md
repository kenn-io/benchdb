---
type: Guide
title: Authentication and tokens
description: Manage credentials and endpoint access for users, operators, and CI jobs.
generated: {by: antigravity/gemini-4-neon-high, at: "2027-01-02T11:55:00Z"}
---
# Authentication and tokens

This page explains who can call which BenchDB endpoints and how people and CI
jobs get credentials. It is for operators setting up a server and for anyone
wiring BenchDB into CI. Server environment variables are listed in
[Operations](operations.md).

## Credentials

BenchDB accepts three kinds of credential:

| Credential | How you get it | Belongs to a user |
| --- | --- | --- |
| API token | `benchdb auth login`, the `/account` page, or `benchdb admin tokens create` | Yes |
| Session cookie | Browser sign-in through OIDC | Yes |
| Static operator token | The server's `BENCHDB_API_TOKEN` setting | No |

Clients send API tokens and the static operator token as
`Authorization: Bearer <token>`. The server checks the static operator token
first, then API tokens, then the session cookie.

An API token stops working when it is revoked or its user account is disabled.
Logging out invalidates existing browser sessions for that user on the server,
not just in the browser cookie. If a token or user lookup fails because of a
database error, the server rejects the request.

## What each endpoint requires

| Endpoints | Requirement | Failure |
| --- | --- | --- |
| Reads: results, history, series, benchmarks, machines, repositories, runs, compare, CI reports, saved run reports, artifact downloads, `GET /api/ping` | None | |
| Writes: `POST /api/results`, `PUT` and `DELETE /api/benchmark-results/{id}`, artifact upload and delete, `POST /api/ci/reports/{run_id}`, `POST /api/ci/reports/{run_id}/reevaluate` | Any credential | `401` without one |
| Token management: `/api/tokens` | API token or session cookie | `401` without a credential, `403` for the static operator token |
| Alert rules: `/api/alert-rules` | API token or session cookie | `401` without a credential, `403` for the static operator token |
| `GET /api/users/me` | Session cookie only | `401` |

Token and alert-rule data belong to one user. A request for another user's
token or rule returns `404`, the same as an unknown id.

`BENCHDB_AUTH_DISABLED=true` lets every write through without a credential.
Token management and alert rules still return `403` in that mode, because no
user is attached to the request. Use it only for local development.

## People

People sign in through OIDC. In the browser, sign-in sets a session cookie
that lasts 30 days. The OIDC provider must report a verified email address and
a stable subject (`sub`). When the ID token omits `email` or `email_verified`,
BenchDB fetches those claims from the provider's UserInfo endpoint and verifies
that the UserInfo subject matches the ID token. BenchDB matches user emails
case-insensitively on ASCII letters and binds each OIDC user record to its
`(issuer, sub)` pair so a reassigned email address cannot take over a previous
holder's account, tokens, or alert rules.

When upgrading an older database to case-insensitive email uniqueness,
migration `000033` merges duplicate rows that differ only in ASCII case into
one account (pooling their tokens and alert rules, and keeping the merged
account disabled with its tokens revoked if any duplicate was disabled). If two
duplicates are already bound to different OIDC identities, the migration stops
and prints the conflicting user IDs so an operator can resolve them first. To
check for affected rows before upgrading, run:

```sql
SELECT lower(email COLLATE "C") AS email_key, array_agg(id || ' <' || email || '>' ORDER BY id)
FROM public."user"
GROUP BY 1
HAVING count(*) > 1;
```

To get an API token for the CLI, run:

```bash
benchdb auth login --server "$BENCHDB_SERVER_URL"
```

The CLI starts a listener on `127.0.0.1`, opens the browser, and waits for the
sign-in to finish. The server then redirects the browser to that listener with
a one-time code. The CLI exchanges the code for a new API token and saves the
token in its credentials file. See the [CLI reference](cli-reference.md#credentials) for the
file location.

The one-time code expires after 60 seconds and works once. The server stores
only a hash of it in PostgreSQL. Because the code lives in the database, the
login works when its steps reach different server replicas. The server accepts
only `http://127.0.0.1` and `http://[::1]` as the CLI's redirect address, never
`localhost`.

The `/account` page does the same work in the browser. It shows your identity,
lists your tokens by prefix with their timestamps, creates tokens, revokes
tokens, and logs you out. It shows a new token's plaintext once, right after
creation.

BenchDB has no password login, open registration, or user administration
pages. There is no API to list, edit, or delete other users.

## CI and automation

Give each CI reporter its own API token. Mint one where the server's database
is reachable:

```bash
BENCHDB_DB_URL="$BENCHDB_DB_URL" benchdb admin tokens create \
  --email ci@example.com \
  --user-name "BenchDB CI Reporter" \
  --token-name buildkite
```

The command creates the user if it does not exist. It stores only the token's
SHA-256 hash and its prefix, and prints the plaintext token once as JSON. Save
that value as the CI secret `BENCHDB_TOKEN`.

This works before OIDC is set up. The reporter token still belongs to a user,
so every write has an owner, but the reporter never signs in through a
browser.

Use the token from the environment:

```bash
export BENCHDB_TOKEN=<token>
benchdb results submit "bench-results/*.json" --server "$BENCHDB_SERVER_URL"
```

The CLI reads `--token` first, then `BENCHDB_TOKEN`, then a configured
[credential provider](#credential-providers), then its credentials file. In CI, set `BENCHDB_TOKEN` and leave out `--token` so the token does not
appear in the process list.

Keep the static operator token for break-glass writes. It cannot manage tokens
or alert rules.

## Credential providers

A credential provider is a program on your computer that gives the CLI a
short-lived token. Use one when a company sign-in tool or a gateway in front of
BenchDB issues tokens, so that no long-lived token is stored. The server or
gateway must accept the token as `Authorization: Bearer <token>`; BenchDB itself
accepts only the [credentials above](#credentials).

[`benchdb remote configure`](cli-reference.md#benchdb-remote-configure) sets the
program for the saved server. The CLI runs it directly, without a shell, as your
user and with your environment. It writes one JSON object to the program's
standard input:

```json
{"version":1,"endpoint":"https://bench.example.com/tools/bench"}
```

`endpoint` is the saved URL, and the only server that gets the token. Check that
it is one your program serves. The program writes one JSON object to standard
output and exits with `0`:

```json
{"version":1,"token":"example-token","expires_at":"2030-01-02T15:04:05Z"}
```

- `token` goes without a `Bearer` prefix. Return a fresh token each time the
  program runs, because the server can have refused the one before.
- `expires_at` is an optional RFC 3339 time.
- Unknown or repeated fields, `null`, and anything after the object are errors.

The program has 60 seconds. The request and the response are each at most 16 KiB.
Exit with `2` when the program does not serve the endpoint or its own settings
are wrong, and with `1` for any other failure. The CLI then sends nothing to the
server and exits with its own error code. It discards the program's error output
and never prints its standard output, because either can hold a token.

The CLI keeps a token in memory for one command and does not save it. It asks
for a new one 30 seconds before the token expires, or halfway through a lifetime
of less than a minute. A token without `expires_at` lasts until the command ends
or the server refuses it.

If the server answers `401`, the CLI forgets the token:

- A read is sent again, once, with a new token.
- A write, such as `results submit`, is not sent again and fails. The server may
  have stored it before the `401`, so check before you repeat it. Later results
  in the same command use a new token.

A write is not sent again after `429` (too many requests) either, for the same
reason. A read waits and tries again.

## Managing tokens

List and revoke your own tokens from the CLI:

```bash
benchdb auth token list --server "$BENCHDB_SERVER_URL"
benchdb auth token revoke <token-id> --server "$BENCHDB_SERVER_URL"
```

The API returns a token's plaintext only in the response that creates it.
After that, tokens appear by prefix only. Result submission and CI reports
never print the token.

To end a person's access immediately — revoking all of their API tokens,
invalidating existing sessions, and blocking future sign-ins — run:

```bash
BENCHDB_DB_URL="$BENCHDB_DB_URL" benchdb admin users disable --email former@example.com
```

Use `benchdb admin users enable --email former@example.com` to re-enable the
account later; previously revoked tokens and sessions stay revoked.
