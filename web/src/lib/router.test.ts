import { describe, expect, it } from "vitest";

import {
  DEFAULT_BROWSE_QUERY,
  dashboardHref,
  dashboardsHref,
  DEFAULT_DASHBOARD_VIEW,
  DEFAULT_TREND_QUERY,
  formatBrowseQuery,
  formatCompareQuery,
  formatHomeQuery,
  formatResultListQuery,
  formatTrendQuery,
  interceptNavClick,
  matchRoute,
  parseBrowseQuery,
  parseCIReportQuery,
  parseCompareQuery,
  parseHomeQuery,
  parseResultListQuery,
  parseTrendQuery,
  type DashboardView,
} from "./router";

describe("dashboard addresses", () => {
  const view: DashboardView = { machines: ["bench-01", "bench-02"], commits: 200, base: "abc", sort: "change", range: "same", releases: false };
  const route = (href: string) => matchRoute(href.split("?")[0]!, href.includes("?") ? `?${href.split("?")[1]}` : "");

  it("survive a round trip", () => {
    const saved = { name: "dashboard", dashboard: "db", group: null, view } as const;
    expect(route(dashboardHref(saved, saved.view))).toEqual(saved);
    const group = { repository: "https://github.com/org/repo", benchmarks: ["db-q*", "db-total"] };
    const adhoc = { name: "dashboard", dashboard: null, group, view } as const;
    expect(route(dashboardHref(adhoc, adhoc.view))).toEqual(adhoc);
    expect(route(dashboardsHref(group.repository))).toEqual({ name: "dashboards", repository: group.repository });
  });

  it("leave defaults out and fall back to them", () => {
    expect(dashboardHref({ dashboard: "db", group: null }, DEFAULT_DASHBOARD_VIEW)).toBe("/dashboards/db");
    expect(matchRoute("/dashboards/db", "?commits=0&sort=size&range=big&hardware=&hardware=m1&hardware=m1")).toMatchObject({
      view: { ...DEFAULT_DASHBOARD_VIEW, machines: ["m1"] },
    });
    expect(matchRoute("/dashboards", "?benchmarks=db-*")).toEqual({ name: "dashboards", repository: "" });
  });
});

describe("matchRoute", () => {
  it("matches the Phase-1 canonical result-entry route", () => {
    expect(matchRoute("/benchmarks/history/abc123")).toEqual({
      name: "series-leaf",
      resultId: "abc123",
      query: DEFAULT_TREND_QUERY,
    });
  });

  it("matches the by-result alias and tolerates a trailing slash", () => {
    expect(matchRoute("/series/by-result/abc123/")).toEqual({
      name: "series-leaf",
      resultId: "abc123",
      query: DEFAULT_TREND_QUERY,
    });
  });

  it("decodes a URL-encoded result id", () => {
    expect(matchRoute("/series/by-result/a%2Fb")).toEqual({
      name: "series-leaf",
      resultId: "a/b",
      query: DEFAULT_TREND_QUERY,
    });
  });

  it("returns not-found for an unknown path", () => {
    expect(matchRoute("/projects/arrow")).toEqual({ name: "not-found" });
  });

  it("returns not-found for a malformed percent-encoded id", () => {
    expect(matchRoute("/series/by-result/%E0%A4")).toEqual({ name: "not-found" });
  });
});

describe("browse route", () => {
  it("matches / as the recent-runs home", () => {
    expect(matchRoute("/")).toEqual({
      name: "home",
      query: { repository: "", q: "", offset: 0, attention: false },
    });
  });

  it("parses and formats the home repository selector", () => {
    const query = { repository: "https://github.com/apache/arrow-go", q: "", offset: 0, attention: false };
    expect(matchRoute("/", "?repository=https%3A%2F%2Fgithub.com%2Fapache%2Farrow-go")).toEqual({
      name: "home",
      query,
    });
    expect(parseHomeQuery(formatHomeQuery(query))).toEqual(query);
    expect(formatHomeQuery({ repository: "" })).toBe("");
  });

  it("keeps the needs-attention filter in the home URL", () => {
    const query = { repository: "", q: "", offset: 25, attention: true };
    expect(formatHomeQuery(query)).toBe("?offset=25&attention=1");
    expect(parseHomeQuery("?offset=25&attention=1")).toEqual(query);
    expect(parseHomeQuery("?attention=yes").attention).toBe(false);
  });

  it("matches /series as browse with default query", () => {
    expect(matchRoute("/series")).toEqual({
      name: "browse",
      query: DEFAULT_BROWSE_QUERY,
    });
  });

  it("parses filters from the search string", () => {
    expect(matchRoute("/series",
      "?q=tpch&hardware=m5&repository=https%3A%2F%2Fgithub.com%2Fo%2Fr&window=3mo&status=regressed&view=charts&sort=svs-desc&y=zero",
    )).toEqual({
      name: "browse",
      query: {
        q: "tpch", hardware: "m5", repository: "https://github.com/o/r", window: "3mo", status: "regressed",
        view: "charts", sort: "svs-desc", yAxis: "zero",
      },
    });
  });

  it("is total over junk search strings", () => {
    expect(parseBrowseQuery("?window=bogus&status=bogus&view=bogus&sort=bogus&y=bogus&unknown=x"))
      .toEqual(DEFAULT_BROWSE_QUERY);
  });

  it("formats the canonical search string omitting defaults", () => {
    expect(formatBrowseQuery(DEFAULT_BROWSE_QUERY)).toBe("");
    expect(formatBrowseQuery({ ...DEFAULT_BROWSE_QUERY, q: "tpch", window: "30d", status: "improved", view: "charts" }))
      .toBe("?q=tpch&window=30d&status=improved&view=charts");
    expect(formatBrowseQuery({ ...DEFAULT_BROWSE_QUERY, sort: "points-desc", yAxis: "zero" }))
      .toBe("?sort=points-desc&y=zero");
  });

  it("round-trips parse(format(q))", () => {
    const q = {
      q: "a b",
      hardware: "m5",
      repository: "https://github.com/o/r",
      window: "1y" as const,
      status: "insufficient" as const,
      view: "charts" as const,
      sort: "commit-desc" as const,
      yAxis: "zero" as const,
    };
    expect(parseBrowseQuery(formatBrowseQuery(q))).toEqual(q);
  });
});

