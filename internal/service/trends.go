package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
)

const (
	trendCommitsDefault = 500
	trendCommitsMax     = 1000
	// trendCandidatesMax bounds the walk through the history behind one step.
	trendCandidatesMax = 1000
)

// ErrTooManySeries reports a trend request with too many series in its answer.
var ErrTooManySeries = errors.New("too many series match")

// TrendQuery selects the benchmarks of one repository on one machine. A name may
// contain * for any text. Since and Until bound the commit time, and Commits
// keeps only the newest commits.
type TrendQuery struct {
	Repository string
	Hardware   string
	Names      []string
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
	Steps              []TrendStep    `json:"steps" nullable:"false" doc:"Abrupt changes of at least 3 percent that lasted for at least 4 commits, oldest first. Computed from the points in this response."`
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
	Candidates     *int    `json:"candidates" doc:"Number of commits after previous_commit, up to and including commit. With 1, commit is the cause. Null if BenchDB does not know every commit between the two."`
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
	q.Repository = commit.NormalizeRepoURL(q.Repository)

	listed, err := r.trendSeries(ctx, q, []string{q.Hardware})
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
	history, err := r.store.SelectTrendRows(ctx, storage.TrendRowsParams{
		Fingerprints: fingerprints, Since: q.Since, Until: q.Until, Commits: commits,
		Series: r.trendSeriesLimit + 1, // one more shows that there are too many
	})
	if err != nil {
		return nil, fmt.Errorf("select trend rows: %w", err)
	}
	// A long history has many retired series, so only those with a result at the
	// chosen commits count.
	byFingerprint := groupMembersByFingerprint(history.Rows)
	if len(byFingerprint) > r.trendSeriesLimit {
		return nil, fmt.Errorf("%w: more than %d; use a longer name, a later start, or fewer commits", ErrTooManySeries, r.trendSeriesLimit)
	}
	out.OlderCommits = history.OlderCommits
	var position map[string]int
	out.Commits, position = trendCommits(history.Rows)
	for _, row := range listed {
		series, err := trendSeriesFromRows(row, byFingerprint[row.HistoryFingerprint], position)
		if err != nil {
			return nil, err
		}
		if len(series.Points) > 0 {
			out.Series = append(out.Series, series)
		}
	}
	if err := r.countCandidates(ctx, out); err != nil {
		return nil, err
	}
	slices.SortFunc(out.Series, func(a, b TrendSeries) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Points[0].Commit, b.Points[0].Commit),
			cmp.Compare(a.HistoryFingerprint, b.HistoryFingerprint))
	})
	return out, nil
}

// countCandidates finds out how many commits can be the cause of each step. The
// measured commits do not show it: those between them have no result.
func (r *Reader) countCandidates(ctx context.Context, trends *Trends) error {
	rangeOf := func(step TrendStep) storage.CommitRange {
		return storage.CommitRange{Earlier: trends.Commits[step.PreviousCommit].Sha, Later: trends.Commits[step.Commit].Sha}
	}
	wanted := make(map[storage.CommitRange]struct{})
	for _, series := range trends.Series {
		for _, step := range series.Steps {
			wanted[rangeOf(step)] = struct{}{}
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	counts, err := r.store.CountCommitsBetween(ctx, trends.Repository, slices.Collect(maps.Keys(wanted)), trendCandidatesMax)
	if err != nil {
		return fmt.Errorf("count commits behind steps: %w", err)
	}
	for _, series := range trends.Series {
		for i, step := range series.Steps {
			if count, ok := counts[rangeOf(step)]; ok {
				series.Steps[i].Candidates = &count
			}
		}
	}
	return nil
}

// trendSeries lists the series on machines, or on any without a list, whose
// benchmark name matches one of the query's.
func (r *Reader) trendSeries(ctx context.Context, q TrendQuery, machines []string) ([]storage.TrendSeriesRow, error) {
	name, err := namePattern(q.Names...)
	if err != nil {
		return nil, err
	}
	series, err := r.store.SelectTrendSeries(ctx, storage.TrendSeriesParams{
		Repository: q.Repository, Machines: machines, Since: q.Since, Until: q.Until,
	})
	if err != nil {
		return nil, fmt.Errorf("list trend series: %w", err)
	}
	return slices.DeleteFunc(series, func(row storage.TrendSeriesRow) bool { return !name.MatchString(row.CaseName) }), nil
}

// namePattern matches the names of benchmarks, in which * stands for any text.
func namePattern(names ...string) (*regexp.Regexp, error) {
	patterns := make([]string, len(names))
	for i, name := range names {
		patterns[i] = strings.ReplaceAll(regexp.QuoteMeta(name), `\*`, ".*")
	}
	pattern, err := regexp.Compile(`(?s)\A(?:` + strings.Join(patterns, "|") + `)\z`)
	if err != nil {
		return nil, fmt.Errorf("compile benchmark names: %w", err)
	}
	return pattern, nil
}

// trendCommits returns the commits of the rows, oldest first, and their indexes.
func trendCommits(rows []storage.HistoryRow) ([]TrendCommit, map[string]int) {
	seen := make(map[string]struct{})
	commits := []TrendCommit{}
	for _, row := range rows {
		if _, ok := seen[row.CommitSha]; ok || row.CommitTimestamp == nil {
			continue
		}
		seen[row.CommitSha] = struct{}{}
		commits = append(commits, TrendCommit{Sha: row.CommitSha, Timestamp: *row.CommitTimestamp, Title: row.CommitMessage})
	}
	slices.SortFunc(commits, func(a, b TrendCommit) int {
		return cmp.Or(a.Timestamp.Compare(b.Timestamp), cmp.Compare(a.Sha, b.Sha))
	})
	position := make(map[string]int, len(commits))
	for i := range commits {
		commits[i].Timestamp = safeJSONTime(commits[i].Timestamp)
		position[commits[i].Sha] = i
	}
	return commits, position
}

func trendSeriesFromRows(listed storage.TrendSeriesRow, rows []storage.HistoryRow, position map[string]int) (TrendSeries, error) {
	unit, lessIsBetter := seriesIdentityUnit(rows)
	out := TrendSeries{
		HistoryFingerprint: listed.HistoryFingerprint, Name: listed.CaseName,
		Unit: unit, LessIsBetter: lessIsBetter, Points: []TrendPoint{}, Steps: []TrendStep{},
	}
	var err error
	if out.Tags, err = jsonObject(listed.CaseTags); err != nil {
		return TrendSeries{}, fmt.Errorf("decode series tags: %w", err)
	}
	if out.Context, err = jsonObject(listed.ContextTags); err != nil {
		return TrendSeries{}, fmt.Errorf("decode series context: %w", err)
	}
	// Values in different units share no scale.
	if lessIsBetter == nil {
		return out, nil
	}
	for _, row := range rows {
		value, _, err := historySVS(row.Unit, row.Data)
		if err != nil {
			continue
		}
		out.Points = append(out.Points, TrendPoint{Commit: position[row.CommitSha], Value: value, ResultID: row.ID})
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
			Before: step.Before, After: step.After, ChangePercent: clampInf((step.After/step.Before - 1) * 100), Status: status,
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
