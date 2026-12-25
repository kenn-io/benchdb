package service

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
)

const (
	trendCommitsDefault = 500
	trendCommitsMax     = 1000
	// maxTrendSeries bounds one request. Comparable suites have a few dozen
	// benchmarks, each with a few series.
	maxTrendSeries = 500
)

// ErrTooManySeries reports a trend request whose names match too many series.
var ErrTooManySeries = errors.New("too many series match")

// TrendQuery selects the benchmarks of one repository on one machine. Name may
// contain * for any text. Since and Until bound the commit time, and Commits
// keeps only the newest commits.
type TrendQuery struct {
	Repository string
	Hardware   string
	Name       string
	Since      *time.Time
	Until      *time.Time
	Commits    int
}

// Trends is the history of a group of benchmarks on shared commits.
type Trends struct {
	Repository string `json:"repository"`
	Hardware   string `json:"hardware"`
	// OlderCommits tells a client that a longer range has more to show.
	OlderCommits bool          `json:"older_commits" doc:"Older commits in the requested range were left out."`
	Commits      []TrendCommit `json:"commits" nullable:"false" doc:"Commits with a result in any of the series, oldest first."`
	Series       []TrendSeries `json:"series" nullable:"false" doc:"Ordered by name, then by first commit."`
}

// TrendCommit is one commit on the shared axis.
type TrendCommit struct {
	Sha       string    `json:"sha"`
	Timestamp time.Time `json:"timestamp"`
	Title     string    `json:"title" doc:"First line of the commit message."`
}

// TrendSeries is one history series. A benchmark whose context or hardware
// changed has several, and their values are not comparable.
type TrendSeries struct {
	HistoryFingerprint string         `json:"history_fingerprint"`
	Name               string         `json:"name"`
	Tags               map[string]any `json:"tags"`
	Context            map[string]any `json:"context"`
	Unit               *string        `json:"unit"`
	LessIsBetter       *bool          `json:"less_is_better"`
	Points             []TrendPoint   `json:"points" nullable:"false" doc:"One value per commit, oldest first."`
	Steps              []TrendStep    `json:"steps" nullable:"false" doc:"Changes of at least 3 percent that lasted for at least 4 commits, oldest first. Computed from the points in this response."`
}

// TrendPoint is a series' value at one commit.
type TrendPoint struct {
	Commit   int     `json:"commit" doc:"Index into commits."`
	Value    float64 `json:"value" doc:"Single value summary. Of several results for the commit, the middle one."`
	ResultID string  `json:"result_id"`
}

// TrendStep is a lasting change of a series. It happened after PreviousCommit
// and no later than Commit.
type TrendStep struct {
	Commit         int     `json:"commit" doc:"Index into commits of the first result at the new level."`
	PreviousCommit int     `json:"previous_commit" doc:"Index into commits of the last result at the old level. Any commit after it, up to and including commit, can be the cause."`
	Before         float64 `json:"before" doc:"Level before the step."`
	After          float64 `json:"after" doc:"Level after the step."`
	ChangePercent  float64 `json:"change_percent" doc:"Positive means a higher value."`
	Status         string  `json:"status" enum:"regressed,improved"`
}

// Trends returns the matching series with their lasting changes.
func (r *Reader) Trends(ctx context.Context, q TrendQuery) (*Trends, error) {
	commits := q.Commits
	if commits <= 0 {
		commits = trendCommitsDefault
	}
	commits = min(commits, trendCommitsMax)

	listed, err := r.trendSeries(ctx, q)
	if err != nil {
		return nil, err
	}
	out := &Trends{Repository: q.Repository, Hardware: q.Hardware, Commits: []TrendCommit{}, Series: []TrendSeries{}}
	if len(listed) == 0 {
		return out, nil
	}
	fingerprints := make([]string, len(listed))
	for i, row := range listed {
		fingerprints[i] = row.HistoryFingerprint
	}
	until := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	if q.Until != nil {
		until = *q.Until
	}
	history, err := r.store.SelectHistoryForFingerprintsAsOf(ctx, fingerprints, until)
	if err != nil {
		return nil, fmt.Errorf("select trend history: %w", err)
	}
	if q.Since != nil {
		history = slices.DeleteFunc(history, func(row storage.HistoryRow) bool {
			return row.CommitTimestamp == nil || row.CommitTimestamp.Before(*q.Since)
		})
	}
	var position map[string]int
	out.Commits, out.OlderCommits, position = trendCommits(history, commits)
	byFingerprint := groupMembersByFingerprint(history)
	for _, row := range listed {
		series, err := trendSeriesFromRows(row, byFingerprint[row.HistoryFingerprint], position)
		if err != nil {
			return nil, err
		}
		if len(series.Points) > 0 {
			out.Series = append(out.Series, series)
		}
	}
	slices.SortFunc(out.Series, func(a, b TrendSeries) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Points[0].Commit, b.Points[0].Commit),
			cmp.Compare(a.HistoryFingerprint, b.HistoryFingerprint))
	})
	return out, nil
}

