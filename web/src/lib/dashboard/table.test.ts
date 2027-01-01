import { describe, expect, it } from "vitest";

import type { Table, TableCell, TableRow } from "../api/benchdb";
import { behindBest, DEFAULT_SORT, formatTimes, machinesWithoutResults, nextSort, orderOf, shortNames, sortRows, timesBest } from "./table";

function cell(column: number, value: number, more: Partial<TableCell> = {}): TableCell {
  return {
    column, value, unit: "s", less_is_better: true, result_id: `r${value}`, commit: 0, previous: null,
    change_percent: null, status: "none", best: false, from_best_percent: null, ...more,
  };
}
const row = (label: string, ...cells: TableCell[]): TableRow => ({ label, commit: null, cells });
const labels = (rows: TableRow[]) => rows.map((one) => one.label);

describe("sorting a table", () => {
  const rows = [row("a", cell(0, 2)), row("b", cell(1, 9)), row("c", cell(0, 1)), row("d", cell(0, 3))];

  it("puts the best value first, then the worst, and rows without a result last", () => {
    const first = nextSort(DEFAULT_SORT, 0);
    expect(labels(sortRows(rows, first))).toEqual(["c", "a", "d", "b"]);
    const second = nextSort(first, 0);
    expect(labels(sortRows(rows, second))).toEqual(["d", "a", "c", "b"]);
    expect(labels(sortRows(rows, nextSort(second, 0)))).toEqual(["a", "b", "c", "d"]);
  });

  it("keeps times apart from sizes", () => {
    const mixed = [row("5 B", cell(0, 5, { unit: "B" })), row("4 s", cell(0, 4)), row("3 B", cell(0, 3, { unit: "B" })), row("6 s", cell(0, 6)), row("none")];
    expect(labels(sortRows(mixed, { column: 0, reversed: false }))).toEqual(["4 s", "6 s", "3 B", "5 B", "none"]);
    expect(labels(sortRows(mixed, { column: 0, reversed: true }))).toEqual(["6 s", "4 s", "5 B", "3 B", "none"]);
  });

  it("says which way the values run, as the best one can be the lowest or the highest", () => {
    const rate = (value: number) => row("rate", cell(0, value, { less_is_better: false }));
    const [first, second] = [{ column: 0, reversed: false }, { column: 0, reversed: true }];
    expect([first, second].map((sort) => orderOf(rows, sort, 0))).toEqual(["ascending", "descending"]);
    expect([first, second].map((sort) => orderOf([rate(1), rate(5)], sort, 0))).toEqual(["descending", "ascending"]);
    expect(orderOf([...rows, rate(1)], first, 0)).toBe("other");
    expect(orderOf([...rows, row("size", cell(0, 1, { unit: "B" }))], first, 0)).toBe("other");
    expect(orderOf(rows, first, 1)).toBeUndefined();
    expect(orderOf(rows, DEFAULT_SORT, null)).toBeUndefined();
    expect(orderOf(rows, nextSort(DEFAULT_SORT, null), null)).toBe("descending");
  });

  it("takes the highest value for the best where higher is better", () => {
    const rates = [row("slow", cell(0, 1, { less_is_better: false })), row("fast", cell(0, 5, { less_is_better: false }))];
    expect(labels(sortRows(rates, { column: 0, reversed: false }))).toEqual(["fast", "slow"]);
  });

  it("turns the order of the names around and back", () => {
    const turned = nextSort(DEFAULT_SORT, null);
    expect(labels(sortRows(rows, turned))).toEqual(["d", "c", "b", "a"]);
    expect(nextSort(turned, null)).toEqual(DEFAULT_SORT);
  });
});

describe("the distance from the best", () => {
  it("is a multiple of the best, below 1 where higher is better", () => {
    expect(timesBest(cell(0, 3, { from_best_percent: 200 }))).toBeCloseTo(3);
    expect(timesBest(cell(0, 25, { from_best_percent: -75, less_is_better: false }))).toBeCloseTo(0.25);
    expect(timesBest(cell(0, 0, { from_best_percent: -100, less_is_better: false }))).toBeNull();
    expect(timesBest(cell(0, 1, { best: true, from_best_percent: 0 }))).toBeNull();
  });

  it("has enough digits to tell it from the best", () => {
    expect([1.04, 1.004, 1.0004, 0.996, 2.84, 129.96, 1].map(formatTimes)).toEqual(["1.04×", "1.004×", "1.0004×", "0.996×", "2.84×", "130×", "1×"]);
  });

  it("has no verdict below 3 percent", () => {
    expect(behindBest(cell(0, 1, { from_best_percent: 2.9 }))).toBeNull();
    // 3% in seconds: 0.103 is that much more than 0.1, and 1.03 than 1.
    for (const [best, value] of [[0.1, 0.103], [1, 1.03]] as const) {
      expect(behindBest(cell(0, 1, { from_best_percent: ((value - best) / best) * 100 }))).toBeCloseTo(3);
    }
    // One byte less than 3% of a terabyte.
    expect(behindBest(cell(0, 1, { from_best_percent: ((1.03e12 - 1 - 1e12) / 1e12) * 100 }))).toBeNull();
    expect(behindBest(cell(0, 1, { from_best_percent: 6 }))).toBe(6);
    expect(behindBest(cell(0, 1, { from_best_percent: -6, less_is_better: false }))).toBe(6);
  });
});

describe("machinesWithoutResults", () => {
  const table = (rows: string, columns: string, parts: Table["parts"]): Table => ({ repository: "", rows, columns, older_commits: false, commits: [], parts });
  const part = { columns: [{ label: "m2", commit: null }], rows: [row("m1")] };

  it("looks at the rows or columns of each part if they are machines", () => {
    const asked = ["m1", "m2", "m3"];
    expect(machinesWithoutResults(table("machine", "run_tags.version", [part]), asked, part)).toEqual(["m2", "m3"]);
    expect(machinesWithoutResults(table("benchmark", "machine", [part]), asked, part)).toEqual(["m1", "m3"]);
    expect(machinesWithoutResults(table("machine", "run_tags.version", [part]), asked)).toEqual([]);
  });

  it("looks at all parts if each has one machine", () => {
    const perMachine = table("benchmark", "run_tags.version", [{ ...part, machine: "m1" }, { ...part, machine: "m3" }]);
    expect(machinesWithoutResults(perMachine, ["m1", "m2", "m3"])).toEqual(["m2"]);
    expect(machinesWithoutResults(perMachine, ["m1", "m2", "m3"], perMachine.parts[0])).toEqual([]);
  });
});

describe("shortNames", () => {
  it("leaves out what all names share, up to a separator", () => {
    expect([...shortNames(["db-warm-total", "db-warm-tail", "db-cold-total"]).values()]).toEqual(["warm-total", "warm-tail", "cold-total"]);
    expect([...shortNames(["query1", "query2"]).values()]).toEqual(["query1", "query2"]);
    expect([...shortNames(["only-one"]).values()]).toEqual(["only-one"]);
    expect([...shortNames(["read rows=0", "read rows=10"]).values()]).toEqual(["read rows=0", "read rows=10"]);
    expect([...shortNames(["db-read codec=zstd-1", "db-read codec=zstd-9"]).values()]).toEqual(["read codec=zstd-1", "read codec=zstd-9"]);
    expect([...shortNames(["db-", "db-a"]).values()]).toEqual(["db-", "a"]);
    expect(shortNames([]).size).toBe(0);
  });
});
