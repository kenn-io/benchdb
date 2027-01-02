---
type: Guide
title: Dashboards
description: Define a page of related benchmark histories in a YAML file and apply it with the CLI.
generated: {by: claude-code/claude-opus-5-6, at: "2026-12-31T23:03:00Z"}
---
# Dashboards

A dashboard shows the history of many related benchmarks on one page, such as
every query of a query suite. You define it in a YAML file and apply the file
with the `benchdb` command. No change to the server or its configuration is
needed.

![A dashboard with a total and one chart for each query](assets/screenshots/dashboard-dashboard-desktop.png)

## Create a dashboard

1. Write a file, such as `queries.yaml`:

    ```yaml
    name: queries
    title: Query suite
    repository: https://github.com/org/repo
    machines:
      - bench-01
      - bench-02
    sections:
      - title: Queries
        benchmarks:
          - queries-q*
        total: queries-total
    ```

1. Check it. This needs no server:

    ```bash
    benchdb dashboards validate queries.yaml
    ```

1. Apply it. This needs a [token that can submit results](auth-and-tokens.md):

    ```bash
    benchdb dashboards apply queries.yaml --server https://bench.example.com
    ```

The command prints the address of the page: `/dashboards/` and the name of the
dashboard. The **Dashboards** page lists all of them.

To change a dashboard, edit the file and apply it again.

## Fields

