---
type: Guide
title: Operations
description: Deploy and operate BenchDB, including configuration, migrations, storage, and scheduled jobs.
generated: {by: claude-code/claude-opus-5-6, at: "2026-12-30T14:19:14Z"}
---
# Operations

This page is for operators who deploy and run a BenchDB server. It covers
server configuration, schema migrations, container and Kubernetes deployment,
metrics, the background verdict worker, and the admin commands you run on a
schedule. For upgrade and rollback steps, see [Upgrading](upgrading.md).

BenchDB ships as one `benchdb` binary with the Svelte dashboard embedded. It
stores new results and metadata in PostgreSQL and archives measurements in
Parquet files on a persistent local volume.

## Configuration

`benchdb serve` reads its configuration from environment variables at startup.
An invalid or incomplete setting stops startup with an error that names it.
Boolean settings turn on only for the exact string `true`.

| Variable | Default | Purpose |
| --- | --- | --- |
| `BENCHDB_DB_URL` | required | Postgres connection URL. |
| `BENCHDB_DATA_DIR` | required | Local working directory for staging, lookup builds, and bounded spill. Without `BENCHDB_ARCHIVE_URL` it also holds the archived results, so it must be persistent. The image uses `/var/lib/benchdb`. |
| `BENCHDB_ARCHIVE_URL` | unset (`BENCHDB_DATA_DIR`) | Archive root: `file:///path`, `s3://bucket/prefix`, or `gs://bucket/prefix`. A new root must be empty. The database records the root it uses and refuses a different one at startup; see [persistent result storage](#persistent-result-storage). S3 and GCS archives are in development and not yet supported for production: live tests against real S3 and GCS buckets run daily, but cloud cost and latency measurements remain. |
| `BENCHDB_ARCHIVE_S3_ENDPOINT` | unset (AWS) | Origin of an S3-compatible service, such as `https://storage.example:9000`. Only for `s3://` archives. Credentials come from the AWS credential chain: environment, shared files, web identity, container, or instance credentials. In the container image, a shared file cannot use `credential_process`, because the AWS SDK runs it with a shell and the image has none. |
| `BENCHDB_ARCHIVE_S3_REGION` | `us-east-1` | S3 region. Only for `s3://` archives. |
| `BENCHDB_ARCHIVE_S3_URL_STYLE` | `vhost` | `vhost` or `path` addressing. Only for `s3://` archives. |
| `BENCHDB_ARCHIVE_GCS_CREDENTIALS_FILE` | unset (application default credentials) | Google credentials JSON file for `gs://` archives. Unset uses application default credentials, including workload identity. One credential serves uploads and DuckDB reads. Metadata-server credentials (Compute Engine, GKE workload identity, Cloud Run) work while `BENCHDB_ANALYTICAL_READ_TIMEOUT` is below 4 minutes. BenchDB starts asking for a new access token 20 minutes before the current one expires. It rejects a token for a read or maintenance statement only when the token has less than the read deadline plus one minute left (3 minutes by default); the operation then fails unless renewal provides a longer-lived token. A maintenance statement that outlives its token fails its unit, and the next cycle retries it; see [GCS authentication](remote-archive-design.md#gcs-authentication). Restart to change the setting. |
| `BENCHDB_ARCHIVE_CATALOG_CACHE_BYTES` | `536870912` (512 MiB) | Disk budget, in bytes, for local copies of a remote archive's summary and lookup catalogs. Must be positive. Each process keeps its own cache under `BENCHDB_DATA_DIR` and discards it at shutdown, so a restart only costs downloads. Catalogs that a running read uses are never evicted; when they fill the budget, reads fetch further catalogs from the bucket. Measurement files are never cached on disk. Ignored for local archives. |
| `BENCHDB_DUCKDB_EXTENSION_DIR` | `BENCHDB_DATA_DIR/extensions` | Prepared DuckDB extension directory. The image sets its bundled directory. Source builds can use `make duckdb-extensions`. |
| `BENCHDB_DUCKDB_THREADS` | `GOMAXPROCS` at startup | Total DuckDB execution thread target, shared by readers and maintenance. |
| `BENCHDB_DUCKDB_MEMORY_MB` | 256 MiB per thread, bounded to 1024–8192 MiB | Total DuckDB buffer memory in MiB, divided over all readers and maintenance. |
| `BENCHDB_DUCKDB_READERS` | 1–4, based on threads | Concurrent analytical readers. Defaults to one per eight threads after reserving one thread, rounded down, with a minimum of one and a maximum of four. |
| `BENCHDB_ANALYTICAL_READ_TIMEOUT` | `2m` | Maximum duration for an analytical read or run report finalization. Must be a positive Go duration, such as `30s` or `5m`. For a `gs://` archive with metadata-server credentials, keep it below `4m`: longer values make reads and maintenance fail for part of each hour; see [GCS authentication](remote-archive-design.md#gcs-authentication). |
| `BENCHDB_ARCHIVE_COORDINATION_DB_URL` | `BENCHDB_DB_URL` | Postgres URL for archive coordination sessions. Set it when `BENCHDB_DB_URL` goes through transaction pooling. It must reach the same primary database directly or through session pooling. `BENCHDB_ARCHIVE_COORDINATION_DB_URL_FILE` reads it from a file. |
| `BENCHDB_MAINTENANCE_INTERVAL` | `1h` | Time between archive maintenance cycles, at least `1h`. Use `6h` or `24h` for less frequent maintenance. |
| `BENCHDB_ARCHIVE_RETENTION` | unset (paused) | How long unreferenced archive files stay recoverable, as a Go duration such as `864h`. Cover your oldest restorable database backup plus restore time. Unset or `0` keeps every file and logs a warning; see [retention](storage-roadmap.md#retention-and-reclamation). |
| `BENCHDB_ADDR` | `:8080` | Listen address. Port `0`, as in `127.0.0.1:0`, picks a free port; see [Find a local server](#find-a-local-server). |
| `BENCHDB_RATE_LIMIT_RPS` | `20` | Sustained per-IP HTTP request rate. Set `0` to disable rate limiting. `GET`/`HEAD` on `/api/ping` and `/metrics` are exempt. |
| `BENCHDB_RATE_LIMIT_BURST` | `100` (or `ceil(rps*5)`) | Maximum per-IP HTTP burst size. Must be a positive integer when set. |
| `BENCHDB_TRUSTED_PROXIES` | unset | Comma-separated reverse-proxy IPs or CIDRs (for example `127.0.0.1` or `10.0.0.2/32`) whose `X-Forwarded-For` header is trusted to identify the client IP. List only proxy addresses, not client networks. When unset, `X-Forwarded-For` is ignored and BenchDB keys on the direct peer address. |
| `BENCHDB_INTENDED_BASE_URL` | unset | Public browser URL, including any path prefix. BenchDB uses it for routing, redirects, report links, and cookies. Required for OIDC and for a [path prefix](#serve-behind-a-path-prefix). |
| `BENCHDB_API_TOKEN` | unset | Static operator bearer token for break-glass writes. Use server-minted reporter tokens for normal automation. |
| `BENCHDB_SESSION_SECRET` | unset | HMAC key for session and pending-login cookies. When set, it must be at least 32 characters, and a valid session cookie authenticates writes. |
| `BENCHDB_OIDC_ISSUER_URL` | unset | OIDC issuer URL. Turns on browser login under `/api/auth`. |
| `BENCHDB_OIDC_CLIENT_ID` | unset | OIDC client id. |
| `BENCHDB_OIDC_CLIENT_SECRET` | unset | OIDC client secret. |
| `GITHUB_API_TOKEN` | unset | Comma-separated pool of GitHub tokens. BenchDB moves to the next token when GitHub refuses one or its quota runs out. Turns on commit metadata fetch, asynchronous default-branch ancestry backfill, and the [release marks](dashboards.md#releases) on dashboards. |
| `BENCHDB_COMMIT_GITHUB_APP_ID` | unset | GitHub App ID. Set the three App settings instead of `GITHUB_API_TOKEN` to fetch commit metadata as a GitHub App. |
| `BENCHDB_COMMIT_GITHUB_APP_INSTALLATION_ID` | unset | GitHub App installation ID, a positive integer. |
| `BENCHDB_COMMIT_GITHUB_APP_PRIVATE_KEY_FILE` | unset | Path to the GitHub App private-key PEM file, at most 64 KiB. |
| `BENCHDB_COMMIT_GITHUB_PRIVATE_REPOSITORIES` | unset | Comma-separated private repositories, as `org/repo`, whose commit details BenchDB may fetch and show. Public repositories need no listing. |
| `BENCHDB_GITHUB_TIMEOUT` | `5s` | Go duration budget for GitHub enrichment inside a request. Must be greater than zero. |
| `BENCHDB_ARTIFACT_BUCKET` | unset | S3-compatible bucket for result attachments. [Attachment storage](submitting-results.md#attachment-storage) covers `BENCHDB_ARTIFACT_ENDPOINT`, `AWS_REGION`, and credentials. |
| `BENCHDB_AUTH_DISABLED` | unset | Development only. `true` disables write auth. Do not use in shared deployments. |
| `BENCHDB_INIT_SCHEMA` | unset | Development only. `true` applies the embedded migrations at startup. Do not point this at a production database. |
| `BENCHDB_SEED` | unset | Development only. `true` seeds deterministic demo data. |
| `BENCHDB_SEED_DEV_TOKEN` | unset | Development and e2e only. Creates a user-owned API token with this value for local authentication. The server logs only the token prefix. |

Startup also enforces these rules:

- OIDC is all or nothing. If any `BENCHDB_OIDC_*` variable is set, all three
  must be set, along with `BENCHDB_INTENDED_BASE_URL` and
  `BENCHDB_SESSION_SECRET`.
- GitHub commit metadata uses either `GITHUB_API_TOKEN` or all three
  `BENCHDB_COMMIT_GITHUB_APP_*` settings, never both. With neither, BenchDB
  builds commit rows from the result payload without calling GitHub. A commit
  counts as on the default branch unless its result sets `github.branch` or
  `github.pr_number`. Those rows
  have no message or author, and the result timestamp stands in for the commit
  time.
- Anyone who can open BenchDB can read the commit subjects, authors, and dates
  it fetches. BenchDB therefore skips a private repository, even when the
  credential can read it, until you list it in
  `BENCHDB_COMMIT_GITHUB_PRIVATE_REPOSITORIES`. Results for a skipped
  repository are stored, but their commits stay
  [unknown](#repair-unknown-commits).
- `BENCHDB_INTENDED_BASE_URL` must be an absolute HTTP(S) URL with a clean,
  unescaped path and no credentials, query, or fragment.

`serve` and `migrate` use `DATABASE_URL` only when no `BENCHDB_DB_URL` source is
set. The `benchdb admin` commands require a `BENCHDB_DB_URL` source and ignore
`DATABASE_URL`.

### Find a local server

While `benchdb serve` runs, it keeps a small JSON file that tells programs on
the same computer where it listens. This is how to find a server that picked its
own free port:

```bash
BENCHDB_ADDR=127.0.0.1:0 benchdb serve
```

The file is `benchdb/runtime/daemon.<pid>.json` in the user config directory of
the account that runs the server, for example `~/.config/benchdb/runtime` on
Linux. It holds `service` (`benchdb`), `pid`, `version`, `address`, and
`started_at`. Under `metadata`, `base_path` is the path prefix and `base_url` is
the complete local URL. A server that listens on every interface is recorded at
its loopback address. The file never holds a token. The server also logs the
address.

The server removes the file when it shuts down. After a crash the file stays, so
check that the server answers before you use it: `GET /api/ping` below
`base_url` returns the same `service`, `pid`, and `version`.

If the server cannot write the file, for example in a container with a read-only
file system, it logs one line and runs normally.

### Secrets from files

`BENCHDB_DB_URL`, `BENCHDB_API_TOKEN`, `BENCHDB_SESSION_SECRET`, and
`BENCHDB_OIDC_CLIENT_SECRET` also accept a `_FILE` form, such as
`BENCHDB_DB_URL_FILE=/run/secrets/db-url`. Set the inline value or the file
path. Setting both to nonempty values fails startup.

A selected source must work. Startup fails if the file is unreadable, is not a
regular file, is empty, is larger than 64 KiB, or contains a NUL byte. BenchDB
strips one terminal LF or CRLF and keeps every other byte. The 64 KiB limit
counts the terminal newline. Mounted-secret symlinks work. Keep source paths
and their parent directories under the deployer's control.

The container runs as UID/GID `65532:65532`, so that account must be able to
read mounted secret files. Provision and back up credentials through your
deployment's secret store. Keep operator tokens and session signing keys stable
across restarts.

### Authentication

Benchmark data reads need no authentication. Writes accept server-minted API
tokens, valid session cookies, or the static operator token when configured.
Token management needs a user, so the static operator token cannot list,
create, or revoke API tokens.

For CI reporters and shared automation, mint a reporter token with
`benchdb admin tokens create` instead of sharing the static operator token.
The command needs `BENCHDB_DB_URL`, prints the token once, and stores only its
hash and prefix. Put the printed value in the CI secret `BENCHDB_TOKEN`.
[Authentication and tokens](auth-and-tokens.md) has the full
command.

Cookies carry the `Secure` attribute unless the host in
`BENCHDB_INTENDED_BASE_URL` is `localhost`, `127.0.0.1`, or `::1`.

## Persistent result storage

Archive storage uses a local persistent volume. S3 and GCS archive storage
are in development; see `BENCHDB_ARCHIVE_URL`. Existing S3 artifact settings
apply to attached artifacts, not archived benchmark measurements.

Every process that opens the archive needs the same `BENCHDB_ARCHIVE_*`
settings: the server and admin commands such as `admin alerts evaluate`. The
database records the archive it uses. A process with different settings
refuses to start, and a running process stops publishing if that record
changes. Only a new database, before any process has opened its local
archive or stored anything in it, moves to the configured S3 or GCS archive
by itself. Each process reads its AWS config file once, so restart every
process after you change that file.

Mount a persistent volume at `BENCHDB_DATA_DIR`. Archived result rows are removed
from PostgreSQL, so a database backup alone cannot restore their measurements.
Back up both PostgreSQL and the Parquet files it references. Keep this directory
paired with its database when moving or restoring an installation.

For a consistent backup, stop the server and other writers, back up PostgreSQL
and the complete data directory (including its `dataset` identity file), then
restart the server.
Restore both from that same backup before starting BenchDB. Startup fails if the
directory belongs to another database or a published file is missing or has the
wrong size. Restore the matching volume instead of creating an empty directory.

For the first upgrade to managed Parquet, stop the old server and other writers
before taking the recovery backup and applying migrations. Start the new server
with its persistent volume after migration succeeds. The new server drains
existing history automatically while serving both PostgreSQL and Parquet rows.
Once archival starts, rolling back only the image cannot restore the old storage
layout. Restore the pre-migration database backup with the old image to undo
that cutover.

Run one server against the local volume. The Kubernetes template uses one
replica and a `Recreate` rollout, so an upgrade briefly stops serving requests.
Before deploying, provision a `ReadWriteOnce` persistent volume claim named
`benchdb-data` in the deployment namespace, sized for the archive and temporary
export/compaction files. The deployment checks that the claim exists; storage
class and capacity remain deployment choices. The mounted directory must be
writable by UID/GID `65532:65532`.

Analytical reads and run report finalization share one deadline from entry to
completion, including time waiting for a reader or run lock. Earlier caller
deadlines take precedence. Set `BENCHDB_ANALYTICAL_READ_TIMEOUT` to a positive
duration to change the default two-minute limit. An expired report is not saved.

Archive connections do not use PostgreSQL's own timeouts. The archive sets
`statement_timeout`, `lock_timeout`, `idle_session_timeout`,
`idle_in_transaction_session_timeout`, and, on PostgreSQL 17 and later,
`transaction_timeout` to zero on its coordination sessions and on DuckDB's
PostgreSQL connections. This overrides values from URL parameters, the
`options` parameter, and role or database defaults. The read deadline and the
maintenance limits bound that work instead. Connections in the application
pool keep the configured timeouts. Startup fails if the archive cannot set and
verify these values. Read-only mode and other URL settings still apply.

Archive readers and maintenance coordinate through PostgreSQL advisory locks,
so processes with separate working directories never remove files that another
process is reading. Each analytical read holds one coordination session for
its duration, and maintenance holds up to two. These sessions must keep
one PostgreSQL backend until they disconnect: connect directly or through
session pooling, never transaction pooling. A maintenance cycle whose client
connection is lost keeps ownership until PostgreSQL ends that backend.
When several processes share a database, the one that holds maintenance
ownership runs the cycle. The others skip that cycle without recording a
failure and try again one interval later.

At startup, the archive checks that its coordination route keeps sessions on
one backend. One connection takes a test lock; a second connection must see
that lock held by the same backend across a commit, and then see it released.
A changed backend or a lost lock stops startup. In tests, this rejects
PgBouncer in transaction mode, which hands an idle backend to the next client.
The check is not a pooler detector: passing it does not prove that a proxy
keeps affinity later. Use a route that you have verified is direct or
session-pooled.

Budget these PostgreSQL connections for each process, in addition to the
application pool. `R` is `BENCHDB_DUCKDB_READERS`. Each reader handle runs
`T = max(1, (BENCHDB_DUCKDB_THREADS - M) / R)` threads, rounded down. The
maintenance handle runs `M = min(2, max(1, BENCHDB_DUCKDB_THREADS / 8))`.

| Connections | Count |
| --- | --- |
| Reader coordination sessions | `R` |
| Maintenance owner and metadata sessions | 2 |
| DuckDB reader connections | `R × max(2, T + 1)` |
| DuckDB maintenance connections | `max(2, M + 1)` |
| Cancellation connections, one per DuckDB handle while it cancels | `R + 1` |

The total is `2R + 3 + R × max(2, T + 1) + max(2, M + 1)`. Startup logs it as
`max_backends`. For example, 8 threads gives `R = 1`, `T = 7`, and 15
connections; 32 threads gives `R = 3`, `T = 10`, and 45 connections. Count every
process, including admin commands that open the archive, against PostgreSQL
`max_connections` and any proxy's pinned-session limit, and keep headroom for
operators.

These caps were measured with the packaged DuckDB 1.5.5 extension, on
PostgreSQL 15.2 and 17.10, directly and through PgBouncer in session mode. One
query on a DuckDB handle opened at most `T + 1` PostgreSQL connections, through
joins and unions over several tables. Two readers with two threads each, the
maintenance handle, an upload intent write, and repeated read cancellation
together peaked at 16 backends against a budget of 17, including the
application pool's connections. No scan failed for lack of a connection.

Each handle's extension pool is limited to `max(2, T + 1)` connections in the
extension's `try` mode: a request beyond the limit fails at once instead of
opening another connection. BenchDB does not use `wait` mode, because DuckDB
1.5.5 ignores cancellation while it waits for a free connection; a canceled
read stayed blocked until the pool's wait timeout. If a pool is ever full, the
query fails immediately with `PooledConnection::GetConnection - no connection
available` in the read's error. The read is not retried and no partial report
is saved. One query per handle never needed more than the limit in the
measurements, so treat this error as a sign that a query needs more
connections than the measured cap, and report it with the query.

Cancel requests, which stop a coordination session's lock wait or query, use a
short-lived connection that does not take a PostgreSQL backend. A proxy still
counts it as a client. If a cancel request cannot reach PostgreSQL, the
canceled call returns at most 5 seconds after its deadline. pgx then closes
that connection in the background after one more cancel attempt of up to 15
seconds. A backend waiting for a lock does not notice a closed connection, so
its request stays queued until the lock is granted. A cleaner left queued this
way keeps new readers waiting until the current readers finish.

If `BENCHDB_DB_URL` goes through PgBouncer, DuckDB's connections send these
timeouts as startup options. List them in PgBouncer's `track_extra_parameters`,
or PgBouncer refuses the connections and startup fails:
`statement_timeout, lock_timeout, idle_session_timeout,
idle_in_transaction_session_timeout`, plus `transaction_timeout` on
PostgreSQL 17 and later. Size the PgBouncer pool for the whole budget, or
cancellation connections queue behind the readers they should cancel. The
extension resets each connection with `DISCARD ALL` when it returns to its
pool, which reverts values that a pooler set, so the archive reapplies its
application name and timeouts on every checkout. Through transaction pooling
that reapplication can reach a different backend; keep these timeouts unset or
zero in the role, database, and server defaults in that case.

Maintenance runs hourly by default. Set `BENCHDB_MAINTENANCE_INTERVAL` to a
longer duration, such as `6h` or `24h`, to trade larger PostgreSQL ingestion
batches for fewer archive updates. New results remain queryable while waiting.
The first cycle waits one interval; subsequent cycles wait one interval after
the previous attempt finishes, including failures. PostgreSQL stores the
schedule and last run, so replacing the local working directory preserves them.
On upgrade, the writer imports `maintenance.json` once. An interrupted cycle
keeps its scheduled retry time; an unreadable legacy file logs a warning and
resets the next run to one interval from startup.

Maintenance starts only after its schedule is imported and saved. Transient
database errors during initialization retry with increasing delays, up to
30 seconds between attempts, until the database recovers or the server stops.
If saving a cycle's start fails, that cycle exports nothing but still deletes
files past their retention deadlines, then waits the normal maintenance
interval before trying again. Archive reads remain available.

At the start of a cycle, the worker captures an arrival cutoff five minutes
before that start time. It exports eligible results in batches of 100,000 rows,
then compacts files toward one million rows and refreshes stale catalogs. It
attempts cleanup between rewrites and at the end of the cycle; active readers
retain the files they need. Cleanup deletes only files past their
`BENCHDB_ARCHIVE_RETENTION` deadlines. After three cleanup deferrals, new
analytical reads wait for existing queries to finish and due files to be
removed. Canceling
maintenance releases this gate without interrupting existing queries.
Arrivals after that cutoff wait for the next cycle.
Compaction and catalog refresh each perform at most one pass per file present
after export, so ongoing edits cannot extend these phases indefinitely. An initial
historical backfill may take longer than the configured interval. Read-only database
connections serve existing data without running archive, artifact, or verdict
maintenance. Start a writable BenchDB process once after upgrading so it can
claim the archive storage binding before starting read-only processes. A
read-only process cannot claim an unclaimed binding; otherwise a concurrent
remote startup could move the archive away from its readers. It refuses to start
before it writes anything: no dataset marker, dataset file, or binding change.

The **Storage** page shows PostgreSQL size, published Parquet and catalog sizes,
file counts, pending edits and stale catalogs, and the last and next
maintenance runs. It also shows:

- **Archive volume** for a local archive: the space on its filesystem. An S3
  or GCS archive has no capacity BenchDB can measure, so the page names the
  provider instead. Check the provider's billing for total usage, which also
  counts retained files, old object versions, and incomplete uploads.
- **Working space**: the filesystem of `BENCHDB_DATA_DIR`, which holds exports
  in progress, spill files, and, for a remote archive, the catalog cache and
  its `BENCHDB_ARCHIVE_CATALOG_CACHE_BYTES` limit.
- **Retention**: the configured `BENCHDB_ARCHIVE_RETENTION`, or the reason
  cleanup is paused; the bytes and count of retired files and orphaned uploads
  awaiting deletion; and the oldest retirement and next deletion time.

Pending result counts are PostgreSQL estimates and can lag recent writes.
Usage samples are cached for up to one minute; maintenance progress is current.
`GET /api/storage` exposes the same information, and `/metrics` exposes numeric
storage and maintenance gauges. `benchdb_storage_maintenance_failed` is `1` when
the last cycle failed; `benchdb_storage_maintenance_interrupted` reports
interruptions separately. A shutdown interruption does not count as a failed
cycle. Neither endpoint scans archived measurements or lists the bucket. Volume
space includes files used by other applications; published file sizes exclude
temporary and retired files.

`volume_total_bytes` and `volume_available_bytes` in `GET /api/storage` are
`null` for S3 and GCS archives. API clients that read them must handle `null`;
`local_volume_total_bytes` and `local_volume_available_bytes` always hold the
working directory's space.

Alert when `benchdb_storage_reclamation_paused` stays `1` for 15 minutes:
BenchDB keeps every retired and orphaned file until `BENCHDB_ARCHIVE_RETENTION`
is set, so disk or bucket usage grows. Alert on low
`benchdb_storage_local_volume_available_bytes` too, and on low
`benchdb_storage_volume_available_bytes` for a local archive.

Each fact file has small Parquet catalogs for run discovery and series browsing.
The worker publishes and retires them with their fact file. Edits and commit
repairs take effect immediately through the logical read; maintenance then
rebuilds affected catalogs. Commit-only repairs leave the fact files unchanged.
Back up the entire directory, including `catalog/`; published catalogs are
required dataset files and must not be deleted as if they were disposable caches.

Plan space for both the retained archive and temporary export/compaction files.
Each DuckDB reader and the maintenance connection can spill up to 8 GB.
The server and `admin alerts evaluate` use the same resource settings:

- The thread target defaults to `GOMAXPROCS` at startup. Maintenance gets one
  thread below 16 total threads and two otherwise. Readers divide the remaining
  threads equally, rounded down, with at least one each. An explicit reader
  count must be between 1 and 32 and fit the remaining thread target.
- The memory setting is a total across all readers and maintenance, divided
  equally and rounded down to whole MiB. Each connection needs at least 128 MiB.
  Adding readers divides this total further rather than multiplying it.
- On a 20-CPU deployment, defaults give two readers nine threads each,
  maintenance two threads, and 5120 MiB of total DuckDB buffer memory.

The CPU setting is an execution target, not an operating-system limit. On a
single-CPU deployment, one reader and maintenance each need one thread.
The memory setting limits DuckDB's buffer manager, not process RSS; some DuckDB
allocations sit outside it. Leave room for those allocations, the Go server,
and PostgreSQL. Set the memory budget explicitly to fit a small container's
memory limit; the default follows the thread target rather than detecting RAM.
See DuckDB's [memory limits](https://duckdb.org/docs/current/operations_manual/limits)
and [out-of-memory guidance](https://duckdb.org/docs/current/guides/performance/oom).

The release image includes the PostgreSQL, httpfs, and aws extensions for its
embedded DuckDB version and architecture. Startup loads them without
downloading code; S3 and GCS archives need httpfs, and S3 also needs aws.
If a source-built server reports a missing extension, run
`make duckdb-extensions` and set `BENCHDB_DUCKDB_EXTENSION_DIR` to
`.cache/duckdb/extensions` using an absolute path. The `admin alerts evaluate`
command also needs the same data directory, extension directory, and
`BENCHDB_ARCHIVE_*` settings as the server.
Separate server and admin processes each have their own resource budget.

The read-only clone harness requires a clone with the current migrations and its
matching archive copy. Set `BENCHDB_PROD_CLONE_DATA_DIR` explicitly when using
`scripts/prod_clone_compat.sh`; it does not migrate an older clone.
Its sample selection, SQL timings, row counts, and query plans still read
PostgreSQL directly. They do not cover Parquet rows after eviction, so the
harness cannot establish complete post-archive correctness or performance.

### Recover staging files after a crash

Before the local archive renames a new file into `data/` or `catalog/`, it
writes the bytes to a `.objectstore-*` staging file in the same directory. A
publisher that crashes mid-copy can leave that file behind. Staging files are
not archive objects: no manifest entry refers to them, they never appear in
queries, and they only use volume space.

BenchDB removes them for you:

- At the start of each maintenance cycle, the worker holds archive maintenance
  ownership. No BenchDB publisher can run against the dataset while it does.
  The worker removes every `.objectstore-*` file under the local archive
  directory and logs the count and bytes. A cycle that finds none logs nothing.
- It never removes a file because of its age. A slow upload is not an abandoned
  one.
- It runs while `BENCHDB_ARCHIVE_RETENTION` is unset. Retention governs archive
  objects, not publisher scratch files.
- Ownership covers BenchDB publishers only. Do not point other tools that write
  files into the archive directory at it.

For a stopped deployment, run the same step by hand:

```bash
benchdb admin archive recover-staging
```

The command needs `BENCHDB_DB_URL`, `BENCHDB_DATA_DIR`, and the server's
`BENCHDB_ARCHIVE_URL`, if any. It does not start
DuckDB or create any file, so it works when crashed uploads have filled the
volume. It refuses a directory that belongs to a different database. It prints
`Staging files removed` and `Bytes reclaimed`. If another process holds
maintenance ownership, it removes nothing and exits with an error. Stop the
server and any other process that publishes into the directory, then run it
again. Do not delete `.objectstore-*` files by hand while any such process runs.

S3 and GCS archives skip this step, and the command refuses them. Their
providers stage uploads themselves, and BenchDB's own stage files stay in
`BENCHDB_DATA_DIR`, where maintenance removes them.

### Abort incomplete S3 uploads

When S3 archive storage becomes available, its bucket needs a lifecycle rule
that aborts incomplete multipart uploads under the archive prefix. The storage
client aborts a failed upload with the publication's remaining context, so a
canceled or expired publication can leave uploaded parts behind. S3 keeps and
bills those parts until the upload is aborted, and the **Storage** page cannot
count them.

```json
{
  "Rules": [
    {
      "ID": "abort-incomplete-benchdb-archive-uploads",
      "Status": "Enabled",
      "Filter": { "Prefix": "benchdb/" },
      "AbortIncompleteMultipartUpload": { "DaysAfterInitiation": 1 }
    }
  ]
}
```

Replace `benchdb/` with the archive prefix. One day is the shortest period S3
allows, and it is longer than any upload BenchDB attempts. Do not add an
expiration action: BenchDB decides when archive objects are deleted, using
`BENCHDB_ARCHIVE_RETENTION`.

### Audit the archive

Startup checks every local fact file's size, but for an S3 or GCS archive it
checks only the dataset marker. Run an audit after a restore or a transfer,
before you serve traffic:

```bash
benchdb admin archive audit
```

The audit requests the metadata of every fact file and catalog that the
database references in the configured archive. It compares each object's size,
and its revision when the receipt records one. It prints the objects checked,
the bytes they hold, and the missing and changed counts. It exits with an error
that names the first problem keys if any object is missing or changed. It
needs the same settings as the server, and it keeps cleanup from deleting
objects while it runs.

### Move the archive to new storage

`benchdb admin archive transfer` copies a stopped deployment's archive to new
storage, such as from the local volume to S3, and switches the database to it.
It is not a live migration. The destination must be an `s3://` or `gs://` URL.
To move a local archive to another directory, stop BenchDB and copy the
directory instead.

1. Stop the server, scheduled `admin` jobs, and every result publisher.
2. Take a recovery backup of PostgreSQL and the current archive from the same
   stopped deployment.
3. Check that the lookup backfill has finished. The transfer refuses an archive
   whose lookup catalogs are incomplete; let the server run maintenance until
   it finishes, then stop it again.
4. Run the transfer with the server's current settings, naming the destination:

    ```bash
    benchdb admin archive transfer --destination s3://example-bucket/benchdb \
      --destination-s3-region us-west-2
    ```

    Use `--destination-s3-endpoint` and `--destination-s3-url-style` for an
    S3-compatible service, and `--destination-gcs-credentials-file` for GCS.
    The destination must be empty. The command first writes a `transfer`
    marker that names this transfer, then copies every fact file and catalog
    that the database references, keeps their keys, and verifies each copy's
    SHA-256. When every copy is verified, it writes an `activated` marker to
    the destination, and then one database transaction switches the archive
    binding to it.
5. Set `BENCHDB_ARCHIVE_URL` and its provider settings to the destination,
   start the server, and run `benchdb admin archive audit`. Open the results
   and history pages, and check that the next maintenance cycle succeeds.

If the transfer stops, for example on a network failure, run the same command
again. It resumes the unfinished transfer. It checks that each copy an earlier
run verified is still at the destination, and copies only the rest. If the
command failed without saying whether the switch happened, run it again with
the same settings: it reads the outcome from the database. Starting a transfer
to another destination abandons the unfinished one; its partial copy stays in
the old destination for you to remove. Once the destination holds the
`activated` marker, no unfinished transfer can resume into it, because a
database restored from a backup taken during the transfer would look the same
as the original. If the switch fails after that point, or a restored database
names that destination, transfer to an empty destination instead. Like a
maintenance cycle, the command first closes upload cycles that a crashed
process left open. It fails while any process owns archive maintenance. It
refuses a destination that holds other objects, including another copy of this
archive, such as the prefix that a restored database came from.

The transfer never deletes the source archive. Backups of the database taken
before the switch name the source and still need it. Keep the source until no
such backup remains in your restore window, then remove it yourself.

Changing `BENCHDB_ARCHIVE_URL` back is not a rollback. After the server writes
to the destination, the source lacks those results, and the database refuses
the old URL. To go back, restore the matching database and source backup, or
transfer again while stopped.

### Restore a backup of a remote archive

A database backup of a remote archive is useful only with the archive objects
it references. Cleanup keeps retired objects for `BENCHDB_ARCHIVE_RETENTION`,
so a point-in-time restore inside that window finds them.

1. Unset `BENCHDB_ARCHIVE_RETENTION` on every process that still runs against
   the archive, so that cleanup pauses. Keep it unset until the restored
   deployment is validated.
2. For an in-place restore, stop the original server and every publisher
   before the restored database uses the archive.
3. Restore PostgreSQL, start one process with the archive settings the restored
   database names, and run `benchdb admin archive audit` before you serve.
4. For a clone or a restore test that runs beside the original, transfer the
   restored database's archive to a new, empty prefix before you enable
   maintenance or writes. Two databases must never clean up one prefix.

A PostgreSQL dump alone is not a backup of an archived deployment: archived
measurements live only in the archive. Bucket versioning alone is not one
either, because BenchDB reads exact keys and never selects an older version.

## Serve behind a path prefix

Set `BENCHDB_INTENDED_BASE_URL=https://example.com/tools/bench` to serve the
whole application under `/tools/bench/`. The same binary then serves assets,
browser navigation, API requests, downloads, login, and API documentation at
that prefix. An unset URL, or a URL without a path, serves at `/`. You do not
need a separate frontend build for a different prefix.

Forward the complete path to BenchDB. Do not strip the prefix, and do not
redirect browsers to the internal HTTP listener. With Caddy terminating HTTPS:

```caddyfile
example.com {
    handle /tools/bench* {
        @metrics path /tools/bench/metrics /tools/bench/metrics/*
        respond @metrics 404
        reverse_proxy 127.0.0.1:8080
    }
}
```

Everything else moves under the prefix too:

- Configure CLI clients with `--server https://example.com/tools/bench`.
- Health and metrics move to `/tools/bench/api/ping` and `/tools/bench/metrics`.
- Register the OIDC callback with the same prefix, such as
  `https://example.com/tools/bench/api/auth/callback`.
- The Kubernetes deploy script derives probe, load-balancer health-check,
  metrics-deny, and ServiceMonitor paths from this URL. Render the manifests
  with the script rather than by hand.

To run the browser and CLI end-to-end checks under a prefix, use
`BENCHDB_E2E_BASE_PATH=/tools/bench make e2e`. It requires Docker.

## Schema migrations

`benchdb migrate` applies the numbered SQL migrations embedded in the binary.
Run it to completion before you start a new server version. `benchdb serve`
does not migrate or check the schema version at startup unless
`BENCHDB_INIT_SCHEMA=true`.

Apply merged migrations automatically as part of deployment, after taking a
recovery backup and retaining the previous image for rollback. They need no
separate migration approval. Unmerged or ad hoc schema changes still require
explicit operator authorization.

`benchdb migrate` takes these steps in order:

1. Connects with `BENCHDB_DB_URL` (or `DATABASE_URL`) and pings the database.
2. Takes a PostgreSQL advisory lock. A second `migrate` waits for the first to
   finish, so concurrent runs apply each migration once.
3. Refuses a database that has BenchDB tables but no `schema_migrations`
   ledger, with `existing experimental database must be exported and rebuilt
   from the current BenchDB baseline`.
   [Upgrading](upgrading.md#rebuild-a-database-from-a-pre-reset-build)
   explains the rebuild. It also refuses a ledger without BenchDB tables.
4. Refuses a ledger left dirty by a migration whose result is unknown, for
   example after a lost connection, with `database is in a dirty migration state
   at version N`.
5. Refuses a database that is newer than the binary, with `database schema
   version N is newer than this binary (expects M); upgrade BenchDB`.
6. Applies every pending migration in order and records each one in
   `schema_migrations`. On an empty database it applies all of them. When
   PostgreSQL refuses a migration, it undoes that migration, and the ledger
   returns to the version before it. Fix the cause and run the command again.
7. Checks that the database reached the binary's latest version and that key
   columns, constraints, and indexes exist, then prints
   `database schema is current`.

BenchDB has no command that runs down migrations. To undo an upgrade, restore
the backup you took before migrating; see [Upgrading](upgrading.md).

With `BENCHDB_INIT_SCHEMA=true`, `benchdb serve` runs the same migration before
it starts listening. Use that for local development only.

Some migrations re-queue stored run verdicts or benchmark statuses so the
server recomputes them under new rules. See
[Run verdicts and benchmark statuses](#run-verdicts-and-benchmark-statuses).

## Containers

`Dockerfile.server` builds the runtime image. It builds the Svelte app, embeds
it in the `benchdb` binary at `/usr/local/bin/benchdb`, and runs
`benchdb serve` on container port 8080. The same image runs schema upgrades
with `benchdb migrate`; there is no separate migration image.

Its archive directory is a Docker volume. Reuse a named volume when replacing
the container:

```bash
docker volume create benchdb-data
docker run --mount type=volume,src=benchdb-data,dst=/var/lib/benchdb \
  --env-file benchdb.env -p 8080:8080 benchdb:VERSION
```

Use your deployment's image name and version. The environment file must supply
`BENCHDB_DB_URL` for the matching database. A plain `docker run` creates an
anonymous volume, but a replacement container does not automatically reuse it;
`--rm` removes that anonymous volume. Keep the named volume and its PostgreSQL
backup together. Never remove the archive volume while retaining its database.

Pass the commit being built as
`--build-arg BENCHDB_REVISION=$(git rev-parse HEAD)`. The build context
excludes `.git`, so without this argument the image does not know its
revision. `GET /api/ping` reports the revision, and the dashboard shows its
first seven characters at the bottom of the sidebar. Released images, the
`make build-benchdb-container-image` target, and `scripts/go_deploy_runtime.sh`
already have it. `benchdb --version` prints the release and the revision.

The image is based on [distroless](https://github.com/GoogleContainerTools/distroless)
Debian and runs as UID and GID `65532`. It has no shell, package manager, or
wget, so `docker exec` and `kubectl exec` can run only `benchdb` itself. To look
at the archive files, mount the volume in another container.

The account's home directory is `/home/nonroot`. Mount shared AWS config and
credentials files in `/home/nonroot/.aws`, or point `AWS_CONFIG_FILE` and
`AWS_SHARED_CREDENTIALS_FILE` at them.

Use the built-in health command in an exec-form health check:

```yaml
healthcheck:
  test: ["CMD", "/usr/local/bin/benchdb", "health", "--server", "http://127.0.0.1:8080"]
  interval: 15s
  timeout: 10s
  retries: 10
```

`benchdb health` calls `/api/ping` and prints `ok`. `--server` defaults to
`http://127.0.0.1:8080` and must include any path prefix. `--timeout` defaults
to `5s`. The command reads no database or auth settings. It fails on a non-200
response, a body over 4 KiB, or a status other than `ok`.

`/api/ping` checks only that the process is serving. It does not query
Postgres, so probes built on it do not restart pods during database pressure.
Gate server startup on the migration step separately.

### Local container testing

```bash
make server-container-smoke
make server-container-up
make server-container-down
```

`server-container-smoke` builds the image, starts it with Postgres, checks
`/api/ping`, `/metrics`, `/docs`, and `/`, then tears everything down. It
listens on `127.0.0.1:18080`; override `SERVER_CONTAINER_SMOKE_HOST_PORT` and
`SERVER_CONTAINER_SMOKE_URL` together if that port is taken.

`server-container-up` publishes `127.0.0.1:8080`. Override
`DCOMP_BENCHDB_SERVER_HOST_PORT` if that port is in use. Its compose file sets
`BENCHDB_INIT_SCHEMA` and `BENCHDB_SEED` and disables write auth by default, so
use it only on your own machine.

The [contributing guide](contributing.md) lists the build, test,
and code-generation commands for development.

## Releases and CI

Maintainers publish releases from commits on `main` that passed CI. Each stable
release `vX.Y.Z` has:

- the server image `ghcr.io/kenn-io/benchdb:X.Y.Z` for `linux/amd64` and
  `linux/arm64`. The image version has no `v`. The `stable` tag follows the newest
  stable release.
- a [GitHub release](https://github.com/kenn-io/benchdb/releases) with notes, one
  `benchdb` archive for each of Linux, macOS, and Windows on amd64 and arm64, and
  `SHA256SUMS`.

Pin deployments to the image digest. To look it up:

```bash
docker buildx imagetools inspect ghcr.io/kenn-io/benchdb:X.Y.Z
```

Use the archives for the command line. They hold only the `benchdb` program,
without the DuckDB extensions that a server needs, so run servers from the image.

On amd64 Linux and Windows, a release needs a processor with AVX2, which Intel
added in 2013 and AMD in 2015. On an older one, `benchdb` stops with `Illegal
instruction`.

A release does not migrate live installs.

Release builds use the `oci-amd64` and `oci-arm64` targets in `docker-bake.hcl`.
Pull requests that change the image build the same targets and load the packaged
DuckDB extensions, without publishing anything.

Continuous integration runs `.github/workflows/ci.yml`. Its jobs cover Go,
web, docs, dashboard screenshots, code-generation drift, binary builds, the
server container, deploy manifests, workflow linting, and end-to-end tests.

## Umbrel deployment

For a fresh install, derive stable credentials from the installation seed with
Umbrel's `exports.sh`. Give each secret its own identifier, and never change
those identifiers across upgrades:

```bash
export APP_BENCHDB_POSTGRES_PASSWORD="$(derive_entropy "benchdb-postgres-password")"
export APP_BENCHDB_API_TOKEN="$(derive_entropy "benchdb-api-token")"
```

Compose passes the password to Postgres and builds BenchDB's connection URL
from it. Derived passwords are hexadecimal, so they need no URL escaping. This
example shows only the application services. Keep the app store's normal
proxy and network settings, and pin `APP_BENCHDB_IMAGE` to a published image
digest:

```yaml
services:
  db:
    image: postgres:15.2-alpine
    user: postgres
    environment:
      POSTGRES_USER: benchdb
      POSTGRES_DB: benchdb
      POSTGRES_PASSWORD: "${APP_BENCHDB_POSTGRES_PASSWORD:?required}"
    volumes:
      - "${APP_DATA_DIR}/db:/var/lib/postgresql/data"
    healthcheck:
      test: ["CMD", "pg_isready", "-U", "benchdb"]
      interval: 5s
      timeout: 5s
      retries: 20
  migrate:
    image: "${APP_BENCHDB_IMAGE:?pin a published image digest}"
    entrypoint: ["/usr/local/bin/benchdb", "migrate"]
    environment:
      BENCHDB_DB_URL: "postgres://benchdb:${APP_BENCHDB_POSTGRES_PASSWORD:?required}@db:5432/benchdb?sslmode=disable"
    depends_on:
      db:
        condition: service_healthy
    restart: "no"
  server:
    image: "${APP_BENCHDB_IMAGE:?pin a published image digest}"
    environment:
      BENCHDB_DB_URL: "postgres://benchdb:${APP_BENCHDB_POSTGRES_PASSWORD:?required}@db:5432/benchdb?sslmode=disable"
      BENCHDB_API_TOKEN: "${APP_BENCHDB_API_TOKEN:?required}"
      BENCHDB_ADDR: ":8080"
      BENCHDB_DATA_DIR: "/var/lib/benchdb"
    volumes:
      - "${APP_DATA_DIR}/archive:/var/lib/benchdb"
    depends_on:
      migrate:
        condition: service_completed_successfully
    healthcheck:
      test: ["CMD", "/usr/local/bin/benchdb", "health"]
      interval: 15s
      timeout: 10s
      retries: 10
    restart: unless-stopped
```

The server starts only after the `migrate` service exits successfully.
Provision both database and archive directories through the normal app
package layout. Give the database directory to UID/GID `70:70` and
the archive directory to UID/GID `65532:65532`. Production
needs no custom pre-start hook, shell entrypoint, generated
`.env`, seeded config, `BENCHDB_INIT_SCHEMA`, or `BENCHDB_SEED`. For OIDC or a
path prefix, set `BENCHDB_INTENDED_BASE_URL` to the browser URL and add the
prefix to the health command's `--server` URL. You can also pass `_FILE`
secrets from mounts that UID/GID `65532:65532` can read.

An existing installation with randomly generated `.env` credentials must keep
those values when it moves to the published image. Derived credentials differ
from the existing ones, and changing the variable does not change the password
of an initialized Postgres. To switch on purpose:

1. Take a recovery backup.
2. Change the Postgres role password.
3. Update every connection URL and reporter secret together.
4. Verify the new deployment.
5. Keep the previous image and the backup as the rollback path.

Never delete the old credential file or rotate passwords implicitly during an
app update.

## Kubernetes

Kubernetes deployments use the one image built from `Dockerfile.server`. The
templates live in `k8s/`, and `scripts/go_deploy_runtime.sh` renders and
applies them. The script's deploy functions call `aws eks update-kubeconfig`
and push to ECR. Other platforms can source the script and reuse its render
functions.

Set `BENCHDB_DEPLOY_VERSION` to the immutable commit SHA or release version
before sourcing the script. Without it the script stops with an error before
it renders any image spec, so automation cannot roll out a mutable `dev` tag.

The script builds the pod's `BENCHDB_DB_URL` from the deploy inputs
`DB_USERNAME`, `DB_PASSWORD`, `DB_HOST`, `DB_PORT`, and `DB_NAME`, which are all
required. It URL-encodes the user, password, and database name and adds
`sslmode=disable`. The pod receives only `BENCHDB_DB_URL`, not the separate
fields. The runtime ConfigMap holds `BENCHDB_ADDR`,
`BENCHDB_INTENDED_BASE_URL`, and the DuckDB resource settings. Kubernetes
defaults are `BENCHDB_DUCKDB_THREADS=2`, `BENCHDB_DUCKDB_MEMORY_MB=1024`, and
`BENCHDB_DUCKDB_READERS=1`; set these deployment inputs to change the budgets.
`BENCHDB_MAINTENANCE_INTERVAL`, `BENCHDB_ARCHIVE_RETENTION`,
`BENCHDB_ANALYTICAL_READ_TIMEOUT`, `BENCHDB_ARCHIVE_URL`, the three
`BENCHDB_ARCHIVE_S3_*` settings, `BENCHDB_ARCHIVE_CATALOG_CACHE_BYTES`, and
`BENCHDB_COMMIT_GITHUB_PRIVATE_REPOSITORIES` are forwarded to the ConfigMap when supplied. Give an S3 archive's pod AWS
credentials through its service account, and a GCS archive's pod Google
credentials through workload identity; the script mounts no credentials file. The memory setting
bounds DuckDB buffers; leave additional pod memory for the server and other
allocations.

The `benchdb-secret` Secret holds exactly these settings, and no others:

- `BENCHDB_DB_URL` and `BENCHDB_API_TOKEN`;
- either the three `BENCHDB_COMMIT_GITHUB_APP_*` settings, when the GitHub App
  is configured, or `GITHUB_API_TOKEN`;
- `BENCHDB_SESSION_SECRET` and the three `BENCHDB_OIDC_*` settings, when OIDC
  is configured;
- `BENCHDB_ARCHIVE_COORDINATION_DB_URL`, when supplied, because its URL can hold
  a password.

When the GitHub App settings are present, the script stores the private key in
a separate `benchdb-github-app-key` Secret and mounts it into the pod.

The script does not forward any other server setting. To use attachment
storage, add `BENCHDB_ARTIFACT_BUCKET` and the AWS credentials for that bucket
to the Deployment yourself. Without them, attachment requests return `503`.

The script also validates the configuration before it renders the Secret:

- `BENCHDB_INTENDED_BASE_URL` must be an http(s) URL.
- OIDC needs the issuer, client id, client secret, and a
  `BENCHDB_SESSION_SECRET` of at least 32 characters.
- GitHub App settings need all three values, a readable key file, and no
  `GITHUB_API_TOKEN`.

The Go server ignores Conbench's Flask-era variables, such as `SECRET_KEY`,
`REGISTRATION_KEY`, `APPLICATION_NAME`, `BENCHMARKS_DATA_PUBLIC`,
`DISTRIBUTION_COMMITS`, and `SVS_TYPE`.

The script provides these deployment functions:

| Function | What it does |
| --- | --- |
| `build_and_push` | Builds the image with `BENCHDB_REVISION`, tags it with `BENCHDB_DEPLOY_VERSION`, and pushes it to ECR. |
| `deploy_secrets_and_config` | Applies the Secret, the optional GitHub App key Secret, and the ConfigMap. |
| `stop_serving` | Checks that the `benchdb-data` claim exists, scales the Deployment to zero, and waits for its pods to exit. |
| `run_migrations` | Calls `stop_serving`, replaces any previous `benchdb-migration` Job, and starts `benchdb migrate`. It waits up to 24 hours, stops as soon as the Job fails, and prints the Job's logs in both cases. The Job has `backoffLimit: 0`, so a failed migration is not retried. |
| `deploy` | Checks the archive claim, applies the Deployment, which restarts the server and adds one revision, then applies the Service, the ServiceMonitor when the cluster has its CRD, and the ingress on the clusters the script lists. Waits for the rollout. |
| `rollback` | Restores the previous Deployment revision, scales it to one replica, and waits for the rollout. It does not restore data or revert the schema. |

After configuring the deployment environment and provisioning `benchdb-data`,
use this order:

1. Build and publish the new image with `build_and_push`, then apply the
   configuration with `deploy_secrets_and_config`.
2. Run `stop_serving` and stop any other writers.
3. Take the recovery database backup and, for an existing archive, its matching
   volume backup. Retain the previous image reference. The helper does not
   create backups.
4. Run `run_migrations` with the new image selected, then `deploy` only if the
   migration succeeds. A failed migration leaves serving stopped.

After the backup succeeds, continue from a script that stops at the first
failure:

```bash
#!/usr/bin/env bash
set -eo pipefail
source scripts/go_deploy_runtime.sh

run_migrations
deploy
```

Stop old pods before migrating even when the schema change only re-queues
statuses: old pods would otherwise score those statuses with the old rules.
For a failed storage cutover, restore the recovery database and its matching
archive backup before running `rollback`. For the first managed-Parquet
upgrade, restore the pre-migration database with the old image. The helper
cannot recover measurements that have moved out of PostgreSQL. See
[Upgrading](upgrading.md).

`deploy` starts one replica with the `benchdb-data` volume. The Deployment uses
a `Recreate` strategy, `minReadySeconds: 15`, and
`progressDeadlineSeconds: 900`, so upgrades briefly stop serving requests.
Startup, liveness, and readiness probes all use `/api/ping` on the `http`
container port, and the Service targets that port. The load balancer health
check also uses `/api/ping`.

The server stores only a hash of the short-lived one-time CLI loopback code in
Postgres and marks it redeemed during `cli-exchange`. Pending codes remain
available across server restarts.

## Metrics

The server exposes Prometheus text metrics at `/metrics`. The endpoint sits
outside the OpenAPI document and needs no authentication, so Prometheus can
scrape it through the Kubernetes Service. The ingress template answers public
`/metrics` requests with a fixed 404. Scrape through the cluster Service, not
the internet-facing load balancer.

| Metric | Type | Meaning |
| --- | --- | --- |
| `benchdb_up` | gauge | Always `1` while the server responds. |
| `benchdb_github_unknown_commits_total` | counter | Commit enrichments in this process that fell back to unknown GitHub metadata during ingestion. |
| `benchdb_http_requests_total{method,route,status}` | counter | Requests by method, low-cardinality route, and status. Unexpected methods report as `OTHER`. |
| `benchdb_http_request_duration_seconds{method,route,status}` | summary | Request latency, as `_count` and `_sum` series. |
| `benchdb_storage_*` | gauges | Storage usage and archive maintenance progress; see [Persistent result storage](#persistent-result-storage). |
| `benchdb_storage_maintenance_failed` | gauge | `1` when the last maintenance cycle failed, excluding interruptions. |
| `benchdb_storage_maintenance_interrupted` | gauge | `1` when the last maintenance cycle was interrupted. |
| `benchdb_storage_reclamation_paused` | gauge | `1` while `BENCHDB_ARCHIVE_RETENTION` is unset and deletion of retired and orphaned files is paused. |
| `benchdb_storage_retained_bytes`, `benchdb_storage_retired_objects` | gauges | Retired files' bytes, and retired files plus orphaned uploads, awaiting deletion. |
| `benchdb_storage_volume_total_bytes`, `benchdb_storage_volume_available_bytes` | gauges | A local archive's filesystem. Omitted for S3 and GCS archives. |
| `benchdb_storage_local_volume_total_bytes`, `benchdb_storage_local_volume_available_bytes` | gauges | The working directory's filesystem. |

`benchdb_github_unknown_commits_total` is not the size of a database backlog.
It resets when the process restarts and counts only what that process saw. Use
it as an ingestion-health signal, and use
[`benchdb admin repair-commits`](#repair-unknown-commits) to find and fix the
stored rows.

The ServiceMonitor scrapes `/metrics` through the `benchdb-service-port`
Service port every 30 seconds. BenchDB ships only that ServiceMonitor. Your
cluster's Prometheus and Grafana stack is yours to run. The repository ships
no service-metrics dashboard, so build panels from the metrics above. For
benchmark statuses in Grafana, see [Grafana verdicts and benchmark history](grafana.md).

## Run verdicts and benchmark statuses

Every server process runs a background worker. It stores each run's CI
attention verdict in `run_verdict` and each benchmark's status in
`benchmark_verdict`. The Runs page, which is the dashboard home, and the
Benchmarks list read these stored rows instead of scoring history on each page
load. Each benchmark row also stores a total point count and a bounded set
of chart points. Counts for a selected time window come from the analytical
store, which reads both PostgreSQL and Parquet.

Result insertion, deletion, annotations, and commit repair add work to
`verdict_queue`, including writes from admin commands. Workers claim queued
keys with a two-minute lease, so abandoned work can resume after a restart. A
key that fails stays queued and is retried when its lease ends.

- A run gets one verdict per repository it has results in.
- A benchmark gets one row per machine.
- The worker evaluates a run once its results have stopped changing for 15
  seconds.
- Each pull-request verdict records what it read: every default-branch
  commit its baseline search examined, from the run's recorded base or fork
  point, and the chosen baseline's commit time, which caps its lookback
  history. A default-branch result written or deleted on an examined commit
  re-queues the run. New default-branch results or commits also re-queue
  runs whose history reaches the new commit time. A search stopped by
  missing ancestry, a run without a verdict, and commit repair re-queue on
  any change. Both kinds of re-queue cover runs from the last 14 days; older
  runs keep their last verdict.
- A default-branch change in a run's repository while its verdict is being
  computed keeps the run queued, so a verdict computed from the earlier
  default branch is redone rather than stored. An evaluation that starts
  while such a change is still being written waits for it.
- The Runs page queues any run it lists that has no stored verdict.
- The worker scores a benchmark within about a second after a default-branch
  result for it is written or deleted, or after a commit carrying its results
  joins or leaves the default branch.

A server whose database connection is read-only serves stored verdicts. It does
not compute or queue new ones.

Run verdicts use the rules of `benchdb ci report` with a fork-point baseline
and default thresholds. A run tagged with `base-sha` is compared against that
default-branch commit; see [baseline modes](ci-reporting.md#baseline-modes).
Default-branch runs never need attention. A run whose report the server
refuses to evaluate is marked as needing action.

A benchmark status scores each machine's latest point against the points
before it. A regression or improvement needs all of these:

- a lookback z-score beyond 2 in that direction, which puts the point outside
  the history band;
- a change of more than 2% from the history window's mean;
- at least 10 earlier results;
- the result before the latest scored the same way.

With too little history the status is insufficient.
[Browsing and comparing](browsing-and-comparing.md) describes how the
Benchmarks page shows these statuses.

Migrations that change these rules or the stored columns re-queue every stored
row they affect. Until the worker catches up, the Benchmarks list can omit a
benchmark or show it without a chart, and the page reads "Updating statuses…".

To recompute every stored run verdict by hand:

```sql
SELECT enqueue_verdict('run', run_id) FROM (SELECT DISTINCT run_id FROM run_verdict ORDER BY run_id) runs;
```

To recompute every benchmark status:

```sql
SELECT enqueue_verdict('benchmark', benchmark_id)
FROM (SELECT DISTINCT benchmark_id FROM benchmark_verdict ORDER BY benchmark_id) benchmarks;
```

## Repair unknown commits

When GitHub enrichment fails during ingestion, BenchDB still stores the result
and a minimal commit row, so a transient GitHub problem does not fail the
write. That row has only the SHA and repository. Until it is repaired, the
affected results can be missing from default-branch history, series, and CI
lookback.

`benchdb admin repair-commits` fixes those rows in place. It needs
`BENCHDB_DB_URL` and GitHub credentials, either `GITHUB_API_TOKEN` or the three
`BENCHDB_COMMIT_GITHUB_APP_*` settings. Private repositories also need
`BENCHDB_COMMIT_GITHUB_PRIVATE_REPOSITORIES`. It does not fall back to
`DATABASE_URL`. Start with a dry run, which calls GitHub and reports what it
would change without writing to the database:

```bash
export BENCHDB_DB_URL="postgres://..."
export GITHUB_API_TOKEN="..."

benchdb admin repair-commits --dry-run --format json
```

Run against a production clone first when you change flags or work through a
large backlog. A typical pass scopes to one repository, previews, then
applies:

```bash
benchdb admin repair-commits \
  --repository "https://github.com/apache/arrow" \
  --limit 500 \
  --dry-run \
  --format json

benchdb admin repair-commits \
  --repository "https://github.com/apache/arrow" \
  --limit 500 \
  --format json
```

If the JSON output contains `next_cursor`, pass it to the next run:

```bash
benchdb admin repair-commits \
  --repository "https://github.com/apache/arrow" \
  --cursor "$NEXT_CURSOR" \
  --limit 500 \
  --format json
```

| Flag | Default | Effect |
| --- | --- | --- |
| `--repository` | all | Repository URL to repair. Must match the cursor's repository. |
| `--cursor` | none | Resume from a previous run's `next_cursor`. |
| `--limit` | `100` | Maximum rows to inspect. |
| `--dry-run` | off | Report repairs without updating rows. |
| `--backfill` | off | Queue ancestry backfill for the default-branch commits that a repaired commit builds on. |
| `--backfill-timeout` | `2m` | How long to wait for queued backfill to drain before returning. |
| `--github-timeout` | `20s` | GitHub enrichment timeout. |
| `--format` | `text` | `text` or `json`. |

The command prints its summary to stdout and diagnostics to stderr. It never
prints the token or the database URL. It exits non-zero after printing the
summary in two cases. One is a backfill that hits `--backfill-timeout`, which
also sets `backfill_timed_out`. The other is a run where every GitHub attempt
failed on authentication or quota.

Repaired rows make existing results appear in history, series, and CI reports.
Nobody needs to resubmit benchmark payloads.

## Scheduled alert jobs

Alert rules run through two admin commands. Schedule both from trusted
operations automation. Evaluation needs the server's PostgreSQL database,
archive volume, and DuckDB extension directory. In Kubernetes, run it inside
the existing server pod:

```bash
kubectl exec deployment/benchdb-deployment -- benchdb admin alerts evaluate --format json
```

For a host process or a job with the archive volume mounted:

```bash
export BENCHDB_DB_URL="postgres://..."
export BENCHDB_INTENDED_BASE_URL="https://benchdb.example"
export BENCHDB_DATA_DIR="/var/lib/benchdb"
# Source builds also need BENCHDB_DUCKDB_EXTENSION_DIR.

benchdb admin alerts evaluate --format json
benchdb admin alerts deliver --channel webhook --format json
```

A separate CronJob or CI runner with only database access cannot evaluate
archived history. Run it in the server pod or mount the same persistent volume.
Archive initialization has a 30-second deadline and does not wait for a
maintenance export to finish. Separate evaluator processes consume their own
DuckDB memory and thread budget.

`evaluate` reads enabled alert rules, finds each rule's latest matching run,
classifies it with the CI report engine, and records open and resolve events
when the state changes. It needs `BENCHDB_DB_URL`. Set
`BENCHDB_INTENDED_BASE_URL` too, so stored report URLs are absolute. It does
not need `GITHUB_API_TOKEN`.

`deliver` sends stored events through one channel per run: `webhook` (the
default), `slack`, `github-check`, `github-comment`, or `email`. It records
each delivery in a durable outbox, so a rerun does not resend an event already
delivered to the same channel and target. Run it after `evaluate` from the same
scheduler. Run it on its own cadence too if a receiver is down and needs
retries. Overlapping runs are safe, because each due delivery is claimed and
leased before its request, so no event is sent twice.

| Flag | Default | Effect |
| --- | --- | --- |
| `--limit` | `100` | Maximum deliveries to queue and attempt in one run. |
| `--retry-after` | `5m` | Delay before retrying a failed delivery. Must be greater than `--timeout`; the CLI rejects anything shorter. |
| `--timeout` | `10s` | Timeout for each delivery request. |

GitHub Check and commit-comment delivery target one repository and queue only
events from alert rules for that repository. Webhook, Slack, and email are
generic channels that queue every stored alert event for the selected target.
Both commands print summaries to stdout and diagnostics to stderr, without the
database URL. [Alerting](alerting.md) documents each channel's environment
variables, payloads, and token permissions.

## Production-clone migration gate

The repository keeps a temporary, local-only gate that checks the Go server,
dashboard, and CLI against a read-only clone of an existing deployment. It is
not a normal BenchDB workflow, and its CLI command is hidden. Run it only
through `scripts/prod_clone_compat.sh`.

The helper's direct SQL diagnostics and sample discovery remain PostgreSQL-only.
They do not sample archived measurements or measure DuckDB plans. A successful
gate is not a complete validation after results have moved to Parquet.

Do not commit private infrastructure details, sample identifiers, raw
payloads, query plans, or server logs from these runs.
[Temporary production-clone migration gate](prod-clone-compatibility.md)
documents the safety model and the sanitized findings.
