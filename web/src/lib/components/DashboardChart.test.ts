import { fireEvent, render, screen } from "@testing-library/svelte";
import { afterEach, expect, it, vi } from "vitest";

import type { SectionRow } from "../dashboard/transform";
import DashboardChart from "./DashboardChart.svelte";

afterEach(() => vi.restoreAllMocks());

it("picks the release whose line is clicked where a pixel holds several commits", async () => {
  // 500 commits share 300 pixels, after 54 pixels for the axis.
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(354);
  vi.spyOn(SVGElement.prototype, "getBoundingClientRect").mockReturnValue({ left: 0, width: 354 } as DOMRect);
  const commits = Array.from({ length: 500 }, (_, i) => ({ sha: `c${i}`, timestamp: new Date(Date.UTC(2026, 0, 1, i)).toISOString(), title: "" }));
  const row: SectionRow = {
    key: "q1", label: "q1", name: "q1", unit: "s", lessIsBetter: true, now: 1, changePercent: null, changeStatus: "",
    pieces: [{ fingerprint: "fp", context: {}, steps: [], points: commits.map((_, at) => ({ at, value: 1 + at, resultId: `r${at}` })) }],
  };
  const onpick = vi.fn();
  render(DashboardChart, { props: {
    row, commits, color: "blue", height: 120, cursor: null, baseAt: null, onpoint: vi.fn(), onpick,
    releases: [250, 253].map((at) => ({ at, releases: [{ version: `v1.${at}`, sha: `c${at}`, measured: true }] })),
  } });
  const clickAt = async (clientX: number) => {
    await fireEvent.click(screen.getByRole("img"), { clientX });
    return onpick.mock.lastCall![0];
  };
  // Their lines are at 204.3 and 206.1.
  expect(await clickAt(202)).toBe(250);
  expect(await clickAt(205)).toBe(250);
  expect(await clickAt(206)).toBe(253);
  expect(await clickAt(208)).toBe(253);
  expect(await clickAt(210)).toBe(260);

  // The hint belongs to the same one.
  const hintsAt = (place: number) => [...document.querySelectorAll(".release")]
    .filter((line) => {
      const [from, size] = ["x", "width"].map((name) => Number(line.querySelector("rect")!.getAttribute(name)));
      return from! <= place && place < from! + size!;
    })
    .map((line) => line.querySelector("title")!.textContent);
  expect([202, 205, 206, 208, 210].map(hintsAt)).toEqual([["v1.250 · c250"], ["v1.250 · c250"], ["v1.253 · c253"], ["v1.253 · c253"], []]);
});
