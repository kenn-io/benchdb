---
type: Guide
title: Agent and automation guide
description: Choose interfaces and data rules for scripts and agents that submit results or operate BenchDB.
generated: {by: claude-code/claude-opus-5-6, at: "2026-12-31T22:00:00Z"}
---
# Agent and automation guide

This page is the starting point for an agent or script that submits results
to BenchDB, reads them back, or operates a server. It covers the integration
steps, the data rules to keep, and which interface to use for each task.
[`/llms.txt`](https://benchdb.io/llms.txt) indexes every machine-readable
documentation page.

## Contributing to BenchDB

Read the repository's `AGENTS.md` and the
[contributing guide](contributing.md#submit-a-pull-request) before you change
BenchDB itself. Only collaborators can open pull requests. If you have write
access, push a feature branch to `kenn-io/benchdb` and open a pull request
against `main`. Check `git remote -v` before you push. Anyone can file issues
in `kenn-io/benchdb`.

## How BenchDB works

A client sends benchmark results as JSON. BenchDB stores each result with its
run, commit, and machine, and groups comparable results into a history. People
read those histories in the dashboard. Automation uses the CLI or the HTTP API
to publish results, build CI reports, and export data.

Keep running a benchmark separate from publishing it. Write results to files
first, then submit the files. Then a failed upload can be retried without
running an expensive benchmark again.

## Integration steps

1. Get the BenchDB server URL and a reporter token from the operator.
2. Run the benchmark and write one result object, or an array of result
   objects, to a JSON file.
3. In each result, include stable benchmark tags and the run, repository,
   commit, and machine.
4. Submit the files with `benchdb results submit`.
5. In CI, run `benchdb ci report` with the same repository, commit, and run
   IDs.
6. Keep the submit output and the report as job artifacts.

[Submitting results](submitting-results.md) has the payload shape.
[CI reporting](ci-reporting.md) has the report selectors and exit codes.

## Following a CI decision

A check published by `benchdb ci report --github-check` links to a live report,
which can change as baseline selection or history changes. Keep the submit
output, run ID, and report output as CI artifacts. Finalization is a separate
publisher write (`POST /api/ci/reports/{run_id}`); a check does not save a
snapshot on its own. For a finalized run, read the original saved report from
`GET /api/ci/reports/{run_id}`. HTTP `404` means no saved report exists for
that run; use the preserved CI artifacts rather than assuming a current live
report reproduces the original decision.

On each comparison row, inspect the baseline and contender result IDs, machine,
units, `history_points`, `history_required`, and status. When a baseline is
missing, check whether the case tags, context, or machine name differ from the
baseline run. A pairwise percentage alone does not decide the CI status. See
[row statuses](ci-reporting.md#rows) and
[regression analysis](regression-analysis.md).

A finalized report fixes its baseline and measurement IDs. When relevant
history arrives later, an authorized writer can append a new numbered
evaluation without rerunning or republishing the benchmarks:

```bash
benchdb ci reevaluate <run-id> --server "$BENCHDB_SERVER_URL"
```

Read the original snapshot from `GET /api/ci/reports/{run_id}` and the latest
evaluation from `GET /api/ci/reports/{run_id}?evaluation=0`. Ordinary reads
never evaluate, and the original snapshot cannot be reset through the API. To
compare against a different baseline, run a live `benchdb ci report` (or
`GET /api/ci/report`). To correct measurements after finalization, publish a
new run with a new `run_id` and finalize it. See
[Reevaluating after history arrives](ci-reporting.md#reevaluating-after-history-arrives).

## Rules to keep

- `github.repository` and `github.commit` in each result must match the
  `--repository` and `--commit` you pass to `benchdb ci report`.
- `run_id` names one benchmark attempt. Use the same value for every result
  file from that attempt, and a new value for the next attempt.
- Benchmark tags say what was measured. Machine information says where it ran.
  Do not mix the two.
- Units and the better direction are part of the data. Do not relabel or merge
  different measurements to make a chart look continuous.
- Keep tokens in `BENCHDB_TOKEN` or the CLI credentials file. Never write them
  into payloads, logs, command output, or source control.
- Keep benchmark output until submission succeeds, so a network failure can be
  retried without measuring again. If a result sets `submission_key`, sending
  the same payload again returns the original result. Sending different
  content with the same key returns `409`.

## Which interface to use

| Task | Interface |
| --- | --- |
| Submit result files | `benchdb results submit` |
| Fetch one result | `benchdb results get` |
| Build a CI report | `benchdb ci report` |
| Reevaluate a finalized CI report | `benchdb ci reevaluate` |
| Finalize or read a saved CI report | `POST /api/ci/reports/{run_id}`, `GET /api/ci/reports/{run_id}` (add `?evaluation=0` for the latest evaluation) |
| List series | `benchdb series list` |
| Find what moved in a group of benchmarks on one machine, by how much, and at which commit | `benchdb trends`, field `steps` |
| Compare releases, machines, or variants of a group of benchmarks | `benchdb table`, fields `change_percent`, `status`, and `best` |
| Find what changed since a release | `benchdb releases` and `benchdb trends`, [as below](#what-changed-since-a-release) |
| Show a group of benchmarks to people on one page | A YAML file and `benchdb dashboards apply`. See [Dashboards](dashboards.md) |
| Compare two results | `benchdb compare` |
| Export one result's history as CSV | `benchdb history export` |
| Find regressed benchmarks and the machine and size of each change | `GET /api/benchmarks?status=regressed`, fields `change_machine` and `change_percent` |
| List machines with benchmark history | `GET /api/machines`, optionally with `?repository=` |
| Discover every HTTP operation | `/openapi.yaml` or `/docs` on the server |
| Build a typed integration | The OpenAPI document or the generated Go or TypeScript client |

The [CLI reference](cli-reference.md) lists every command's flags.
[API and SDK](api-and-sdk.md) lists every endpoint and the generated clients.

### What changed since a release

`benchdb releases` gives the commit of each release, and `benchdb trends` the
lasting changes. This lists the changes since `v1.1.0` on one machine:

```bash
set -o pipefail
release=$(benchdb releases --repository "$REPOSITORY" |
  jq 'first(.releases[] | select(.version == "v1.1.0")) // error("no release v1.1.0")') &&
benchdb trends --repository "$REPOSITORY" --hardware bench-01 --name 'suite-*' --commits 1000 |
  jq --argjson release "$release" '.commits as $commits
    | (($commits | map(.sha) | index($release.commit_sha))
      // ($commits | map(.timestamp > $release.committed_at) | index(true)) // ($commits | length)) as $from
    | if .older_commits and $from < 4
      then error("the release is older than the newest 1000 commits with results") else .series[] end
    | {name, steps: [.steps[] | select(.previous_commit >= $from)
        | {title: $commits[.commit].title, change_percent, status, candidates}]}
    | select(.steps != [])'
```

- **It stops** if the server does not know the release, or if the trends do not
  reach back to it: 1000 commits are the most that one answer has.
- **A change needs four results before it.** If the history has more than 1000
  commits, a benchmark that rarely ran before the release can lack its first
  change. Do not pass the release to `--since` instead: that would miss the
  first changes of every benchmark.
- **A change lies between two measured commits,** `previous_commit` and
  `commit`. If the release is between them, the change can be older than the
  release, and this list leaves it out. The same goes for a change from a commit
  of the same second as a release that was not measured.

## When sources disagree

If the documentation and a deployed server seem to disagree, check in this
order:

1. the server's `/openapi.yaml` for the HTTP contract
2. the installed CLI's `--help` output for commands and flags
3. these docs for workflows and operating guidance
4. the repository source for implementation detail

Report the version mismatch. Do not guess at an undocumented workaround.

## Operator tasks

For deployment work, start with [Operations](operations.md) and
[Authentication and tokens](auth-and-tokens.md). Apply schema changes with
`benchdb migrate`. The server applies migrations itself only when
`BENCHDB_INIT_SCHEMA=true`, which is for development. Alert
evaluation and delivery are separate scheduled jobs, described in
[Alerting](alerting.md).
