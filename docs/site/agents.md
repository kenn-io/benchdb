# Agent and automation guide

This page is the starting point for an agent or script that submits results
to BenchDB, reads them back, or operates a server. It covers the integration
steps, the data rules to keep, and which interface to use for each task.
[`/llms.txt`](https://benchdb.io/llms.txt) indexes every machine-readable
documentation page.

## Contributing to BenchDB

Read the repository's `AGENTS.md` and the
[contributing guide](contributing.md#submit-a-pull-request-from-a-fork) before
you change BenchDB itself. Push a feature branch to your fork and open a pull
request against the `main` branch of `kenn-io/benchdb`. You do not need write
access to the upstream repository. Check `git remote -v` before you push. File
BenchDB issues and pull requests in `kenn-io/benchdb`.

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

## Try a saved report locally

This exercise creates a disposable PostgreSQL database and BenchDB server. It
uses only synthetic data and does not contact GitHub. Run it from a BenchDB
source checkout with Go, Docker, Python 3, `curl`, and `lsof` installed. The PostgreSQL
image is the one used by the project's CI. The temporary operator token is for
this local example only. Reads require no credential; a client with no token is
the read-only identity. BenchDB does not offer read-scoped API tokens: its API
tokens authorize writes. Use a fresh instance for each run.

The project is `example/fixture`, the case is `synthetic-read`, the machine is
`fixture-machine`, and the measurement is seconds (lower is better). The
baseline and contender are different runs and commits. The script captures
both returned result IDs before finalizing or retrying. It sends a duplicate,
checks a conflicting retry and a partial failure, and finalizes `pull` with
the explicit baseline. Separate cases show a missing case and a different machine.
The initial report is inconclusive because it lacks history. Nine earlier
measurements then arrive. One authorized reevaluation changes the decision to a
regression while preserving the original. A read-only write attempt must fail.
Finally, a corrected measurement is published as a new run.

The subshell keeps shell options, variables and traps out of your shell. The
command downloads the repository's DuckDB extensions and may download the
PostgreSQL image. Its trap stops its server and container and removes the
temporary files, including on failure. It does not use an existing database or
BenchDB credentials.

```bash
(
set -eu
work=$(mktemp -d "${TMPDIR:-/tmp}/benchdb-example.XXXXXX")
container="benchdb-example-$(basename "$work" | tr '[:upper:]' '[:lower:]')"
server_pid=
cleanup() {
  if [ -n "$server_pid" ]; then kill "$server_pid" 2>/dev/null || :; wait "$server_pid" 2>/dev/null || :; fi
  docker rm -f "$container" >/dev/null 2>&1 || :
  rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
mkdir -p "$work/home" "$work/data"
go build -o "$work/benchdb" ./cmd/benchdb
scripts/install_duckdb_extensions.sh "$work/extensions"
docker run -d --rm --name "$container" -e POSTGRES_PASSWORD=fixture \
  -p 127.0.0.1::5432 postgres:15.2-alpine >/dev/null
port=$(docker port "$container" 5432 | sed 's/.*://')
for i in $(seq 1 60); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
# Pick a free local port. Startup fails if another process takes it first.
server_port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
env -i PATH="$PATH" HOME="$work/home" \
  BENCHDB_DB_URL="postgres://postgres:fixture@127.0.0.1:$port/postgres?sslmode=disable" \
  BENCHDB_DATA_DIR="$work/data" BENCHDB_DUCKDB_EXTENSION_DIR="$work/extensions" \
  BENCHDB_INIT_SCHEMA=true BENCHDB_ADDR="127.0.0.1:$server_port" \
  BENCHDB_API_TOKEN=fixture-write "$work/benchdb" serve >"$work/server.log" 2>&1 &
server_pid=$!
export BENCHDB_SERVER_URL="http://127.0.0.1:$server_port" BENCHDB_TOKEN=fixture-write
ready=false
for i in $(seq 1 60); do
  if ! kill -0 "$server_pid" 2>/dev/null; then break; fi
  if lsof -nP -a -p "$server_pid" -iTCP:"$server_port" -sTCP:LISTEN -t >/dev/null 2>&1; then
    if curl -fsS "$BENCHDB_SERVER_URL/api/ping" >/dev/null 2>&1; then ready=true; break; fi
  fi
  sleep 1
done
if [ "$ready" != true ]; then cat "$work/server.log"; exit 1; fi
python3 -E - <<'PYEXAMPLE'
import datetime, json, os, urllib.error, urllib.request

server = os.environ['BENCHDB_SERVER_URL'].rstrip('/')
write_token = os.environ['BENCHDB_TOKEN']

def request(method, path, body=None, write=False):
    headers = {'Content-Type': 'application/json'}
    if write:
        headers['Authorization'] = 'Bearer ' + write_token
    req = urllib.request.Request(server + path, data=None if body is None else json.dumps(body).encode(), headers=headers, method=method)
    try:
        with urllib.request.urlopen(req) as response:
            return response.status, json.load(response)
    except urllib.error.HTTPError as error:
        return error.code, json.loads(error.read())

def expect(status, response):
    actual, body = response
    assert actual == status, (actual, body)
    return body

def result(run, commit, date, value):
    return {'tags': {'name': 'synthetic-read'}, 'context': {'compiler': 'fixture'},
            'machine_info': {'name': 'fixture-machine'},
            'github': {'repository': 'https://github.com/example/fixture', 'commit': commit},
            'run_id': run, 'submission_key': 'fixture-' + run,
            'timestamp': date, 'stats': {'unit': 's', 'data': [value]}}

def submit(body):
    return expect(201, request('POST', '/api/results', body, True))

# Two separate submissions in one attempt: the second is invalid.
part_a = result('partial', 'partial', '2026-01-01T00:00:00Z', 20)
part_a['tags']['name'] = 'partial-a'
part_b = result('partial', 'partial', '2026-01-01T00:00:00Z', 20)
part_b['submission_key'] = 'fixture-partial-b'
part_b['tags']['name'] = 'partial-b'
part_a_id = submit(part_a)['id']
invalid = dict(part_b, tags={})
expect(422, request('POST', '/api/results', invalid, True))
part_b_id = submit(part_b)['id']
assert part_a_id != part_b_id
print('partial failure repaired; IDs:', part_a_id, part_b_id)

base = result('baseline', 'base', '2026-01-02T00:00:00Z', 30)
candidate = result('pull', 'candidate', '2026-01-03T00:00:00Z', 100)
base_response = submit(base)
contender = submit(candidate)
print('baseline ID:', base_response['id'], 'candidate ID:', contender['id'])
assert submit(candidate)['id'] == contender['id']
conflict = dict(candidate, stats={'unit': 's', 'data': [101]})
expect(409, request('POST', '/api/results', conflict, True))
expect(200, request('GET', '/api/benchmark-results/' + contender['id']))
manifest = {'result_ids': [contender['id']], 'baseline': 'explicit_run', 'baseline_run_id': 'baseline'}
summary = expect(200, request('POST', '/api/ci/reports/pull', manifest, True))
assert summary == expect(200, request('POST', '/api/ci/reports/pull', manifest, True))
original = expect(200, request('GET', '/api/ci/reports/pull'))
print('original:', original['evaluation'], original['status'])
assert original['status'] == 'skipped'
row = original['runs'][0]['comparisons'][0]
assert row['status'] == 'insufficient' and row['history_points'] == 1 and row['history_required'] == 10
assert row['baseline']['result_id'] == base_response['id'] and row['contender']['result_id'] == contender['id']
print('original comparison:', json.dumps(row))

# Neither a new case nor the same case on other hardware matches the baseline.
missing = result('mismatch', 'mismatch', '2026-01-03T00:00:00Z', 100)
missing['tags']['name'] = 'new-case'
other_machine = result('mismatch', 'mismatch', '2026-01-03T00:00:00Z', 100)
other_machine['submission_key'] = 'fixture-mismatch-machine'
other_machine['machine_info']['name'] = 'other-machine'
missing_id = submit(missing)['id']
machine_id = submit(other_machine)['id']
missing_manifest = {'result_ids': [missing_id, machine_id], 'baseline': 'explicit_run', 'baseline_run_id': 'baseline'}
expect(200, request('POST', '/api/ci/reports/mismatch', missing_manifest, True))
missing_report = expect(200, request('GET', '/api/ci/reports/mismatch'))
assert missing_report['status'] == 'action_required'
rows = missing_report['runs'][0]['comparisons']
assert {row['contender']['result_id'] for row in rows} == {missing_id, machine_id}
assert all(row['status'] == 'missing_baseline' and row['baseline'] is None for row in rows)
for row in rows:
    print('missing baseline comparison:', json.dumps(row))
for i, value in enumerate([10, 20, 30, 10, 20, 30, 10, 20, 30]):
    date = (datetime.datetime(2026, 1, 2, tzinfo=datetime.timezone.utc) + datetime.timedelta(days=i-9)).strftime('%Y-%m-%dT%H:%M:%SZ')
    submit(result('history-' + str(i), 'history-' + str(i), date, value))
expect(401, request('POST', '/api/ci/reports/pull/reevaluate'))
assert original == expect(200, request('GET', '/api/ci/reports/pull?evaluation=0'))
expect(200, request('POST', '/api/ci/reports/pull/reevaluate', write=True))
latest = expect(200, request('GET', '/api/ci/reports/pull?evaluation=0'))
first = expect(200, request('GET', '/api/ci/reports/pull?evaluation=1'))
assert original == first == expect(200, request('GET', '/api/ci/reports/pull'))
assert latest == expect(200, request('GET', '/api/ci/reports/pull?evaluation=2'))
assert latest['evaluation'] == 2 and latest['status'] == 'failure', latest
row = latest['runs'][0]['comparisons'][0]
assert row['status'] == 'regressed' and row['history_points'] == 10 and row['history_required'] == 10
assert row['baseline']['result_id'] == base_response['id'] and row['contender']['result_id'] == contender['id']
print('latest comparison:', json.dumps(row))
print('latest:', latest['evaluation'], latest['status'], '; original retained; read-only write rejected')
# A correction after finalization is a new attempt and a new key.
corrected = result('corrected', 'corrected', '2026-01-04T00:00:00Z', 25)
corrected_id = submit(corrected)['id']
corrected_manifest = {'result_ids': [corrected_id], 'baseline': 'explicit_run', 'baseline_run_id': 'baseline'}
expect(200, request('POST', '/api/ci/reports/corrected', corrected_manifest, True))
assert original == expect(200, request('GET', '/api/ci/reports/pull'))
print('corrected run ID:', corrected['run_id'], 'result ID:', corrected_id)
PYEXAMPLE
)
```

Expect `original: 1 skipped`, two `missing_baseline` rows, and
`latest: 2 failure`. The printed comparisons identify both results, the
machine, units and available history for each decision. The assertions
also check that the default read and `evaluation=1` return the same original,
`evaluation=0` and `evaluation=2` return the same latest report, and the
unauthenticated POST creates no evaluation. Save the IDs and report JSON as job
artifacts in a real integration. The example prints IDs but never prints its
write token.

## Recover a partial publication

A suite can contain several results. Submission is not a transaction across
files: save successful IDs and failures, repair and retry only failed files.
If an unkeyed response was lost, inspect the run before retrying. See
[retry rules](submitting-results.md#retries). Use one run ID per attempt, and
keep case tags, context, repository, machine and units consistent. After
finalization, publish corrected measurements as a new run with new keys and
finalize its complete manifest.

## Follow a CI decision

A check published by `benchdb ci report --github-check` links to a live report,
which can change as baseline selection or history changes. Retain its run ID,
comparison result IDs and report output as CI artifacts. Finalization is a
separate publisher action; a check does not create a snapshot. If that run was
finalized, read `GET /api/ci/reports/{run_id}` on the same server for its
original saved report. A 404 means there is no saved report: use the preserved
CI output and ask the publisher whether a complete manifest can be finalized;
do not assume the current live report reproduces the original decision.

For either report, inspect each row's baseline and contender IDs, machine,
units, `history_points`, `history_required` and status. Check machine and case
matches when a baseline is missing. The [row status table](ci-reporting.md#rows)
explains missing, insufficient and regressed comparisons. A pairwise percentage
alone does not decide the CI status. See [regression analysis](regression-analysis.md).

A finalized report fixes its baseline and measurement IDs. When relevant
history arrives, an authorized writer may request a new numbered evaluation;
it reuses those IDs and the baseline, but reads available history again. It does
not rerun or republish the benchmark. Repeated requests each append another
evaluation. Read the original without a query parameter and the latest with
`?evaluation=0`. An ordinary read never evaluates. To compare a different
baseline use a live report; to correct measurements use a new run. The original
snapshot cannot be reset through the API. See
[reevaluation](ci-reporting.md#reevaluating-after-history-arrives).

## Integrate after the local example

Give each CI publisher its own user-owned reporter token, stored as a CI secret.
A BenchDB token permits writes; a reviewer can use the unauthenticated result
and saved-report reads without it. Restrict network access if results are not
public. For GitHub checks and comments, the repository owner installs a GitHub
App with the permissions in [CI reporting](ci-reporting.md#github-check-and-pull-request-comment);
keep its private key in the CI secret store, separate from the BenchDB token.
The dashboard links to runs, comparisons and saved evaluations.

Scheduled alerts are separate from the synchronous CI check. Alert rules belong
to the user who creates them, and evaluation and delivery are separate jobs.
Choose the rule's repository and other filters deliberately before scheduling;
see [Alerting](alerting.md). To roll back an integration, disable the publisher
and scheduled jobs, revoke their tokens and remove the GitHub App access as
appropriate. Existing results and snapshots remain readable. For server or
schema rollback, follow the backup and restore procedure in
[Upgrading](upgrading.md); disabling a publisher does not undo a migration.

## Moving from archived Conbench

1. Preserve the original results, metadata and backups in a read-only archive.
   Record the original version and provenance before transforming anything.
2. Inventory projects, runs, commits, benchmark tags, context, machines,
   units and direction. Map only fields whose meaning and measurement conditions
   match; retain the original identifiers alongside the mapping.
3. Try a small synthetic or copied sample on an isolated BenchDB instance and
   compare its reads with the source. Do not assume schemas, histories, CI
   verdicts or archives can be imported unchanged.
4. Take fresh measurements when machine, workload, unit, environment or
   provenance cannot be matched. Start a separate history rather than claiming
   continuity. Keep the original results for audit and rollback.
5. Set up fresh credentials, CI reporting and alerts, then compare the new
   dashboard with the preserved source before switching readers. See
   [Upgrading](upgrading.md) for supported database upgrades; it does not
   establish an in-place Conbench migration.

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
| List series | `benchdb series list` |
| Compare two results | `benchdb compare` |
| Export one result's history as CSV | `benchdb history export` |
| Find regressed benchmarks and the machine and size of each change | `GET /api/benchmarks?status=regressed`, fields `change_machine` and `change_percent` |
| List machines with benchmark history | `GET /api/machines`, optionally with `?repository=` |
| Discover every HTTP operation | `/openapi.yaml` or `/docs` on the server |
| Build a typed integration | The OpenAPI document or the generated Go or TypeScript client |

The [CLI reference](cli-reference.md) lists every command's flags.
[API and SDK](api-and-sdk.md) lists every endpoint and the generated clients.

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
