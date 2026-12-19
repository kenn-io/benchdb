# Grafana verdicts and recent history

Use the Grafana dashboard to check a benchmark's current verdict and plot
up to five recent default-branch results from BenchDB's history preview.
Click a point to investigate it in BenchDB.

BenchDB computes the [benchmark statuses](regression-analysis.md#benchmark-statuses)
(`regressed`, `improved`, `stable`, or `insufficient`). The chart shows
measurements. Changing the time range does not recalculate the verdicts.

Tested with Grafana 12.3.0 and the Infinity datasource 4.1.8.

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
    - **Page cursor** (`cursor`): leave it empty. See
      [Pages](#pages).
    - **History**: choose a benchmark by name, tags, machine, unit and
      repository on the current page. The selection stays out of shared URLs.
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
changes. At a shared commit time, each additional result gets a separate
dot labeled with the end of its result ID. Dots with identical times and
values overlap. Select a series in the legend to isolate it.

Click a dot and choose **Open in BenchDB** to see the run. Run IDs
`.` and `..` open the result instead because browsers normalize those paths.
For the full trend, click the benchmark name in the table.

The panels and **History** selector read separately, so they can disagree
briefly. Refresh after a recompute finishes to update the verdicts and points.
If the selector fails to refresh, Grafana can keep the previous points.
Resolve the error and refresh before using the chart.

With no matching benchmarks, the table shows Grafana's **No data** message. The
status panel still shows the zero counts and whether BenchDB is recomputing.
If a request fails, check the panel's error for details.

## Pages

The table shows one page of up to 500 benchmarks per refresh. An empty
**Page cursor** shows the first page. To see the next page:

1. Copy the **Next page cursor** from the status panel. Select the text, or
   use the cell's inspect button to see and copy all of it.
2. Paste it into **Page cursor** as is and press Enter.

Repeat until **Next page cursor** is blank, which means the table shows the
last page. Clear **Page cursor** to go back to the first page.

A cursor belongs to the filters it came from. Clear **Page cursor** after you
change `repository` or the time range, and after a recompute finishes, since
statuses can move benchmarks between pages. The dashboard does not clear it
for you.

If the panels fail with a `422` error after you paste a cursor, the cursor is
incomplete or damaged. Copy it again, or clear **Page cursor**.

## Time range and limits

- A machine appears only if its latest eligible commit falls within the
  range, including both endpoints. The default is the last 30 days.
- BenchDB keeps the latest 20 preview points per benchmark and machine
  across units and contexts. Only default-branch results with a commit time
  and a usable summary qualify. BenchDB skips errored results and those
  marked `exclude_from_history`.
- The chart takes the last five in-range preview points for the chosen unit,
  breaking commit-time ties by result ID. Points without a unit are omitted.
  If no choices remain, **History** shows **No history** and the chart shows
  **No data**.
- A full refresh reads `/api/benchmarks` three times with the same filters
  and cursor, once per table and once for **History**. Each page holds up to
  500 benchmarks. The chart reads at most five `/api/benchmark-results/{id}`
  paths using Infinity list pagination, or calls `/api/ping` once for an
  empty selection. BenchDB looks up archived results by ID. These limits
  bound requests and rows, but the work per read varies with the data.
- BenchDB's service metrics on `/metrics` are separate. See
  [Metrics](operations.md#metrics) in Operations.
