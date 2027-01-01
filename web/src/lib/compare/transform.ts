import { formatMeasurement } from "../format";
import type { ChangeTolerance, LookbackAnalysis, PairwiseAnalysis } from "../api/benchdb";
import type { SeriesStatus } from "../browse/transform";
import type { SeriesPoint } from "../series/transform";

/** verdictStatus maps the engine's lookback verdict onto the series status
 * vocabulary the badge renders, mirroring /api/series semantics: the lookback
 * z is the canonical regression call, and a null verdict is "insufficient"
 * (no baseline window), never "stable". The client maps booleans the engine
 * computed; it never derives a verdict. */
export function verdictStatus(lookback: LookbackAnalysis): SeriesStatus {
  if (lookback === null) {
    return "insufficient";
  }
  if (lookback.regression_indicated) {
    return "regressed";
  }
  if (lookback.improvement_indicated) {
    return "improved";
  }
  return "stable";
}

function indication(improvement: boolean, regression: boolean): string {
  if (regression) {
    return "regression indicated";
  }
  if (improvement) {
    return "improvement indicated";
  }
  return "within threshold";
}

/** lookbackText renders the lookback-z verdict line; null renders "n/a"
 * (no baseline commit / empty window), never a fake 0. */
export function lookbackText(lookback: LookbackAnalysis): string {
  if (lookback === null) {
    return "n/a";
  }
  return `z ${lookback.z_score.toFixed(2)} vs threshold ${lookback.z_threshold} — ${lookbackIndication(lookback)}`;
}

/** lookbackIndication explains the verdict. Outside the history band is not
 * enough: the contender must also move from its own baseline result, so say
 * which condition held a change back. */
function lookbackIndication(lookback: NonNullable<LookbackAnalysis>): string {
  if (lookback.tolerance?.within_tolerance) {
    return "within configured tolerance";
  }
  if (lookback.improvement_indicated || lookback.regression_indicated || Math.abs(lookback.z_score) <= lookback.z_threshold) {
    return indication(lookback.improvement_indicated, lookback.regression_indicated);
  }
  const fromBaseline = lookback.baseline_z_score;
  if (fromBaseline !== null && Math.abs(fromBaseline) < lookback.baseline_z_threshold) {
    return `outside the band, but within ${lookback.baseline_z_threshold}σ of its baseline (z ${fromBaseline.toFixed(2)})`;
  }
  if (fromBaseline !== null && Math.sign(fromBaseline) !== Math.sign(lookback.z_score)) {
    return `outside the band, but ${fromBaseline > 0 ? "better" : "worse"} than its baseline (z ${fromBaseline.toFixed(2)})`;
  }
  return "outside the band, but within 2% of its baseline";
}

/** pairwiseText renders the pairwise percent verdict line; null renders "n/a"
 * (zero-SVS baseline), never a fake 0. */
export function pairwiseText(pairwise: PairwiseAnalysis): string {
  if (pairwise === null) {
    return "n/a";
  }
  // Round before deriving the sign so a tiny negative change (the engine does
  // not guard -0) renders "0.0%", never "-0.0%".
  const rounded = Number(pairwise.percent_change.toFixed(1));
  const display = Object.is(rounded, -0) ? 0 : rounded;
  const signed = `${display > 0 ? "+" : ""}${display.toFixed(1)}%`;
  const ind = pairwise.tolerance?.within_tolerance ? "within configured tolerance" : indication(pairwise.improvement_indicated, pairwise.regression_indicated);
  return `${signed} vs threshold ${pairwise.percent_threshold}% — ${ind}`;
}

/** markedIndices finds the chart indices of the given result ids within the
 * series points. Ids outside the default-branch membership are simply not
 * marked — the verdicts and the side table never depend on the chart. */
export function markedIndices(points: SeriesPoint[], resultIds: string[]): number[] {
  const wanted = new Set(resultIds);
  return points.flatMap((p, i) => (wanted.has(p.resultId) ? [i] : []));
}

/** Values use the same reference as the verdict, not an unrelated pairwise baseline. */
export function toleranceText(tolerance: ChangeTolerance, unit: string | null): string {
  return `Change ${formatMeasurement(tolerance.delta, unit)} from reference ${formatMeasurement(tolerance.reference, unit)}; must exceed ${formatMeasurement(tolerance.minimum_change, unit)}.`;
}
