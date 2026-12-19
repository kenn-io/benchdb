# Grafana verdicts and recent history

Use the Grafana dashboard to check a benchmark's current verdict and plot
up to 20 recent default-branch results for one machine and unit.
Click a point to investigate it in BenchDB.

BenchDB computes the [benchmark statuses](regression-analysis.md#benchmark-statuses)
(`regressed`, `improved`, `stable`, or `insufficient`). The chart shows
measurements. Changing the time range does not recalculate the verdicts.

Use a BenchDB server that provides `GET /api/benchmark-previews`. This
dashboard was tested with Grafana 12.3.0 and the Infinity datasource 4.1.8.

## Setup

1. Install the
   [Infinity datasource](https://grafana.com/grafana/plugins/yesoreyeram-infinity-datasource/)
   plugin in Grafana.
2. Add an Infinity datasource:
    - **Base URL**: the address Grafana's server uses to reach BenchDB, such
      as `http://benchdb.internal:8080`. Include any path prefix BenchDB is
      served under, and leave off the trailing slash. The dashboard adds
      the API paths below to this URL.
    - **Allowed hosts**: only that same URL.
    - **Authentication**: none. Reads need no credential. Never give Grafana a
      BenchDB API token, because every token can write results.
3. Download [`benchdb-verdicts.json`](assets/grafana/benchdb-verdicts.json) and
   import it under **Dashboards > New > Import**. Pick the Infinity datasource
   when Grafana asks for one.
4. Set the dashboard variables:
    - **BenchDB browser URL** (`benchdb_url`): the BenchDB address your browser
      uses, with any path prefix and no trailing slash. The table and chart
      use it for links.
    - **Repository** (`repository`): a repository URL to show one repository.
      Use the exact URL BenchDB stores, as shown in the Repository column.
      Leave it empty to show all.
    - **Page cursor** and **History cursor** start empty. See
      [Pages](#pages).
    - **History**: choose a benchmark by name, tags, machine, unit and
      repository on the current history page. Shared URLs omit the selection.
5. Save the dashboard.

## Keep BenchDB private

BenchDB has no read authentication of its own. Anyone who can reach its API
can read every result. Keep BenchDB on a private network, or put it behind a
proxy that checks who is asking. Grafana's server needs a route to it; Grafana
users need a route only to follow links.

## What the dashboard shows

The **status panel** sits above the table:

| Field | Meaning |
| --- | --- |
| Status | `Recomputing, statuses may change` while BenchDB has queued recompute work for the selected repository. Statuses settle within seconds. `Current` means no recompute was queued when the panel read. |
| Regressed, improved, stable, insufficient | How many benchmarks match the filters, by status. These counts cover every matching benchmark, not only the rows in the table. |
| Next page cursor | The cursor for the page after the one in the table. Blank on the last page. |
| Next history cursor | The cursor for the next page of benchmarks in **History**. Blank on the last page. |

The **verdict table** lists benchmarks in BenchDB's order, regressions first,
then by name:

| Column | Meaning |
| --- | --- |
| Benchmark | The benchmark name. It links to the BenchDB trend page. |
| Tags | The benchmark's tags as JSON. Hover over a long value, or use the cell's inspect button, to see all of it. |
| Repository | The repository URL. Long URLs show in full the same way. |
| Machines | Each machine whose latest commit is in the time range. |
| Verdict | The worst status across those machines. |
| Change machine | The machine whose latest result set the status. |
| Change % | How far that machine's latest result moved from its history mean. Positive means the value went up, whatever the unit's direction, so the sign alone does not mean a regression. Blank when units are missing or differ, or the mean is zero. |
| Unit | The result unit. Blank when units are missing or differ, and the status is then `insufficient`. |

**Recent history** plots each result's single value summary at its commit
time. A change in context or hardware starts a separate line, even if the
machine name stays the same. The legend shows the context, unit and first
eight characters of the series fingerprint so you can distinguish hardware
changes. When several results in the same series share a millisecond,
the first by result ID stays on the line. Each additional result gets a
dot labeled with the end of its ID. Dots with identical times and values
overlap. Select a series in the legend to isolate it.

Click a dot and choose **Open in BenchDB** to see the run. An empty run ID,
`.` or `..` opens the result instead because the run has no usable URL.
For the full trend, click the benchmark name in the table. Extend the time
range to include its latest commit if the benchmark is missing there.

The panels and **History** selector read separately, so they can disagree
briefly. Refresh after a recompute finishes to update the verdicts and points.
If the selector fails to refresh, Grafana can keep the previous points.
Resolve the error and refresh before using the chart.

With no matching benchmarks, the table shows Grafana's **No data** message. The
status panel still shows the zero counts and whether BenchDB is recomputing.
If a request fails, check the panel's error for details.

## Pages

The verdict table and **History** have separate pages of up to 500
benchmarks. The table filters machines by latest commit before paging.
**History** pages through the repository first, then offers machines and
units with preview points in range. Even an empty history page can have
a next page.

1. Copy **Next page cursor** for the table or **Next history cursor** for
   the chart from the status panel. Use the cell's inspect button to copy
   all of a long value.
2. Paste the value into **Page cursor** or **History cursor**, respectively,
   and press Enter. Repeat until the corresponding next cursor is blank.

Clear a cursor to return to the first page. Clear both after changing
repository or time range, or after a recompute, since statuses can move
benchmarks between pages. If a cursor causes a `422` error, clear it or
copy it again.

## Time range and limits

The default range is the last 30 days. Both ends are inclusive. The chart
checks each point's commit time, so a later commit can hide a machine in
the verdict table while its earlier points still appear in **History**.

BenchDB keeps the latest 20 eligible points per benchmark and machine
across units and contexts. Only default-branch results with a commit time
and a usable summary qualify. BenchDB skips errors and results marked
`exclude_from_history`. Moving the range back cannot recover points that
have left this preview.

**Preview limited** in the legend means the machine has history outside
its stored preview. The omitted points may be outside the selected range
or use another unit. **No matching preview** means no stored points match
on this page. In that case the limit indicator applies to the whole page.

### API reads

- The two verdict panels each read `/api/benchmarks`. Their existing counts
  can require archive reads across the page.
- **History** and the status panel each read a page of
  `/api/benchmark-previews` for the choices and next cursor. These reads
  use stored PostgreSQL previews without opening archive files.
- The chart reads the same endpoint once with `benchmark_id`, `hardware`
  and `unit`. BenchDB resolves at most 20 result IDs together, including
  indexed archived results. While archive lookups are incomplete this read
  returns `503`. Retry after indexing finishes. With no selection the chart
  calls `/api/ping` instead.

BenchDB's service metrics on `/metrics` are separate. See
[Metrics](operations.md#metrics) in Operations.