describe("account route", () => {
  it("matches /account", () => {
    expect(matchRoute("/account")).toEqual({ name: "account" });
    expect(matchRoute("/account/")).toEqual({ name: "account" });
  });
});

describe("trend route", () => {
  it("preserves /series/:fingerprint with default controls", () => {
    expect(matchRoute("/series/abc123")).toEqual({
      name: "trend",
      fingerprint: "abc123",
      query: { range: { mode: "relative", days: 90 }, sigma: 2, yAxis: "zero" },
    });
  });

  it("matches /benchmarks/:benchmark with controls", () => {
    expect(matchRoute("/benchmarks/abc123", "?range=all&sigma=5&y_axis=observed")).toEqual({
      name: "benchmark-trend",
      benchmarkId: "abc123",
      query: { range: { mode: "relative", days: 0 }, sigma: 5, yAxis: "observed" },
    });
  });

  it("parses calendar and custom ranges from shareable URLs", () => {
    expect(parseTrendQuery("?range=week&date=2026-08-24").range).toEqual({
      mode: "calendar",
      unit: "week",
      anchor: "2026-08-24",
    });
    expect(parseTrendQuery("?range=custom&from=2026-08-01&to=2026-08-28").range).toEqual({
      mode: "custom",
      from: "2026-08-01",
      to: "2026-08-28",
    });
  });

  it("is total over junk control values", () => {
    expect(parseTrendQuery("?range=2026&sigma=4")).toEqual({
      range: { mode: "relative", days: 90 },
      sigma: 2,
      yAxis: "zero",
    });
    expect(parseTrendQuery("?range=custom&from=2026-08-30&to=2026-08-01").range).toEqual({
      mode: "relative",
      days: 90,
    });
  });

  it("formats the canonical search string omitting defaults", () => {
    expect(formatTrendQuery(DEFAULT_TREND_QUERY)).toBe("");
    expect(formatTrendQuery({ range: { mode: "relative", days: 0 }, sigma: 3, yAxis: "observed" })).toBe(
      "?range=all&sigma=3&y_axis=observed",
    );
  });

  it("round-trips parse(format(q))", () => {
    const queries = [
      { range: { mode: "relative", days: 30 }, sigma: 1, yAxis: "zero" },
      { range: { mode: "calendar", unit: "month", anchor: "2026-08-10" }, sigma: 2, yAxis: "observed" },
      { range: { mode: "custom", from: "2026-08-01", to: "2026-08-28" }, sigma: 5, yAxis: "zero" },
    ] as const;
    for (const query of queries) {
      expect(parseTrendQuery(formatTrendQuery(query))).toEqual(query);
    }
  });
});

describe("result route", () => {
  it("matches /results as the result list", () => {
    expect(matchRoute("/results")).toEqual({
      name: "results-list",
      query: {
        runID: "",
        batchID: "",
        runReason: "",
        earliestTimestamp: "",
        latestTimestamp: "",
      },
    });
  });

  it("parses and formats result list filters", () => {
    const q = {
      runID: "run-a",
      batchID: "batch-a",
      runReason: "nightly",
      earliestTimestamp: "2026-01-01T00:00:00Z",
      latestTimestamp: "2026-01-02T00:00:00Z",
    };
    expect(parseResultListQuery(formatResultListQuery(q))).toEqual(q);
    expect(
      matchRoute(
        "/results",
        "?run_id=run-a&batch_id=batch-a&run_reason=nightly&earliest_timestamp=2026-01-01T00%3A00%3A00Z&latest_timestamp=2026-01-02T00%3A00%3A00Z",
      ),
    ).toEqual({ name: "results-list", query: q });
  });

  it("matches /results/:id", () => {
    expect(matchRoute("/results/r42")).toEqual({ name: "result", resultId: "r42" });
  });

  it("matches the benchmark-results alias", () => {
    expect(matchRoute("/benchmark-results/r42")).toEqual({ name: "result", resultId: "r42" });
  });

  it("decodes an encoded result id", () => {
    expect(matchRoute("/results/a%2Fb")).toEqual({ name: "result", resultId: "a/b" });
  });
});

