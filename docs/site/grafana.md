---
type: Guide
title: Grafana verdicts and benchmark history
description: Display BenchDB benchmark verdicts and one benchmark's history in a Grafana dashboard.
generated: {by: claude-code/claude-opus-5-6, at: "2026-12-27T21:46:40Z"}
---
# Grafana verdicts and benchmark history

Use this Grafana dashboard to check each benchmark's current verdict. It also
plots one benchmark's default-branch results on one machine, in one unit.

BenchDB computes the [benchmark statuses](regression-analysis.md#benchmark-statuses)
(`regressed`, `improved`, `stable`, or `insufficient`). The time range selects
which machines count toward a verdict. It does not recalculate any machine's
status.

Your BenchDB server must have the endpoints listed under
[API reads](#api-reads). The dashboard was tested with Grafana 12.3.0 and the
Infinity datasource 4.1.8.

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
    - Leave the two [cursors](#pages) empty to start on the first page.
    - **Track**: the benchmark and machine to plot. Each choice shows the
      benchmark name, tags, machine, and repository. GitHub URLs appear as
      `owner/repository`, and an empty machine name appears as `""`. The list
      offers machines with a commit at or after the start of the time range,
      for up to 1,000 benchmarks, starting at **Page cursor**. See
      [Pages](#pages) if a benchmark is missing.
    - **Unit**: the unit to plot. The list has the units this track used in
      the time range.

    The dashboard URL leaves out **Track**, **Unit**, and **Points cursor**,
    so anyone you send it to must choose them again.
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

The **History page** panel shows how many results are plotted and the **Next
points cursor**, which is blank on the last page.

**Benchmark history** plots each result's
[single value summary](regression-analysis.md#how-the-history-is-calculated) at
its commit time. A change in context or hardware starts a separate line, even if
the machine name stays the same.

- **Legend**: each line shows its context, its unit, the first eight characters
  of its history fingerprint, and `hw` with the last eight characters of its
  hardware ID. After a CPU swap, the fingerprint can stay the same while the
  `hw` value changes. Select a line in the legend to isolate it.
- **Repeated results**: when several results on one line share a commit time,
  to the millisecond, BenchDB's result IDs set their order. The first stays on
  the line. The second goes on a line whose label starts with `repeat 2`, the
  third on `repeat 3`, and so on. Each page of results is numbered separately.
  Dots with the same time and value overlap.
- **Colors**: they repeat after six series.

Click a dot and choose **Open in BenchDB** to see its run. If the run ID is
empty, `.`, or `..`, the link opens the result instead, because such a run has
no usable URL.
For the full trend, click the benchmark name in the table. Extend the time
range to include its latest commit if the benchmark is missing there.

The lists and panels load separately, so they can disagree briefly. A new track
can take a few seconds to appear while BenchDB recomputes. If a list fails to
load, Grafana can keep an earlier choice. Refresh once the error clears. If
**Repository** is set and the chosen track belongs to another repository,
BenchDB returns no units or points.

## Time range

The default is the last 30 days. The history panels accept at most 31 days.
Both ends are inclusive. A rerun appears at its commit's time, not the time it
ran. The chart can show older points even when the machine's latest commit is
outside the range and the verdict table leaves that machine out.

The chart includes only default-branch results with a dated commit and a unit
BenchDB recognizes. It leaves out failed results and results marked
`exclude_from_history`. **No tracks** means the **Track** list is empty.
**No matching units** means there is no track, or the chosen track has no
results to plot in this range.

## Pages

Copy the entire next cursor with the cell's inspect button, paste it into
the matching field, and press Enter. A blank next cursor marks the last
page.

| Copy | From panel | Paste into | Each page holds |
| --- | --- | --- | --- |
| Next page cursor | Status | Page cursor | Up to 500 benchmarks with a commit in the time range. |
| Next points cursor | History page | Points cursor | Up to 100 results for the chosen track, unit, and range, newest first. |

A result whose value cannot be summarized is not plotted but still counts
toward the 100. **0 plotted · more** means the next page may have points.

**Page cursor** also sets where the **Track** list starts. For a time range that
ends now, every benchmark in the table is in **Track**.

For a past range, **Track** also counts machines with commits after the range
ends. Those can fill the list's 1,000 places, or change a benchmark's status and
so its place in the order. A benchmark in the table can then be missing from
**Track**. To find it, clear **Page cursor** or set **Repository**. With
**Page cursor** clear, every table benchmark is listed if at most 1,000
benchmarks have a commit since the range starts.

The dashboard does not clear cursors for you:

- After changing the track or unit, clear **Points cursor**.
- After choosing different dates, clear **Page cursor** and **Points cursor**.
  You can keep them while a relative range such as the last 30 days moves
  forward.
- After changing the repository, clear both.
- After a recompute finishes, clear **Page cursor**, since statuses can move
  benchmarks between pages.

If a panel fails with a `422` error, check that the range is at most 31 days,
then clear the cursors.

## API reads

- The status panel and the verdict table each call `GET /api/benchmarks`. This
  can read archive files from outside the time range.
- **Track** calls `GET /api/benchmarks` with the start of the time range and no
  end. This can also read archive files.
- **Unit** calls `GET /api/benchmark-points` to list units. **History page** and
  **Benchmark history** share one more call to it for the chosen unit.

If you archive results, each `GET /api/benchmark-points` call works in two
steps:

1. It finds every archive file with a default-branch commit in the time range,
   from any repository, and reads the catalog that lists each file's series. If
   one catalog cannot be read, the request fails, even if that file holds only
   other benchmarks. Restore access to the catalog, then retry.
2. It reads measurements only from the files that contain the chosen track. The
   page size limits the rows returned, not the number of files read.

BenchDB's service metrics on `/metrics` are separate. See
[Metrics](operations.md#metrics) in Operations.
