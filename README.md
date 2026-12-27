<p align="center">
  <img src="website/favicon.svg" width="160" height="160" alt="BenchDB logo">
</p>

<div align="center">

# BenchDB

</div>

<p align="center">
  <a href="https://go.dev"><img src="https://img.shields.io/badge/Go-1.27.5+-00ADD8?logo=go" alt="Go 1.27.5+"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-yellow.svg" alt="License: MIT"></a>
  <a href="https://benchdb.io"><img src="https://img.shields.io/badge/Docs-benchdb.io-blue" alt="Docs"></a>
  <a href="https://discord.gg/nEB7VaAnU9"><img src="https://img.shields.io/badge/Discord-Join-5865F2?logo=discord&amp;logoColor=white" alt="Discord"></a>
</p>

<p align="center">
  <a href="https://benchdb.io/docs/">Documentation</a> ·
  <a href="https://benchdb.io/docs/quickstart/">Setup Guide</a> ·
  <a href="https://benchdb.io/docs/browsing-and-comparing/">Dashboard Guide</a>
</p>

**A self-hosted server for benchmark results.**

Your benchmark harness writes JSON, the `benchdb` CLI uploads it, and BenchDB
keeps the history of each benchmark on each machine. The dashboard shows trends
and comparisons, and `benchdb ci report` tells a pull request whether it made a
benchmark slower.

<p align="center">
  <img src="https://benchdb.io/docs/assets/screenshots/dashboard-trend-desktop.png" alt="BenchDB trend page for a demo benchmark on two machines, with a chart of its history above a table of results.">
</p>

BenchDB works with benchmarks in any language that can write JSON. It does not
run or schedule benchmarks.

## What you can do

- **Record results with full context.** Each result keeps the commit, the
  run, the machine, the unit, and the raw observations, so a number stays
  explainable later.
- **Track trends per machine.** Results that share a benchmark case, context,
  machine, and repository form one series, and the dashboard shows its trends
  and comparisons.
- **Catch regressions in CI.** Each new result is scored against its series'
  history and the matching baseline run; `benchdb ci report` tells a pull
  request whether it made a benchmark slower.
- **Benchmark any language.** Anything that can write JSON can submit
  results, and a failed upload reruns from the saved files without running
  the benchmark again.

Start with the [quickstart](https://benchdb.io/docs/quickstart/), or read the
[documentation](https://benchdb.io/docs/) for the full reference.

## What a result records

A benchmark number alone cannot tell you whether a change helped. Each BenchDB
result also records the commit, the run, the machine, the unit, and the raw
observations. BenchDB groups results that share a benchmark case, context,
machine, and repository into one series. It scores each new result against that
series' history. CI reports also compare it with the matching result from a
baseline run.
[Concepts](docs/site/concepts.md) defines these terms and the status rules.

## When to use it

BenchDB fits teams that benchmark every commit or release, run benchmarks on
more than one machine, and want CI to flag regressions. If an upload fails,
rerun `benchdb results submit` on the saved files. The benchmark itself does
not have to run again.

You probably do not need it for a one-off timing on your laptop. It is not a
general metrics, logs, or tracing system.

## BenchDB and Grafana

[Grafana time-series panels](https://grafana.com/docs/grafana/latest/visualizations/panels-visualizations/visualizations/time-series/)
plot timestamped metrics from many data sources, which suits service health and
machine telemetry. Grafana can plot benchmark numbers too, but you build the
storage model, queries, and comparison rules yourself. Grafana's
[k6 integration](https://grafana.com/docs/k6/latest/results-output/grafana-dashboards/)
is one example.

BenchDB has those benchmark rules built in. It tracks commit and run identity,
keeps machines apart, selects a baseline, classifies regressions, and writes CI
reports. Use Grafana to ask what a system is doing over time. Use BenchDB to ask
whether a code change made a benchmark slower. You can run both.

The [Grafana dashboard](docs/site/grafana.md) shows BenchDB's statuses and
plots one benchmark's history on one machine.

## What is in this repository

- the Go server and `benchdb` CLI, built into one binary
- the Svelte dashboard, embedded in that binary
- PostgreSQL metadata and recent results, with older results in managed Parquet files
- the PostgreSQL schema and migrations
- the OpenAPI document and a generated Go client under `sdk/go/benchdb`

The Go module is `go.kenn.io/benchdb`. `make build` needs Go, Bun, and a C/C++
compiler and writes `bin/benchdb`. Go builds use `CGO_ENABLED=1`.
`make dev` needs Docker and starts a local server with demo data at
`http://localhost:8080`. The [quickstart](docs/site/quickstart.md) shows both.

The server requires a PostgreSQL URL in `BENCHDB_DB_URL` and a persistent local
archive directory in `BENCHDB_DATA_DIR`. `make build` downloads the matching
DuckDB PostgreSQL extension into `.cache/duckdb/extensions`; set
`BENCHDB_DUCKDB_EXTENSION_DIR` to that directory when running `bin/benchdb`.
`make dev` sets up its own archive and extensions under `var/dev-data`.
Back up the archive together with PostgreSQL. See the
[operations guide](docs/site/operations.md) for deployment and recovery
instructions.

## Development

The [development guide](docs/site/contributing.md) covers the branch workflow,
local checks, and documentation builds. Coding agents should also read
[AGENTS.md](AGENTS.md).

## Contributing

We welcome bug reports and feature requests from everyone. To protect our users'
security, we accept pull requests only from trusted collaborators, so please do
not send unsolicited ones. See [CONTRIBUTING.md](CONTRIBUTING.md) for how to
report a problem, request a feature, or become a collaborator.

## Project status

BenchDB is under active development. Its command and storage interfaces can
change before the first stable release.

## Origin

BenchDB began as an independent fork of the Go rewrite on the
`experimental-v2` branch of [Conbench](https://github.com/conbench/conbench).
We thank the Conbench contributors for that code and for the project's original
idea of language-independent continuous benchmarking.

BenchDB is now developed independently and has a different product direction.
See [NOTICE.md](NOTICE.md) and [LICENSE](LICENSE) for attribution and license
terms.
