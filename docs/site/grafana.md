# Grafana verdicts and benchmark history

Use the Grafana dashboard to check a benchmark's current verdict and plot
default-branch measurements beside your telemetry for one machine and unit.
Click a point to investigate it in BenchDB.

BenchDB computes the [benchmark statuses](regression-analysis.md#benchmark-statuses)
(`regressed`, `improved`, `stable`, or `insufficient`). The chart shows
measurements. Changing the time range does not recalculate the verdicts.

Use a server with the [history endpoints](#api-reads) below. The dashboard
was tested with Grafana 12.3.0 and the Infinity datasource 4.1.8.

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
    - Leave the three [cursors](#pages) empty to start on the first page.
    - In **Track**, choose a benchmark by name, tags, machine and
      repository. GitHub URLs appear as `owner/repository`. Other repositories
      and all machine names appear in quotes. An empty machine name appears
      as `""`. Choose a **Unit** available in the time range.
      Shared URLs omit both selections and the points cursor.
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
| Next track cursor | The cursor for the next page of benchmark and machine pairs in **Track**. Blank on the last page. |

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

**Benchmark history** plots each result's single value summary at its
commit time. A change in context or hardware starts a separate line, even if the
machine name stays the same. The legend shows the context, unit and first
eight characters of the series fingerprint so you can distinguish hardware
changes. When several results in the same series share a millisecond,
the first by result ID stays on the line. Each additional result gets a
dot labeled with the end of its ID. Dots with identical times and values
overlap. Colors repeat after ten series. Select a series in the legend
to isolate it.

Click a dot and choose **Open in BenchDB** to see the run. An empty run ID,
`.` or `..` opens the result instead because the run has no usable URL.
For the full trend, click the benchmark name in the table. Extend the time
range to include its latest commit if the benchmark is missing there.

The selectors and verdict panels refresh separately. A new track can
take a few seconds to appear while BenchDB recomputes. If a selector
request fails, Grafana can keep an earlier selection. Check the error
and refresh before using the chart. **History page** and the chart share
one response.

## Time range

The default is the last 30 days. Choose up to 31 days at a time. Both ends
are inclusive. A rerun appears at the original commit time. Older points
remain available even if the machine's latest commit falls outside the
range and the verdict table shows **No data**.

Only default-branch results with a dated commit and a recognized unit
qualify. BenchDB skips errors and results marked `exclude_from_history`.
**No tracks** means the current repository page is empty. **No matching
units** means the selected track has no eligible unit in this range.

## Pages

Use absolute dates when paging through points. Relative dates move on
refresh and invalidate the points cursor. Copy the entire next cursor
with the cell's inspect button, paste it into the matching field, and
press Enter. A blank next cursor marks the last page.

| Copy | Paste into | What advances |
| --- | --- | --- |
| Next page cursor | Page cursor | Up to 500 verdicts, filtered by latest commit. |
| Next track cursor | Track cursor | Up to 500 benchmark and machine pairs across all dates in the repository. |
| Next points cursor | Points cursor | Up to 100 results for the selected track, unit and range, newest first. |

A result without a usable summary takes a place on the page. **0 plotted ·
more** means you can still advance. Clear **Points cursor** before changing
the track, unit or dates. Clear all cursors after changing repositories,
or to restart after a recompute. For a `422` error, check the range and
clear stale cursors.

## API reads

- The two verdict panels each call `GET /api/benchmarks`. Counting results
  can require archive reads beyond the chart's time range.
- **Track** and the status panel each read `GET /api/benchmark-tracks`
  from PostgreSQL for the choices and next cursor.
- **Unit** calls `GET /api/benchmark-points` with the opaque `track` key
  and inclusive RFC3339 `since` and `until`. **History page** adds `unit`
  and an optional `cursor` for the measurements. With no track selected
  the dashboard calls `/api/ping`.
- Each history read checks the series catalogs of all archive files with
  default-branch commits in the window, across repositories. An unreadable
  catalog makes the request fail, even if it belongs to another benchmark.
  Retry after restoring access to the catalog.
- BenchDB reads measurements only from candidate files that also contain
  the track. A page limit bounds the rows returned. The number of files
  depends on how the measurements are distributed.

BenchDB's service metrics on `/metrics` are separate. See
[Metrics](operations.md#metrics) in Operations.
