import { fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vitest";

import type { SectionRow } from "../dashboard/transform";
import DashboardChart from "./DashboardChart.svelte";

afterEach(() => vi.restoreAllMocks());

it("picks the release under the pointer, and elsewhere the commit at its place", async () => {
  // 500 commits share 300 pixels, after 54 pixels for the axis.
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(354);
  vi.spyOn(SVGElement.prototype, "getBoundingClientRect").mockReturnValue({ left: 0, width: 354 } as DOMRect);
  const commits = Array.from({ length: 500 }, (_, i) => ({ sha: `c${i}`, timestamp: new Date(Date.UTC(2026, 0, 1, i)).toISOString(), title: "" }));
  const row: SectionRow = {
    key: "q1", label: "q1", name: "q1", unit: "s", lessIsBetter: true, now: 1, changePercent: null, changeStatus: "",
    pieces: [{ fingerprint: "fp", context: {}, steps: [], points: commits.map((_, at) => ({ at, value: 1 + at, resultId: `r${at}` })) }],
  };
  const [onpoint, onpick] = [vi.fn(), vi.fn()];
  render(DashboardChart, { props: {
    row, commits, color: "blue", height: 120, cursor: null, baseAt: null, onpoint, onpick,
    releases: [250, 253].map((at) => ({ at, releases: [{ version: `v1.${at}`, sha: `c${at}`, measured: true }] })),
  } });
  // Their lines are at 204.3 and 206.1. Each takes the pointer up to the middle between them.
  const [older, newer] = [...document.querySelectorAll(".release")].map((line) => line.querySelector("rect")!);
  const end = (area: SVGRectElement) => Number(area.getAttribute("x")) + Number(area.getAttribute("width"));
  expect(end(older!)).toBeCloseTo(Number(newer!.getAttribute("x")));
  expect(end(older!)).toBeCloseTo((204.3 + 206.1) / 2);

  // By its place alone, the pointer would be at commit 253.
  await fireEvent.pointerMove(older!, { clientX: 206 });
  await fireEvent.click(older!, { clientX: 206 });
  await fireEvent.click(newer!, { clientX: 206 });
  await fireEvent.click(screen.getByRole("img"), { clientX: 210 });
  expect(onpoint.mock.calls).toEqual([[250]]);
  expect(onpick.mock.calls).toEqual([[250], [253], [260]]);
});
