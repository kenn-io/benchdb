import type { TrendCommit } from "../api/benchdb";

/** Reading is one machine's result at the commit under the cursor. */
export interface Reading {
  machine: string;
  value: number;
  unit: string | null;
  resultId: string;
  previousId: string | null;
}

/** Cursor is a commit in a section, and the benchmark whose chart it was picked in. */
export interface Cursor {
  section: string;
  label: string;
  commits: TrendCommit[];
  at: number;
  read: (at: number) => Reading[];
}

export function cursorCommit(cursor: Cursor | null): TrendCommit | null {
  return cursor?.commits[cursor.at] ?? null;
}

export function percent(value: number): string {
  return `${value > 0 ? "+" : value < 0 ? "−" : ""}${Math.abs(value).toFixed(Math.abs(value) < 10 ? 1 : 0)}%`;
}

export function plural(count: number, word: string): string {
  return `${count.toLocaleString()} ${word}${count === 1 ? "" : "s"}`;
}
