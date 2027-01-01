---
type: Guide
title: Alerting
description: Configure scheduled alert rules and evaluate and deliver their events.
generated: {by: antigravity/gemini-4-neon-high, at: "2027-01-01T14:46:00Z"}
---
# Alerting

This page explains BenchDB's scheduled alerts. It covers alert rules, how
`benchdb admin alerts evaluate` opens and resolves them, and how
`benchdb admin alerts deliver` sends the resulting events. It is for operators
who schedule these jobs and for users who manage rules.

Alerts run the same per-run comparison as `benchdb ci report`, on a schedule
instead of inside a CI job. BenchDB stores the rules, the state of each rule,
and an event each time a rule opens or resolves. For synchronous pull request
checks, use [CI reporting](ci-reporting.md) instead.

## Alert rules

Each rule belongs to one user. You set these fields when you create or update a
rule:

| Field | Required | Default | Rules |
| --- | --- | --- | --- |
| `name` | yes | | Must not be blank. |
| `repository` | yes | | Repository URL. BenchDB normalizes it. |
| `baseline` | no | `fork_point` | `fork_point`, `parent`, or `latest_default`. |
| `threshold` | no | `5` | Pairwise percent-change threshold. Must be greater than zero. |
| `threshold_z` | no | `2` | Lookback z-score threshold. Must be greater than zero. |
| `confirm_runs` | no | `2` | Consecutive scored runs a benchmark must regress in before the rule opens. 1 to 10. |
| `run_reason` | no | none | Only consider results with this run reason. A blank value means no filter by reason; see [Which runs a rule scores](#which-runs-a-rule-scores). |
| `enabled` | no | `true` | The evaluator skips disabled rules. |

BenchDB also returns `id`, `user_id`, `state` (`inactive` or `open`),
`created_at`, `updated_at`, and `last_evaluated_at`. An invalid field returns
`422`.

If an update changes `repository`, `baseline`, `threshold`, `threshold_z`,
`confirm_runs`, or `run_reason`, BenchDB sets the rule back to `inactive` and
clears `last_evaluated_at`. Changing only `name` or `enabled` keeps the state.

Signed-in users can create rules, see their state, delete rules, and view
recent events on the `/account` page.

### Which runs a rule scores

A rule with a `run_reason` scores every run that has it. Without one, the
baseline decides:

- `fork_point` rules score pull request runs. A run on the default branch has no
  fork point, so it is skipped.
- `parent` and `latest_default` rules follow the default branch. They leave out a
  run whose commit is known to be on another branch. A fast pull request that
  lacks a slow commit therefore neither ends its streak nor resolves the rule.

BenchDB decides which branch a commit is on when it first gets a result for it.
If you benchmark a commit in a merge queue and `main` then moves to that same
commit, it stays a branch commit. Set a `run_reason` on such a repository's
rules.

## Rules from a file

Operators can keep one account's rules in a file and sync them on every
scheduled run:

```bash
benchdb admin alerts sync --email alerts@example.com --file rules.json
```

```json
{
  "rules": [
    {
      "name": "lib main",
      "repository": "https://github.com/example/lib",
      "baseline": "parent",
      "run_reason": "commit"
    }
  ]
}
```

Each entry takes the [rule fields](#alert-rules). The command matches rules by
`name`. It creates missing rules, updates changed ones, and deletes the
account's rules that the file does not list. When the account has several rules
with one name, it keeps the oldest and deletes the rest. It creates the account
if it does not exist. Use an account whose rules come only from the file,
because rules added through the API or `/account` page are deleted on the next
sync.

The command checks every entry before it changes anything. An invalid field or
a repeated `name` in the file fails the whole file. Each sync runs in one
transaction that locks the account's rules, so overlapping syncs run one at a
time and a failed sync changes nothing. Updates follow the API's state rule: a
rule changed in an evaluated field returns to `inactive`.

## Alert rule API

| Method and path | Purpose |
| --- | --- |
| `POST /api/alert-rules` | Create a rule. Returns `201`. |
| `GET /api/alert-rules` | List your rules. |
| `GET /api/alert-rules/{id}` | Get one rule. |
| `PUT /api/alert-rules/{id}` | Replace a rule's fields. |
| `DELETE /api/alert-rules/{id}` | Delete a rule. Returns `204`. |
| `GET /api/alert-rules/{id}/events` | List a rule's events. `limit` defaults to `50` and must be 1 to 500. |

These endpoints need an API token or session cookie that belongs to a user.
Without a credential they return `401`. The static operator token gets `403`,
because rules belong to users. An unknown rule id and another user's rule both
return `404`. See [Authentication and tokens](auth-and-tokens.md) for the full
set of checks.

## Evaluation

Schedule evaluation on the server host, using the server's archive directory:

```bash
export BENCHDB_DB_URL="postgres://..."
export BENCHDB_INTENDED_BASE_URL="https://benchdb.example"
export BENCHDB_DATA_DIR="/var/lib/benchdb"

benchdb admin alerts evaluate --format json
```

Evaluation needs the server's archive volume and matching DuckDB extensions,
as well as its database. A job with only database access cannot read archived
history. On Kubernetes, schedule execution inside the server pod:

```bash
kubectl exec deployment/benchdb-deployment -- benchdb admin alerts evaluate --format json
```

On a host, cron can use the server's directory and environment. Initialization
has a 30-second deadline and can proceed during archive export. Each evaluator
process has its own DuckDB budget; account for it alongside the server.

Rules score finalized runs. A run counts once its client finalizes its
report (`POST /api/ci/reports/{run_id}`, see [CI reporting](ci-reporting.md)),
so a rule never scores a run while its results are still arriving. A run that
is never finalized is never scored.

For each enabled rule, the evaluator:

1. Takes a 30-minute lease on the rule, stored on the rule rather than held
   on a database connection, and renews it before each run. If another
   evaluator holds an unexpired lease, the rule counts as `busy` and is left
   to that evaluator. A crashed evaluator's lease expires on its own. Every
   write carries the lease's token, so an evaluator whose lease expired and
   passed to another stops writing.
2. Finds every finalized run the rule has not scored, oldest first, in the
   rule's repository. With a `run_reason`, a run counts when any of its saved
   runs has that reason. A rule starts at its newest finalized run, recorded
   before it scores anything, so it does not replay history. A rule whose
   repository, baseline, thresholds, or run reason changed starts over the same
   way. A pass scores at most 50 runs per rule; the rest wait for the next
   pass. A rule with no new finalized run counts as `no_candidate`.
3. For each run, builds a CI report for that run and its commit, with the
   rule's baseline and thresholds.
4. Leaves out contender rows marked as the start of a distribution change. If
   that leaves no rows, the report status becomes `skipped`.
5. Updates the rule from the report status, then moves on to the next run:

| Report status | Rule is `inactive` | Rule is `open` |
| --- | --- | --- |
| `failure` or `success` | Record an `opened` event and set the rule to `open` once a benchmark is on a streak of `confirm_runs` scored runs. Otherwise no change. | Record a `resolved` event and set the rule to `inactive` once no benchmark is on a streak. Otherwise no change. |
| `skipped` or `action_required` | No change. | No change. |

Each benchmark series keeps its own streak. A streak starts when the series
regresses. It continues while each later run that measures the series is
still worse than the series' recent history: past the lookback threshold,
beyond the practical tolerance, and more than 2% from the history mean, the
same test the Benchmarks page uses. It ends at the first such run that is
not. A run that does not measure the series, such as one from another suite or
machine, leaves its streak as it was.

A streak continues on the series' history, not on each run's own verdict,
because of the `parent` baseline. After a slowdown, the next commit matches its
already slow parent and is not a regression of its own, though the slowdown
persists. For the same reason, an open rule resolves only once every series
on a streak is back inside its history, not at the first run that matches its
parent. A series measured more than once in a run counts once, and continues
its streak when any of its results would.

A rule that was already open when streaks were introduced has none. Before
scoring its next run, BenchDB treats the series its `opened` event lists as
confirmed. It does not rerun that run's verdict, which can change once a
`latest_default` baseline moves. A listed row names its series by its series
link; a row without one, when no public URL is configured, is matched by
benchmark name and machine, and among several series with that name only those
the opening run could analyze count. An event lists only the largest few
regressions, and older events list none; then every series the opening run
could analyze counts. The rule resolves once each of those series is measured
back inside its history.

Two different benchmarks that each regress once in back-to-back runs do not
open a rule, and a one-run blip followed by a run inside the history never
alerts. A run with no usable analysis, or one recorded as `late` or `pending`,
leaves the streaks as they were. With the default of 2, a real regression
alerts one run later than it otherwise would, and the `opened` event lists only
the confirmed benchmarks.

A report is `failure` when at least one row is a lookback regression. That
requires the contender to be outside the history band, at least 3 standard
deviations from its own baseline result, more than 2% away from it, and
larger than the practical tolerance (30 ms by default for timings).
[Regression analysis](regression-analysis.md) explains the rule.

Because every run is scored in order, a regression in one run is not hidden
by a later run in the same pass: a regressed run opens the rule, and a later
clean run resolves it, with an event for each. The rule records each run it
scores, with its finalize time, in the same transaction as the state change,
so a run is scored once. A report can become visible after a newer run was
already scored. Its outcome is out of date, so the evaluator records it as
`late` without changing the rule. A run whose report needs more stored results than
[one request may read](api-and-sdk.md#benchmarks-series-and-history) is recorded
as skipped, because a retry would fail the same way. If building a report fails for another reason, the run stays
unscored and is retried on the next pass. So does a run whose report is
`action_required` only because its commit metadata or ancestry has not
arrived yet (`unknown_parent`, `unknown_fork_point`, `unknown_latest_default`,
`unknown_baseline_candidate`, or `incomplete_ancestry`): it counts as `pending`
until a commit repair or ancestry backfill fills it in. After 24 hours it is recorded as skipped instead. A pass
scores runs it has never tried before retrying pending ones, so pending runs
cannot crowd out newer runs. Once a newer run is scored, a pending run's
outcome is out of date and it is recorded as `late`.

If a rule is disabled, or its repository, baseline, thresholds, or run reason
change while the evaluator runs, the evaluator leaves that rule alone on that
pass.

Each event stores the report status, status reason, repository, run id, commit
SHA, report URL, and a summary. The summary has the report's counts, the commit
subject (`commit_subject`), and up to five regressed benchmarks, largest change
first (`regressed_rows`). Each row has the benchmark `name`, `machine`, `unit`,
the `before` and `after` values, `percent_change`, and an absolute `series_url`
when the report URL is absolute. A row regresses only on its lookback check, so
`before` is the mean of the recent runs it was judged against.

The command prints a summary to stdout. `rules` counts enabled rules and
`evaluated` counts the runs scored. `opened`, `resolved`, `unchanged`, and
`skipped` count those runs' outcomes, and `unconfirmed` counts regressed runs
that did not open a rule because no benchmark had regressed in enough
consecutive runs yet. `late` counts runs recorded without
changing a rule, and `pending` counts runs left unscored until their commit
metadata arrives. `no_candidate` counts rules with no new
finalized run, `busy` counts rules another evaluator was scoring, and `failed`
counts rules that failed. It prints a warning to stderr for each rule that failed, and exits
`1` if any rule failed.

The evaluator uses commit metadata already in the database, so it does not
need `GITHUB_API_TOKEN`. On a server without GitHub credentials, BenchDB orders
default-branch commits by timestamp at evaluation time (without synthesizing
Git parents), so `parent` rules alert on default-branch slowdowns even when
several runs arrive between passes. Prefer `parent` over `latest_default` for
default-branch rules, because `latest_default` compares against the newest
default-branch commit when multiple slow runs arrive before evaluation.
`fork_point` rules follow pull requests and require GitHub credentials (or a
`run_tags.base-sha` tag on each pull request run) to locate the baseline
commit. `BENCHDB_INTENDED_BASE_URL` is optional. Set it in deployed
environments so report URLs are absolute. GitHub Checks and Slack messages
include a report link only when the URL is absolute.

Test cadence or rule-count changes against a production clone first.

## Delivery

`benchdb admin alerts deliver` sends stored alert events to one channel and
target per run. Run it after evaluation:

```bash
export BENCHDB_DB_URL="postgres://..."
export BENCHDB_ALERT_WEBHOOK_URL="https://hooks.example/benchdb"

benchdb admin alerts deliver --format json
```

Each run does the following for its channel and target:

1. Creates a pending delivery row for each event that has none yet, up to
   `--limit`, in one transaction. BenchDB saves how far each target has queued,
   so a run reads only newer events. A new target starts at the first stored
   event.
2. Claims due rows one at a time with `FOR UPDATE SKIP LOCKED`, and sets
   `next_attempt_at` to now plus `--retry-after` before sending.
3. Marks a successful send as `delivered`.
4. Records a failed send with `last_error`, `last_attempt_at`, and
   `next_attempt_at`.

Delivery rows are unique per event, channel, and target. Rerunning the command
never resends a delivered event. Overlapping runs never claim the same row. If
a run crashes mid-send, the row becomes due again after `--retry-after`. The
CLI requires `--retry-after` to be greater than `--timeout` so a send cannot
outlast its claim. Deleting a delivery row by hand does not queue its event
again.

The summary on stdout has `enqueued`, `attempted`, `delivered`, and `failed`
counts. It never includes the database URL or target URL. Each failed send
prints a warning to stderr, and the command exits `1` if any send failed.

See the [CLI reference](cli-reference.md#benchdb-admin-alerts-deliver) for all
flags, defaults, and environment variables.

### Secrets from files

Each secret setting has a file form that names a file holding the value.

| Setting | File form |
| --- | --- |
| `BENCHDB_ALERT_WEBHOOK_URL` | `BENCHDB_ALERT_WEBHOOK_URL_FILE` |
| `BENCHDB_ALERT_SLACK_WEBHOOK_URL` | `BENCHDB_ALERT_SLACK_WEBHOOK_URL_FILE` |
| `BENCHDB_ALERT_GITHUB_TOKEN` | `BENCHDB_ALERT_GITHUB_TOKEN_FILE` |
| `BENCHDB_ALERT_EMAIL_PASSWORD` | `BENCHDB_ALERT_EMAIL_PASSWORD_FILE` |

A matching flag with a value, such as `--webhook-url`, takes precedence, and
BenchDB then ignores both forms. An empty inline value by itself counts as
unset. Set at most one form per setting. The command fails when both forms are
present, even if one is empty. It also fails when the file path is empty.

BenchDB reads the file under the
[Kit file policy](https://github.com/kenn-io/kit/blob/v0.58.1/docs/secrets.md#file-policy),
which sets the trusted ownership, mode, and parent directory rules for each
platform.

### Webhook

The webhook channel is the default. It sends a `POST` with
`Content-Type: application/json` and `User-Agent: benchdb-alert-delivery`. Any
status outside 2xx counts as a failed send. BenchDB follows a 307 or 308
redirect. A 301, 302, or 303 counts as a failed send, because the redirected
request would not carry the alert.

Configure the final URL, one that answers the `POST` itself with a 2xx status.
BenchDB retries a failed send without a limit. A receiver that handles the alert
and then redirects therefore gets the same alert again after every
`--retry-after`. If you cannot change such a receiver, put a relay that answers
2xx in front of it.

The body has the delivery id, channel, and alert event:

```json
{
  "delivery_id": "018f...",
  "channel": "webhook",
  "event": {
    "id": "018f...",
    "rule_id": "018f...",
    "kind": "opened",
    "status": "failure",
    "status_reason": "lookback regression detected",
    "run_id": "run-123",
    "commit_sha": "abcdef",
    "repository": "https://github.com/org/repo",
    "report_url": "https://benchdb.example/ci/report?baseline=fork_point&commit_sha=abcdef&repository=https%3A%2F%2Fgithub.com%2Forg%2Frepo&run_ids=run-123",
    "summary": {
      "compared": 98,
      "analyzed": 98,
      "regressions": 1,
      "improvements": 36,
      "commit_subject": "Cache packed objects",
      "regressed_rows": [{
        "name": "get-text-first-rate",
        "machine": "bench-host",
        "unit": "B/s",
        "before": 1530000000,
        "after": 1470000000,
        "percent_change": -3.9,
        "series_url": "https://benchdb.example/series/abc123"
      }]
    },
    "created_at": "2026-06-19T00:00:00Z"
  }
}
```

### Slack

```bash
export BENCHDB_DB_URL="postgres://..."
export BENCHDB_ALERT_SLACK_WEBHOOK_URL="https://hooks.slack.com/services/..."

benchdb admin alerts deliver --channel slack --format json
```

Slack delivery posts to an incoming webhook. A message names the repository
and links the commit with its subject. It then lists the regressed benchmarks
with their machine, values, and change, and counts the rest of the run:

```text
🔻 Benchmark regression in org/repo
Commit c71cab8: Cache packed objects
• get-text-first-rate on bench-host: 1.53 GB/s → 1.47 GB/s (−3.9% vs recent runs)
In this run: 1 regressed, 36 improved, 61 unchanged  ·  Open report
```

`unchanged` counts analyzed benchmarks that neither regressed nor improved.
Benchmarks without enough history to judge are counted separately. Long names
are shortened so each section stays within Slack's 3,000-character limit. A
resolved event reads `No longer regressed: org/repo`. The fallback `text`,
which Slack shows in notifications, is a one-line version of the same message.

### GitHub Check Runs

```bash
export BENCHDB_DB_URL="postgres://..."
export BENCHDB_ALERT_GITHUB_REPOSITORY="https://github.com/org/repo"
export GITHUB_TOKEN="..."

benchdb admin alerts deliver --channel github-check --format json
```

The token needs `checks:write` on the repository. The CLI reads
`--github-token`, then `BENCHDB_ALERT_GITHUB_TOKEN` or
`BENCHDB_ALERT_GITHUB_TOKEN_FILE`, then `GITHUB_TOKEN`, then
`GITHUB_API_TOKEN`. A selected token file must hold a usable token. Otherwise
the command fails without trying `GITHUB_TOKEN` or `GITHUB_API_TOKEN`.

BenchDB creates a completed Check Run named `BenchDB alert` on the event's
commit. An `opened` event becomes a failing check and a `resolved` event a
passing check, whatever the status of the report. With confirmation, a rule can
open on a run that only matches its slow parent, so the report alone would
pass. The check's title and summary carry the same message as Slack.

The target is a repository URL, not a webhook. BenchDB only queues events
whose rule repository matches the target, so one repository's alerts never
appear on another repository.

### GitHub commit comments

```bash
export BENCHDB_DB_URL="postgres://..."
export BENCHDB_ALERT_GITHUB_REPOSITORY="https://github.com/org/repo"
export GITHUB_TOKEN="..."

benchdb admin alerts deliver --channel github-comment --format json
```

This channel posts a comment on the event's commit. It uses the same
repository target, token lookup, and repository matching as Check Runs. The
token needs `contents:write` on the repository. The comment carries the same
message as Slack.

### Email

```bash
export BENCHDB_DB_URL="postgres://..."
export BENCHDB_ALERT_EMAIL_SMTP_ADDR="smtp.example:587"
export BENCHDB_ALERT_EMAIL_FROM="BenchDB Alerts <alerts@example.com>"
export BENCHDB_ALERT_EMAIL_TO="ops@example.com,perf@example.com"
export BENCHDB_ALERT_EMAIL_USERNAME="smtp-user"
export BENCHDB_ALERT_EMAIL_PASSWORD_FILE="/run/secrets/smtp-password"

benchdb admin alerts deliver --channel email --format json
```

The username and password are optional. Set both or neither. The password comes
from `BENCHDB_ALERT_EMAIL_PASSWORD` or `BENCHDB_ALERT_EMAIL_PASSWORD_FILE`.
BenchDB uses STARTTLS when the server offers it. If you set credentials, the
server must support SMTP AUTH.

The delivery target is the normalized recipient list, with duplicates removed.
The SMTP server and password are not part of the target, so retries stay
unique per event and recipient set. Each message is plain text. Its subject is
the message headline, and its body has the same message as Slack, followed by
the repository, commit, run, rule, and event id.

## Adding a channel

`benchalerts`, the Python alert package, is retired and BenchDB does not
support it. A new notification system belongs in BenchDB as another delivery
channel. It should read the stored alert events, use the same delivery outbox,
and record its own delivery state.