| Field | Required | Meaning |
| --- | --- | --- |
| `name` | yes | Part of the page's address. Lowercase letters, digits, and hyphens, at most 64. Applying a file replaces the dashboard with the same name. |
| `title` | no | Heading of the page. Without one, the page shows the name. |
| `description` | no | One or two sentences below the heading. |
| `repository` | yes | URL of the repository whose results the dashboard shows, as in the submitted results. |
| `machines` | no | Machine names in the order in which the page offers them, at most 20. The page opens with the first one. Without this field, the page offers every machine that has results. |
| `machine_labels` | no | What the page calls a machine instead of its name. See [Give machines a label](#give-machines-a-label). |
| `commits` | no | How many of the newest commits the page shows at first: 1 to 1000, or 500 without this field. |
| `sections` | yes | Groups of benchmarks from top to bottom, 1 to 50. |

Each section has these fields:

| Field | Required | Meaning |
| --- | --- | --- |
| `title` | yes | Heading of the section. Each section needs a different one. |
| `benchmarks` | yes | 1 to 50 benchmark names. `*` stands for any text, so `queries-q*` finds `queries-q1` and `queries-q22`. Each benchmark gets a chart. |
| `total` | no | Full name of the benchmark that sums up the section. It gets a large chart above the others. Without this field, `queries-*` uses `queries-total` if it exists. |
| `table` | no | Shows the newest results in a table instead of charts. See [Compare in a table](#compare-in-a-table). |

A name matches the `name` tag that your results submit. Upper and lower case
matter. A new benchmark whose name fits a pattern appears without a change to
the file.

Benchmarks with the same name but other tags or another unit get a chart each.
Their headings show the tags that differ.

A misspelled field is an error that names the line.

One section can show up to 500 histories for each machine. A benchmark gets
another history when its context changes, for example with a new compiler.
Histories without a result at the commits on the page do not count. If a section
finds more than 500, it asks for a longer name or fewer commits.

## Several suites on one page

Give each suite, or each size of its data, a section of its own:

```yaml
name: engine
title: Query engine
description: Both suites on the nightly machines.
repository: https://github.com/org/repo
machines: [bench-01, bench-02]
commits: 200
sections:
  - title: Analytics, 10 GB
    benchmarks: [analytics-10gb-q*]
    total: analytics-10gb-total
  - title: Analytics, 100 GB
    benchmarks: [analytics-100gb-q*]
    total: analytics-100gb-total
  - title: Loading
    benchmarks: [load-csv, load-parquet]
```

## Compare in a table

Charts show how one benchmark moved over time. A table answers other questions:
is the new release faster on every machine, and which machine is the fastest
for each query?

![Two tables: one row per machine and one per query, with a column for each release](assets/screenshots/dashboard-table-desktop.png)

Name what the rows and the columns are:

```yaml
sections:
  - title: All queries together
    benchmarks: [queries-total]
    table:
      rows: machine
      columns: run_tags.version
  - title: Each query
    benchmarks: [queries-q*]
    table:
      rows: benchmark
      columns: machine
```

| Rows or columns | What they are |
| --- | --- |
| `benchmark` | Benchmark names, with their tags. |
| `machine` | The dashboard's `machines`, all of them at once. Without that list, every machine with results. |
| `commit` | The newest measured commits, 10 without `commits`. |
| `run_tags.NAME` | The values of a run tag. |
| `tags.NAME` | The values of a benchmark's tag, such as `tags.format`. |

Each cell is the newest result for its row and column, and links to it.

- **Commits and run tags go from old to new.** Each cell shows its change from
  the result before it: green for better, red for worse, and no color below 3%.
  A change from 0 has no percentage, so the cell says **from 0**.
  The newest column also says how far it is behind the best one.
- **Machines and tags** have no order in time. Each cell gives its value as a
  multiple of the best one in its row: **3× best** is three times as long, and
  **0.25× best** is a quarter of the throughput. Machines are compared as they
  are, each with its own system and compiler. Between the values of a tag, only
  results with the same hardware and `context` as the newest one compare.
- **"new setup"** marks the first result after the hardware, the unit, or a part
  of the `context` such as the compiler changed. It does not compare with the
  one before. Without an order in time, **"other setup"** marks the results that
  do not compare with the newest one. See
  [How the history is calculated](regression-analysis.md#how-the-history-is-calculated).
  A row with such results says **best with this setup**, because one with another
  setup can be better.
- **Times** submitted in seconds and in nanoseconds compare with each other.
- **What the rows and columns leave open** gets a table of its own. With several
  benchmarks, the first section above has one table for each of them.
- A click on a column's heading sorts by it: the best first, then the worst.
  Times come before sizes and other units.

### Compare releases

A table finds the results of a release by a run tag, not by the Git tags that
[mark releases in the charts](#releases). Add one when you submit them, with any
name:

```json
"run_tags": {"version": "2.1.0"}
```

`columns: run_tags.version` then has one column for each version, in the order of
their commits. Results without this tag stay out of the table.

### Fields of a table

| Field | Required | Meaning |
| --- | --- | --- |
| `rows` | yes | See above. |
| `columns` | yes | See above. Rows and columns have to differ, and only one of them can be commits or a run tag. |
| `commits` | no | How many of the newest commits to look at, at most 1000. Without it: 10 if rows or columns are commits, 500 with a run tag, and 100 otherwise. With a run tag, only commits that have it count. |

A table can have 500 rows and 50 columns. If there are more commits or versions
than that, the newest ones stay, and rows or columns without a result in them are
left out. Below a table, the page says when older results are left out, and which
of the dashboard's `machines` have no results in it.
[`benchdb table`](cli-reference.md#benchdb-table) prints the same table as JSON,
for scripts and agents.

## Give machines a label

A machine's name often means little to a reader. `machine_labels` says what the
page shows instead:

```yaml
machines: [bench-01, bench-02]
machine_labels:
  bench-01: 16-core Xeon
  bench-02: 12-core laptop
```

The label replaces the name everywhere on the dashboard, so a screenshot or a
talk shows only the label. It does not hide the name: the page's address, other
pages, and the API still have it.

`machines` has to list every machine that gets a label. A machine without one
keeps its name. The page has to show a different name for each machine. An
address can also select a machine that `machines` does not list. If its name
equals a label, the page adds "(unlisted)" to it.

## Keep the file next to the benchmarks

Commit the file to the repository that runs the benchmarks, and apply it from CI
after a change to `main`. For example, with GitHub Actions:

```yaml
- name: Apply the dashboards
  run: benchdb dashboards apply benchmarks/dashboards/*.yaml --server "$BENCHDB_SERVER_URL"
  env:
    BENCHDB_SERVER_URL: https://bench.example.com
    BENCHDB_TOKEN: ${{ secrets.BENCHDB_TOKEN }}
```

- `apply` checks every file before it changes the first dashboard.
- Applying an unchanged file changes nothing.
- A dashboard stays when its file goes away. Remove it with
  `benchdb dashboards delete NAME`. Its benchmark results stay.
- `benchdb dashboards get NAME` prints a dashboard as YAML. Use it to start a
  file from a dashboard that already exists.

[`benchdb dashboards`](cli-reference.md#benchdb-dashboards) lists every command.

## Read the page

Each chart shows one benchmark. Its y axis runs from the lowest to the highest
value in the chart, so that small changes stay visible. All charts of a section
share the same commits from left to right.

- **The number in a chart** is the median of the newest four results. The
  percentage compares it with the start of the history shown. Changes smaller
  than 3% have no color. With fewer than five results there is no percentage.
  While you look at an older commit, the chart shows that commit's value and no
  percentage.
- **A triangle** marks a [lasting change](regression-analysis.md#lasting-changes):
  green for better, red for worse.
- **A thin line with a version** marks a [release](#releases).
- **Changes** lists the lasting changes, newest first, with links to GitHub. An
  entry names a commit only if it must be the cause: the commit before it was
  measured too. Otherwise, the entry says between which two measured commits the
  change lies, and how many commits can be the cause. The earlier of the two is
  not one of them, the later one is. To find the commit, measure those in
  between. Changes in different ranges get an entry each. Without a number,
  BenchDB does not know every commit in the range.
- **Point at a chart** to read every chart at the same commit. Click to keep
  that commit. The arrow keys then move to the next one, and links open the
  result or compare it with the one before. With the keyboard, use **Choose a
  commit** in a chart, which appears when it has the focus.
- **Measure change from here** compares with the commit you clicked instead of
  the first one. Percentages appear once there are five results from that commit
  on. If the commit is not in the range shown, the page says so and shows no
  percentages. Choose a longer range to see them again.
- **Second machine** shows two machines side by side, each with its own values
  and changes. The page never joins two machines in one line.
- **Largest change** puts the benchmarks that moved most at the top.
- **Same range** gives every chart of a section the same y range in percent.
  Use it to see which benchmarks moved more than others. A chart with zero or
  negative values has no such range. It keeps its own and says so.

A new context or machine setup starts a new line, because its values are not
comparable with the old ones. The old line stays in a pale color. Benchmarks
without a recent result are hidden until you select **Show … without recent
results**.

The address holds everything you choose, so a link shows what you see.

## Releases

The charts mark every release of the project with a thin line and its version.
**Releases** above the charts turns the lines off and on.

- **If a machine has not measured the release itself,** the line is at the next
  commit that it measured. Point at the line to see that.
- **A release from before the oldest loaded commit** has no line. Choose a longer
  range to see it.
- **If several releases share a place,** the line has the newest version and how
  many more there are, such as `v1.2.0 +2`.
- **To see what changed since a release,** click its line and select **Measure
  change from here**.

A release is a Git tag that is only a version number: `v2.1.0`, `2.1`, or
`2026.12.23`. Candidates such as `v2.1.0-rc1` and other tags do not count.
BenchDB reads the newest 500 tags from GitHub. A new release shows up within ten
minutes, when you load the page. This needs the server's
[GitHub credentials](operations.md). Without them, for a project that is not on
GitHub, and for a private one that the operator did not allow, there are no
lines and no switch.

`GET /api/releases` and [`benchdb releases`](cli-reference.md#benchdb-releases)
give the same list to scripts and agents.

## Look at a group without a file

The **Dashboards** page also lists benchmarks with similar names: five or more
in a project whose names are the same up to the last `-`, `_`, `/`, `.`, or `:`.
Select one to see it as a dashboard.

You can also write the address yourself. Repeat `benchmarks` for more names:

```text
/dashboards?repository=https://github.com/org/repo&benchmarks=queries-q*&benchmarks=queries-total
```
