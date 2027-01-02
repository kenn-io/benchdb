import type { TrendCommit } from "../api/benchdb";
import type { ReleaseMark } from "./transform";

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
  /** Identifies the benchmark in its section. */
  key: string;
  label: string;
  sha: string;
  /** The section's commits and readings as they are now. Another range, machine,
   * or set of benchmarks changes them while a commit is held. */
  commits: () => TrendCommit[];
  read: (sha: string) => Reading[];
  /** What each machine's charts mark at a commit, also where the benchmark has no result. */
  marks: (sha: string) => { machine: string; mark: ReleaseMark | null }[];
}

export function percent(value: number): string {
  return `${value > 0 ? "+" : value < 0 ? "−" : ""}${Math.abs(value).toFixed(Math.abs(value) < 10 ? 1 : 0)}%`;
}

export function plural(count: number, word: string): string {
  return `${count.toLocaleString()} ${word}${count === 1 ? "" : "s"}`;
}
