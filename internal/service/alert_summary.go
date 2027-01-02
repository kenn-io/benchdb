package service

import (
	"cmp"
	"math"
	"net/url"
	"slices"
	"strings"
)

// alertEventRowLimit bounds the rows an alert event keeps, so a message
// stays readable when a run regresses broadly.
const alertEventRowLimit = 5

// AlertEventSummary is the stored summary of an alert event: the report's
// counts plus enough detail for a delivery to say what changed without
// opening the report.
type AlertEventSummary struct {
	CIReportSummary
	CommitSubject string `json:"commit_subject,omitempty"`
	// Confirmed counts the benchmarks that regressed in enough consecutive
	// runs to open the rule. Regressed lists only those.
	Confirmed int             `json:"confirmed,omitempty"`
	Regressed []AlertEventRow `json:"regressed_rows,omitempty"`
}

// AlertEventRow is one regressed benchmark. A row regresses only on its
// lookback check, so Before is the mean of the recent runs it was judged
// against.
type AlertEventRow struct {
	Name          string  `json:"name"`
	Machine       string  `json:"machine"`
	Unit          string  `json:"unit"`
	Before        float64 `json:"before"`
	After         float64 `json:"after"`
	PercentChange float64 `json:"percent_change"`
	SeriesURL     string  `json:"series_url,omitempty"`
}

// newAlertEventSummary summarizes a report for an event. A non-nil confirmed
// set limits the listed rows to those benchmark series.
func newAlertEventSummary(report *CIReport, confirmed map[string]bool) AlertEventSummary {
	summary := AlertEventSummary{CIReportSummary: report.Summary, Confirmed: len(confirmed)}
	base := reportBaseURL(report.ReportURL)
	var rows []AlertEventRow
	for _, run := range report.Runs {
		if summary.CommitSubject == "" && run.Commit != nil {
			summary.CommitSubject, _, _ = strings.Cut(strings.TrimSpace(run.Commit.Message), "\n")
		}
		for _, comparison := range run.Comparisons {
			// A confirmed series is listed even when this run did not regress
			// against its own baseline, as when it matches a slow parent.
			listed := comparison.Status == CIReportRowStatusRegressed
			if confirmed != nil {
				listed = confirmed[comparison.HistoryFingerprint]
			}
			if !listed {
				continue
			}
			if row, ok := alertEventRow(comparison, base); ok {
				rows = append(rows, row)
			}
		}
	}
	slices.SortStableFunc(rows, func(a, b AlertEventRow) int {
		return cmp.Compare(math.Abs(b.PercentChange), math.Abs(a.PercentChange))
	})
	if len(rows) > alertEventRowLimit {
		rows = rows[:alertEventRowLimit]
	}
	summary.Regressed = rows
	return summary
}

func alertEventRow(comparison CIReportComparison, base string) (AlertEventRow, bool) {
	if comparison.Contender.SVS == nil ||
		comparison.Analysis == nil || comparison.Analysis.LookbackZScore == nil ||
		comparison.Analysis.LookbackZScore.Tolerance == nil {
		return AlertEventRow{}, false
	}
	row := AlertEventRow{
		Name:    comparison.Name,
		Machine: comparison.Hardware.Name,
		Before:  comparison.Analysis.LookbackZScore.Tolerance.Reference,
		After:   *comparison.Contender.SVS,
	}
	if row.Before == 0 {
		return AlertEventRow{}, false
	}
	if comparison.Unit != nil {
		row.Unit = *comparison.Unit
	}
	row.PercentChange = (row.After - row.Before) / math.Abs(row.Before) * 100
	if math.IsInf(row.PercentChange, 0) {
		return AlertEventRow{}, false // like a zero reference, no usable percentage
	}
	if base != "" && comparison.Links.Series != "" {
		row.SeriesURL = base + comparison.Links.Series
	}
	return row, true
}

func reportBaseURL(reportURL string) string {
	parsed, err := url.Parse(reportURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return ""
	}
	prefix, ok := strings.CutSuffix(strings.TrimRight(parsed.Path, "/"), "/ci/report")
	if !ok {
		return ""
	}
	return (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: prefix}).String()
}