describe("run route", () => {
  it("matches /runs/:runId", () => {
    expect(matchRoute("/runs/run-42")).toEqual({ name: "run", runId: "run-42" });
  });

  it("decodes an encoded run id", () => {
    expect(matchRoute("/runs/a%2Fb")).toEqual({ name: "run", runId: "a/b" });
  });
});

describe("batch route", () => {
  it("matches /batches/:batchId", () => {
    expect(matchRoute("/batches/batch-42")).toEqual({ name: "batch", batchId: "batch-42" });
  });

  it("decodes an encoded batch id", () => {
    expect(matchRoute("/batches/a%2Fb")).toEqual({ name: "batch", batchId: "a/b" });
  });
});

describe("ci report route", () => {
  it("matches /ci/report and parses selectors", () => {
    expect(
      matchRoute(
        "/ci/report",
        "?repository=https%3A%2F%2Fgithub.com%2Fo%2Fr&commit_sha=abc&run_ids=r1,r2&baseline_run_ids=b1,b2&baseline=parent&threshold=2&threshold_z=3",
      ),
    ).toEqual({
      name: "ci-report",
      query: {
        repository: "https://github.com/o/r",
        saved: false,
        commit: "abc",
        runIDs: "r1,r2",
        baselineRunIDs: "b1,b2",
        baseline: "parent",
        threshold: "2",
        thresholdZ: "3",
      },
    });
  });

  it("is total over junk baseline values", () => {
    expect(parseCIReportQuery("?baseline=bad")).toEqual({
      saved: false,
      repository: "",
      commit: "",
      runIDs: "",
      baselineRunIDs: "",
      baseline: "",
      threshold: "",
      thresholdZ: "",
    });
  });
});

describe("compare route", () => {
  it("matches /compare with both ids and default thresholds", () => {
    expect(matchRoute("/compare", "?baseline=b1&contender=c1")).toEqual({
      name: "compare",
      query: { baseline: "b1", contender: "c1", threshold: null, thresholdZ: null },
    });
  });

  it("parses explicit thresholds", () => {
    expect(parseCompareQuery("?baseline=b1&contender=c1&threshold=2.5&threshold_z=3")).toEqual({
      baseline: "b1",
      contender: "c1",
      threshold: 2.5,
      thresholdZ: 3,
    });
  });

  it("is total: junk and non-positive thresholds fall back to null", () => {
    expect(parseCompareQuery("?threshold=abc&threshold_z=-1")).toEqual({
      baseline: "",
      contender: "",
      threshold: null,
      thresholdZ: null,
    });
  });

  it("matches a trailing slash and ignores unrelated paths", () => {
    expect(matchRoute("/compare/", "")).toEqual({
      name: "compare",
      query: { baseline: "", contender: "", threshold: null, thresholdZ: null },
    });
    expect(matchRoute("/compare/extra")).toEqual({ name: "not-found" });
  });

  it("formats the canonical search string omitting empties and nulls", () => {
    expect(
      formatCompareQuery({ baseline: "", contender: "", threshold: null, thresholdZ: null }),
    ).toBe("");
    expect(
      formatCompareQuery({ baseline: "b1", contender: "c1", threshold: null, thresholdZ: 3 }),
    ).toBe("?baseline=b1&contender=c1&threshold_z=3");
  });

  it("round-trips parse(format(q))", () => {
    const q = { baseline: "b1", contender: "c1", threshold: 2.5, thresholdZ: 3 };
    expect(parseCompareQuery(formatCompareQuery(q))).toEqual(q);
  });
});

describe("interceptNavClick", () => {
  it("intercepts only unmodified primary clicks", () => {
    expect(interceptNavClick(new MouseEvent("click", { button: 0 }))).toBe(true);
    expect(interceptNavClick(new MouseEvent("click", { button: 1 }))).toBe(false);
    expect(interceptNavClick(new MouseEvent("click", { button: 0, metaKey: true }))).toBe(false);
    expect(interceptNavClick(new MouseEvent("click", { button: 0, ctrlKey: true }))).toBe(false);
    expect(interceptNavClick(new MouseEvent("click", { button: 0, shiftKey: true }))).toBe(false);
    expect(interceptNavClick(new MouseEvent("click", { button: 0, altKey: true }))).toBe(false);
  });
});
