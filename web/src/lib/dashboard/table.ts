import type { Table, TableCell, TablePart, TableRow } from "../api/benchdb";
import { formatNumber } from "../format";
import { changeStatus } from "./transform";

/** Which column orders the rows, and whether its best value comes first. */
export interface TableSort {
  /** Null orders by the name of the row. */
  column: number | null;
  reversed: boolean;
}

export const DEFAULT_SORT: TableSort = { column: null, reversed: false };

/** nextSort is what another click on a column's heading asks for: its best value
 * first, then its worst, then the order that the server gives. */
export function nextSort(sort: TableSort, column: number | null): TableSort {
  if (sort.column !== column) return { column, reversed: column === null };
  if (!sort.reversed) return { column, reversed: true };
  return DEFAULT_SORT;
}

export function cellAt(row: TableRow, column: number): TableCell | undefined {
  return row.cells.find((cell) => cell.column === column);
}

/** sortRows orders rows by one column. Rows without a result there come last, either
 * way. Units stay together, times first, because a time and a size have no order. */
export function sortRows(rows: readonly TableRow[], { column, reversed }: TableSort): TableRow[] {
  if (column === null) return reversed ? [...rows].reverse() : [...rows];
  const rank = (row: TableRow) => {
    const cell = cellAt(row, column);
    if (cell === undefined) return null;
    return { unit: cell.unit === "s" ? "" : cell.unit, worse: cell.less_is_better ? cell.value : -cell.value };
  };
  return [...rows].sort((a, b) => {
    const [x, y] = [rank(a), rank(b)];
    if (x === null || y === null) return Number(x === null) - Number(y === null);
    return x.unit.localeCompare(y.unit) || (reversed ? y.worse - x.worse : x.worse - y.worse);
  });
}

/** orderOf is how a sorted column runs from top to bottom: "other" if its rows have
 * different units, or lower values are better in some of them and higher ones in others. */
export function orderOf(rows: readonly TableRow[], sort: TableSort, column: number | null): "ascending" | "descending" | "other" | undefined {
  if (sort.column !== column || (column === null && !sort.reversed)) return undefined;
  if (column === null) return "descending";
  const cells = rows.flatMap((row) => cellAt(row, column) ?? []);
  if (new Set(cells.map((cell) => `${cell.less_is_better} ${cell.unit}`)).size > 1) return "other";
  return (cells[0]?.less_is_better === false) === sort.reversed ? "ascending" : "descending";
}

/** isOrdered reports whether a property goes from old to new. */
export function isOrdered(property: string): boolean {
  return property === "commit" || property.startsWith("run_tags.");
}

/** propertyLabel is what people call a property: the last part of a tag, or its own name. */
export function propertyLabel(property: string): string {
  const name = property.replace(/^(run_)?tags\./, "");
  return name.charAt(0).toUpperCase() + name.slice(1);
}

/** shortNames leaves out the start that all names share, up to a separator: of
 * suite-warm-total and suite-cold-total, warm-total and cold-total stay. A label
 * with tags, such as "suite-read rows=10", keeps at least the last part of its name. */
export function shortNames(names: readonly string[]): Map<string, string> {
  const all = [...new Set(names)];
  let shared = all[0] ?? "";
  for (const name of all) while (!name.startsWith(shared)) shared = shared.slice(0, -1);
  const start = all.length < 2 ? "" : (/^[^ ]*[-/_.:]/.exec(shared)?.[0] ?? "");
  return new Map(all.map((name) => [name, name.slice(start.length) || name]));
}

/** timesBest is a cell's value as a multiple of the best one in its row, or null for
 * the best one: 3 for three times as long, and 0.25 for a quarter of the throughput. */
export function timesBest(cell: TableCell): number | null {
  if (cell.best || cell.from_best_percent === null || cell.from_best_percent <= -100) return null;
  return 1 + cell.from_best_percent / 100;
}

/** formatTimes writes a multiple with enough digits to tell it from 1. */
export function formatTimes(times: number): string {
  const distance = Math.abs(times - 1);
  return `${formatNumber(times, distance === 0 ? 1 : Math.max(3, 1 - Math.floor(Math.log10(distance))))}×`;
}

/** machinesWithoutResults lists those of machines that a part does not show, or the
 * whole table if each machine has parts of its own. */
export function machinesWithoutResults(table: Table, machines: readonly string[], part?: TablePart): string[] {
  const onAxis = table.rows === "machine" || table.columns === "machine";
  if (onAxis !== (part !== undefined)) return [];
  const shown = new Set(part === undefined
    ? table.parts.map((one) => one.machine ?? "")
    : (table.rows === "machine" ? part.rows : part.columns).map((header) => header.label));
  return machines.filter((machine) => !shown.has(machine));
}

/** behindBest is by how many percent a cell is worse than the best one of its
 * row, or null if the difference is too small to have a verdict. */
export function behindBest(cell: TableCell): number | null {
  if (cell.from_best_percent === null || changeStatus(cell.from_best_percent, cell.less_is_better) !== "regressed") return null;
  return Math.abs(cell.from_best_percent);
}