// trendSeries lists the series whose benchmark name matches the query.
func (r *Reader) trendSeries(ctx context.Context, q TrendQuery) ([]storage.SeriesPageRow, error) {
	parts := strings.Split(q.Name, "*")
	quoted := make([]string, len(parts))
	for i, part := range parts {
		quoted[i] = regexp.QuoteMeta(part)
	}
	name, err := regexp.Compile(`(?s)\A` + strings.Join(quoted, ".*") + `\z`)
	if err != nil {
		return nil, fmt.Errorf("compile benchmark name: %w", err)
	}
	// The store finds a substring, so it can narrow the list by one part.
	params := storage.SeriesListParams{
		Hardware: &q.Hardware, Repository: &q.Repository,
		ActiveSince: q.Since, ActiveUntil: q.Until, PageSize: listPageSizeMax,
	}
	if longest := slices.MaxFunc(parts, func(a, b string) int { return cmp.Compare(len(a), len(b)) }); longest != "" {
		params.Q = &longest
	}
	var matching []storage.SeriesPageRow
	for {
		page, err := r.store.SelectSeriesPage(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("list trend series: %w", err)
		}
		for _, row := range page {
			if name.MatchString(row.CaseName) {
				matching = append(matching, row)
			}
		}
		if len(matching) > maxTrendSeries {
			return nil, fmt.Errorf("%w: more than %d; use a longer name or a later start", ErrTooManySeries, maxTrendSeries)
		}
		if len(page) < listPageSizeMax {
			return matching, nil
		}
		last := page[len(page)-1]
		params.CursorTs, params.CursorFp = &last.LatestCommitTimestamp, &last.HistoryFingerprint
	}
}

// trendCommits returns the newest commits of the rows, oldest first, whether it
// left out older ones, and the index of each commit it kept.
func trendCommits(rows []storage.HistoryRow, limit int) ([]TrendCommit, bool, map[string]int) {
	seen := make(map[string]struct{})
	commits := []TrendCommit{}
	for _, row := range rows {
		if _, ok := seen[row.CommitSha]; ok || row.CommitTimestamp == nil {
			continue
		}
		seen[row.CommitSha] = struct{}{}
		title, _, _ := strings.Cut(row.CommitMessage, "\n")
		commits = append(commits, TrendCommit{Sha: row.CommitSha, Timestamp: *row.CommitTimestamp, Title: title})
	}
	slices.SortFunc(commits, func(a, b TrendCommit) int {
		return cmp.Or(a.Timestamp.Compare(b.Timestamp), cmp.Compare(a.Sha, b.Sha))
	})
	older := len(commits) > limit
	if older {
		commits = commits[len(commits)-limit:]
	}
	position := make(map[string]int, len(commits))
	for i, commit := range commits {
		position[commit.Sha] = i
	}
	return commits, older, position
}

func trendSeriesFromRows(listed storage.SeriesPageRow, rows []storage.HistoryRow, position map[string]int) (TrendSeries, error) {
	unit, lessIsBetter := seriesIdentityUnit(rows)
	out := TrendSeries{
		HistoryFingerprint: listed.HistoryFingerprint, Name: listed.CaseName,
		Unit: unit, LessIsBetter: lessIsBetter, Points: []TrendPoint{}, Steps: []TrendStep{},
	}
	if err := errors.Join(json.Unmarshal(listed.CaseTags, &out.Tags), json.Unmarshal(listed.ContextTags, &out.Context)); err != nil {
		return TrendSeries{}, fmt.Errorf("decode series tags: %w", err)
	}
	// Values in different units share no scale.
	if lessIsBetter == nil {
		return out, nil
	}
	for _, row := range rows {
		commit, kept := position[row.CommitSha]
		if !kept {
			continue
		}
		value, _, err := historySVS(row.Unit, row.Data)
		if err != nil {
			continue
		}
		out.Points = append(out.Points, TrendPoint{Commit: commit, Value: value, ResultID: row.ID})
	}
	out.Points = middlePointPerCommit(out.Points, *lessIsBetter)

	values := make([]float64, len(out.Points))
	for i, point := range out.Points {
		values[i] = point.Value
	}
	for _, step := range stats.Steps(values) {
		status := statusRegressed
		if (step.After < step.Before) == *lessIsBetter {
			status = statusImproved
		}
		out.Steps = append(out.Steps, TrendStep{
			Commit: out.Points[step.Index].Commit, PreviousCommit: out.Points[step.Previous].Commit,
			Before: step.Before, After: step.After, ChangePercent: (step.After/step.Before - 1) * 100, Status: status,
		})
	}
	return out, nil
}

// middlePointPerCommit keeps one point for each commit: the middle one by value,
// or the better of the two in the middle. A rerun then outvotes a bad first run,
// and the value still belongs to a result a reader can open.
func middlePointPerCommit(points []TrendPoint, lessIsBetter bool) []TrendPoint {
	slices.SortFunc(points, func(a, b TrendPoint) int {
		byValue := cmp.Compare(a.Value, b.Value)
		if !lessIsBetter {
			byValue = -byValue
		}
		return cmp.Or(cmp.Compare(a.Commit, b.Commit), byValue, cmp.Compare(a.ResultID, b.ResultID))
	})
	out := points[:0]
	for start := 0; start < len(points); {
		end := start
		for end < len(points) && points[end].Commit == points[start].Commit {
			end++
		}
		out = append(out, points[start+(end-start-1)/2])
		start = end
	}
	return out
}
