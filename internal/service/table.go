package service

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
)

// The properties of a result that can be the rows or the columns of a table. A
// tag follows its prefix, as in run_tags.version.
const (
	PropertyBenchmark = "benchmark"
	PropertyMachine   = "machine"
	PropertyCommit    = "commit"
	propertyTag       = "tags."
	propertyRunTag    = "run_tags."

	maxPropertyLength = 200

	// A commit axis shows this many commits unless the query says otherwise.
	tableCommitColumns = 10
	// Without an axis of time a cell has the newest result, looked for in this many commits.
	tableCommitsBehind = 100

	maxTableParts   = 50
	maxTableRows    = 500
	maxTableColumns = 50
)

// ErrTableTooLarge reports a table with too many rows, columns, or parts.
var ErrTableTooLarge = errors.New("the table is too large")

// TableQuery selects results of one repository and the two properties that lay
// them out. Without Machines, every machine with results counts.
type TableQuery struct {
	Repository string
	Machines   []string
	Names      []string
	Rows       string
	Columns    string
	Since      *time.Time
	Until      *time.Time
	Commits    int
}

// Table lays results out by two of their properties. What the two leave open
// becomes a part of its own, so a cell never mixes two benchmarks or machines.
type Table struct {
	Repository   string        `json:"repository"`
	Rows         string        `json:"rows" doc:"The property that the rows have, as in the request."`
	Columns      string        `json:"columns" doc:"The property that the columns have, as in the request."`
	OlderCommits bool          `json:"older_commits" doc:"Older commits in the requested range were left out."`
	Commits      []TrendCommit `json:"commits" nullable:"false" doc:"The commits that the table looked at, oldest first."`
	Parts        []TablePart   `json:"parts" nullable:"false" doc:"One table for each benchmark, unless rows or columns are benchmarks, and for each machine, unless they are machines."`
}

// TablePart is one table. Benchmark and Machine say what all of its cells share.
type TablePart struct {
	Benchmark string        `json:"benchmark,omitempty" doc:"The benchmark of all cells, with its tags. Empty if rows or columns are benchmarks."`
	Machine   string        `json:"machine,omitempty" doc:"The machine of all cells. Empty if rows or columns are machines."`
	Columns   []TableHeader `json:"columns" nullable:"false" doc:"Commits and run tags from old to new, benchmarks and machines in the order of the request, everything else by name."`
	Rows      []TableRow    `json:"rows" nullable:"false" doc:"Ordered like the columns."`
}

// TableHeader names a row or a column.
type TableHeader struct {
	Label  string `json:"label"`
	Commit *int   `json:"commit" doc:"For a commit or a run tag, the newest commit with it: an index into commits. Null for everything else."`
}

// TableRow is one row. Its cells name their column, so a missing result is a
// missing cell. In a list with gaps, some clients would read a gap as zero.
type TableRow struct {
	TableHeader
	Cells []TableCell `json:"cells" nullable:"false" doc:"The columns that have a result, from left to right."`
}

// TableCell is the newest result for its row and column, with what a reader
// compares it with: the column before it and the best one in its row.
type TableCell struct {
	Column       int     `json:"column" doc:"Index into columns."`
	Value        float64 `json:"value" doc:"Single value summary. Of several results for the commit, the middle one. Times are in seconds, also if they were submitted in nanoseconds."`
	Unit         string  `json:"unit"`
	LessIsBetter bool    `json:"less_is_better"`
	ResultID     string  `json:"result_id"`
	Commit       int     `json:"commit" doc:"Index into commits."`

	Previous      *int     `json:"previous" doc:"Column of the result before this one in the row, if the columns are commits or a run tag. Null for the first one."`
	ChangePercent *float64 `json:"change_percent" doc:"Change since the previous column. Positive means a higher value. Null without one, if the setup changed in between, or if the previous value is 0."`
	Status        string   `json:"status" enum:"regressed,improved,unchanged,setup_changed,none" doc:"What the change means. unchanged: less than 3 percent. setup_changed: the context, the hardware, or the unit is not that of the previous column, or of the newest result in the row if the columns have no order in time, so the two do not compare. none: there is no previous column, or the columns have no order in time."`

	Best            bool     `json:"best" doc:"No comparable cell in the row is better. Over time, cells of the same history series compare, between tags those with the same hardware and context, and between machines all of them."`
	FromBestPercent *float64 `json:"from_best_percent" doc:"Difference from the best comparable cell in the row. Positive means a higher value. Null if the row has no second one, or if the best value is 0."`

	setup string // cells with the same one compare
	age   int    // 0 is the newest result of the table
}

// tableEntry is one result with everything that can place it in a table.
type tableEntry struct {
	point       TrendPoint
	unit        string
	less        bool
	fingerprint string
	benchmark   string // the case name
	asked       int    // which of the requested names it matches first
	tags        map[string]any
	setup       string // the hardware and the context
	machine     string
	runTag      string
	age         int       // 0 is the newest entry
	measuredAt  time.Time // when the newest of the series' results for its place was measured
}

// Table returns the results that q selects, laid out by its two properties.
func (r *Reader) Table(ctx context.Context, q TableQuery) (*Table, error) {
	if err := checkTableProperties(q.Rows, q.Columns); err != nil {
		return nil, err
	}
	q.Repository = commit.NormalizeRepoURL(q.Repository) // as results store it
	out := &Table{Repository: q.Repository, Rows: q.Rows, Columns: q.Columns, Commits: []TrendCommit{}, Parts: []TablePart{}}
	machines := q.Machines
	if len(machines) == 0 {
		machines = nil // every machine
	}
	series, err := r.trendSeries(ctx, TrendQuery{Repository: q.Repository, Names: q.Names, Since: q.Since, Until: q.Until}, machines)
	if err != nil {
		return nil, err
	}
	asked := make([]*regexp.Regexp, len(q.Names))
	for i, name := range q.Names {
		if asked[i], err = namePattern(name); err != nil {
			return nil, err
		}
	}
	listed := make(map[string]tableEntry, len(series))
	for _, row := range series {
		entry := tableEntry{
			fingerprint: row.HistoryFingerprint, benchmark: row.CaseName, setup: row.HardwareHash + "\x00" + string(row.ContextTags), machine: row.HardwareName,
		}
		entry.asked = slices.IndexFunc(asked, func(name *regexp.Regexp) bool { return name.MatchString(row.CaseName) })
		if err := json.Unmarshal(row.CaseTags, &entry.tags); err != nil {
			return nil, fmt.Errorf("decode benchmark tags: %w", err)
		}
		// Without a tag that is an axis it has no place, and must not use up the limits.
		if hasTag(entry.tags, q.Rows) && hasTag(entry.tags, q.Columns) {
			listed[row.HistoryFingerprint] = entry
		}
	}
	if len(listed) == 0 {
		return out, nil
	}
	history, err := r.store.SelectTrendRows(ctx, storage.TrendRowsParams{
		Fingerprints: slices.Sorted(maps.Keys(listed)), RunTag: runTagOf(q.Rows, q.Columns),
		Since: q.Since, Until: q.Until, Commits: tableCommits(q), Series: r.trendSeriesLimit + 1,
	})
	if err != nil {
		return nil, fmt.Errorf("select table rows: %w", err)
	}
	byFingerprint := groupMembersByFingerprint(history.Rows)
	if len(byFingerprint) > r.trendSeriesLimit {
		return nil, fmt.Errorf("%w: more than %d; use a longer name, a later start, or fewer commits", ErrTooManySeries, r.trendSeriesLimit)
	}
	var position map[string]int
	out.Commits, position = trendCommits(history.Rows)
	entries := tableEntries(listed, byFingerprint, position)
	parts, trimmed, err := layOut(q, machines, out.Commits, entries)
	if err != nil {
		return nil, err
	}
	out.Parts, out.OlderCommits = parts, history.OlderCommits || trimmed
	return out, nil
}

// checkTableProperties reports whether a table can have these rows and columns.
func checkTableProperties(rows, columns string) error {
	for _, side := range []struct{ name, property string }{{"rows", rows}, {"columns", columns}} {
		tag, isTag := strings.CutPrefix(side.property, propertyTag)
		if !isTag {
			tag, isTag = strings.CutPrefix(side.property, propertyRunTag)
		}
		known := slices.Contains([]string{PropertyBenchmark, PropertyMachine, PropertyCommit}, side.property)
		if !known && (!isTag || strings.TrimSpace(tag) == "" || len(tag) > maxPropertyLength) {
			return &ValidationError{Message: fmt.Sprintf(
				"%s must be benchmark, machine, commit, tags.NAME, or run_tags.NAME; got %q", side.name, side.property)}
		}
	}
	if slices.Contains([]string{rows, columns}, propertyTag+"name") {
		return &ValidationError{Message: "tags.name is the benchmark's name; write benchmark instead"}
	}
	if rows == columns {
		return &ValidationError{Message: fmt.Sprintf("rows and columns are both %q", rows)}
	}
	if overTime(rows) && overTime(columns) {
		return &ValidationError{Message: "rows and columns cannot both be commits or run tags"}
	}
	return nil
}

// hasTag reports whether tags include the property, if that is a tag of the benchmark.
func hasTag(tags map[string]any, property string) bool {
	name, isTag := strings.CutPrefix(property, propertyTag)
	_, ok := tags[name]
	return ok || !isTag
}

// overTime reports whether a property puts results in the order of their commits.
func overTime(property string) bool {
	return property == PropertyCommit || strings.HasPrefix(property, propertyRunTag)
}

func runTagOf(properties ...string) string {
	for _, property := range properties {
		if tag, ok := strings.CutPrefix(property, propertyRunTag); ok {
			return tag
		}
	}
	return ""
}

// tableCommits says how many of the newest commits to read.
func tableCommits(q TableQuery) int {
	switch {
	case q.Commits > 0:
		return min(q.Commits, trendCommitsMax)
	case q.Rows == PropertyCommit || q.Columns == PropertyCommit:
		return tableCommitColumns
	case overTime(q.Rows) || overTime(q.Columns):
		return trendCommitsDefault
	default:
		return tableCommitsBehind
	}
}

// tableEntries keeps the middle result of each series for each commit, value of
// the run tag, and unit. All times are in seconds from here on, so results in
// nanoseconds compare with them.
func tableEntries(listed map[string]tableEntry, rows map[string][]storage.HistoryRow, position map[string]int) []tableEntry {
	type place struct {
		commit int
		runTag string
		unit   string
	}
	var out []tableEntry
	for _, fingerprint := range slices.Sorted(maps.Keys(rows)) {
		points := make(map[place][]TrendPoint)
		measured := make(map[place]time.Time)
		for _, row := range rows[fingerprint] {
			at, known := position[row.CommitSha]
			value, _, err := historySVS(row.Unit, row.Data)
			if err != nil || !known || lessIsBetterPtr(row.Unit) == nil {
				continue
			}
			where := place{commit: at, runTag: row.RunTag, unit: *row.Unit}
			if where.unit == "ns" {
				where.unit, value = "s", value/1e9
			}
			points[where] = append(points[where], TrendPoint{Commit: at, Value: value, ResultID: row.ID})
			if row.Timestamp.After(measured[where]) {
				measured[where] = row.Timestamp
			}
		}
		for where, same := range points {
			entry := listed[fingerprint]
			entry.unit, entry.less = where.unit, *lessIsBetterPtr(&where.unit)
			entry.point = middlePointPerCommit(same, entry.less)[0]
			entry.runTag, entry.measuredAt = where.runTag, measured[where]
			out = append(out, entry)
		}
	}
	// The newest result comes first, and then wins its cell. If the setup changed
	// and a commit was measured again, that is the one measured last.
	slices.SortFunc(out, func(a, b tableEntry) int {
		return cmp.Or(cmp.Compare(b.point.Commit, a.point.Commit), b.measuredAt.Compare(a.measuredAt), cmp.Compare(a.fingerprint, b.fingerprint),
			cmp.Compare(b.runTag, a.runTag), cmp.Compare(a.point.ResultID, b.point.ResultID))
	})
	return out
}

// axis collects the values of one property.
type axis struct {
	property string
	headers  map[string]TableHeader // by key
	ranks    map[string]int         // by key, the place in the request
}

// keyOf returns the entry's place on the axis and what people call it.
func (a *axis) keyOf(entry tableEntry, commits []TrendCommit, used []string) (key, label string) {
	switch {
	case a.property == PropertyBenchmark:
		return benchmarkKey(entry, used), benchmarkLabel(entry, used)
	case a.property == PropertyMachine:
		return entry.machine, entry.machine
	case a.property == PropertyCommit:
		sha := commits[entry.point.Commit].Sha
		return sha, sha[:min(len(sha), 8)]
	case strings.HasPrefix(a.property, propertyRunTag):
		return entry.runTag, entry.runTag
	default:
		label = tagText(entry.tags[strings.TrimPrefix(a.property, propertyTag)])
		return label, label
	}
}

// ordered returns the keys of the axis in the order in which people read them.
func (a *axis) ordered() []string {
	keys := slices.Collect(maps.Keys(a.headers))
	slices.SortFunc(keys, func(x, y string) int {
		if overTime(a.property) {
			return cmp.Or(cmp.Compare(*a.headers[x].Commit, *a.headers[y].Commit), compareNatural(x, y))
		}
		return cmp.Or(cmp.Compare(a.ranks[x], a.ranks[y]), compareNatural(a.headers[x].Label, a.headers[y].Label), compareNatural(x, y))
	})
	return keys
}

// keepNewest drops the oldest keys of an axis of time beyond limit, and then the
// keys of the other axis that have no cell left. It reports whether it did.
func keepNewest(times, others []string, limit int, hasCell func(time, other string) bool) (newest, left []string, trimmed bool) {
	if len(times) <= limit {
		return times, others, false
	}
	newest = times[len(times)-limit:]
	left = slices.DeleteFunc(others, func(other string) bool {
		return !slices.ContainsFunc(newest, func(time string) bool { return hasCell(time, other) })
	})
	return newest, left, true
}

// layOut puts entries, newest first, into parts, rows, and columns. It reports
// whether it left out old commits or versions that do not fit.
func layOut(q TableQuery, machines []string, commits []TrendCommit, entries []tableEntry) (out []TablePart, trimmed bool, err error) {
	has := func(property string) bool { return q.Rows == property || q.Columns == property }
	var used []string // tags that an axis shows, so labels need not repeat them
	for _, property := range []string{q.Rows, q.Columns} {
		if tag, ok := strings.CutPrefix(property, propertyTag); ok {
			used = append(used, tag)
		}
	}
	type partKey struct {
		asked     int
		benchmark string // tells benchmarks apart whose labels look the same
		label     string
		rank      int // of the machine
		machine   string
	}
	type part struct {
		rows, columns axis
		cells         map[[2]string]tableEntry
	}
	parts := make(map[partKey]*part)
	for age, entry := range entries {
		entry.age = age
		var key partKey
		if !has(PropertyBenchmark) {
			key.asked, key.benchmark, key.label = entry.asked, benchmarkKey(entry, used), benchmarkLabel(entry, used)
		}
		if !has(PropertyMachine) {
			key.rank, key.machine = slices.Index(machines, entry.machine), entry.machine
		}
		found, ok := parts[key]
		if !ok {
			found = &part{
				rows:    axis{property: q.Rows, headers: make(map[string]TableHeader), ranks: make(map[string]int)},
				columns: axis{property: q.Columns, headers: make(map[string]TableHeader), ranks: make(map[string]int)},
				cells:   make(map[[2]string]tableEntry),
			}
			parts[key] = found
		}
		row, rowLabel := found.rows.keyOf(entry, commits, used)
		column, columnLabel := found.columns.keyOf(entry, commits, used)
		for _, side := range []struct {
			axis       *axis
			key, label string
		}{{&found.rows, row, rowLabel}, {&found.columns, column, columnLabel}} {
			if _, seen := side.axis.headers[side.key]; !seen {
				header := TableHeader{Label: side.label}
				if overTime(side.axis.property) {
					header.Commit = new(entry.point.Commit)
				}
				side.axis.headers[side.key] = header
				switch side.axis.property {
				case PropertyMachine:
					side.axis.ranks[side.key] = slices.Index(machines, entry.machine)
				case PropertyBenchmark:
					side.axis.ranks[side.key] = entry.asked
				}
			}
		}
		if _, taken := found.cells[[2]string{row, column}]; !taken {
			found.cells[[2]string{row, column}] = entry
		}
	}
	if len(parts) > maxTableParts {
		return nil, false, fmt.Errorf("%w: %d benchmarks and machines get a table each, and %d is the limit; use a longer name or make them the rows",
			ErrTableTooLarge, len(parts), maxTableParts)
	}

	keys := slices.SortedFunc(maps.Keys(parts), func(a, b partKey) int {
		return cmp.Or(cmp.Compare(a.asked, b.asked), compareNatural(a.label, b.label), compareNatural(a.benchmark, b.benchmark),
			cmp.Compare(a.rank, b.rank), compareNatural(a.machine, b.machine))
	})
	out = make([]TablePart, 0, len(keys))
	for _, key := range keys {
		found := parts[key]
		rows, columns := found.rows.ordered(), found.columns.ordered()
		hasCell := func(row, column string) bool {
			_, ok := found.cells[[2]string{row, column}]
			return ok
		}
		var cut bool
		switch {
		case overTime(q.Columns):
			columns, rows, cut = keepNewest(columns, rows, maxTableColumns, func(column, row string) bool { return hasCell(row, column) })
		case overTime(q.Rows):
			rows, columns, cut = keepNewest(rows, columns, maxTableRows, hasCell)
		}
		trimmed = trimmed || cut
		if len(rows) > maxTableRows || len(columns) > maxTableColumns {
			return nil, false, fmt.Errorf("%w: %d rows and %d columns, and the limit is %d and %d; use a longer name or fewer commits",
				ErrTableTooLarge, len(rows), len(columns), maxTableRows, maxTableColumns)
		}
		one := TablePart{Benchmark: key.label, Machine: key.machine, Columns: make([]TableHeader, len(columns)), Rows: make([]TableRow, 0, len(rows))}
		for i, column := range columns {
			one.Columns[i] = found.columns.headers[column]
		}
		for _, row := range rows {
			cells := make([]TableCell, 0, len(columns))
			for i, column := range columns {
				if entry, ok := found.cells[[2]string{row, column}]; ok {
					cells = append(cells, TableCell{
						Column: i, Value: entry.point.Value, Unit: entry.unit, LessIsBetter: entry.less, ResultID: entry.point.ResultID,
						Commit: entry.point.Commit, Status: "none", setup: setupOf(entry, q.Columns), age: entry.age,
					})
				}
			}
			if q.Columns != PropertyBenchmark {
				compareCells(cells, overTime(q.Columns))
			}
			one.Rows = append(one.Rows, TableRow{TableHeader: found.rows.headers[row], Cells: cells})
		}
		out = append(out, one)
	}
	return out, trimmed, nil
}

// setupOf says what has to be the same for two cells of a row to compare: always
// the unit. Over time it is also the history series: the same benchmark, machine,
// and context. Between the values of a tag it is all of that but the tag. Machines
// are compared as they are, each with its own compiler.
func setupOf(entry tableEntry, columns string) string {
	switch {
	case overTime(columns):
		return entry.unit + "\x00" + entry.fingerprint
	case columns == PropertyMachine:
		return entry.unit
	default:
		return entry.unit + "\x00" + entry.setup
	}
}

// compareCells fills in what each cell of a row says about the others.
func compareCells(cells []TableCell, ordered bool) {
	newest := cells[len(cells)-1]
	if !ordered {
		newest = slices.MinFunc(cells, func(a, b TableCell) int { return cmp.Compare(a.age, b.age) })
	}
	var comparable []*TableCell
	for i := range cells {
		cell := &cells[i]
		if !ordered && cell.setup != newest.setup {
			cell.Status = "setup_changed"
		}
		if ordered && i > 0 {
			before := cells[i-1]
			cell.Previous = new(before.Column)
			cell.Status = "setup_changed"
			if before.setup == cell.setup {
				cell.ChangePercent = changePercent(before.Value, cell.Value)
				cell.Status = changeStatus(before.Value, cell.Value, cell.LessIsBetter)
			}
		}
		if cell.setup == newest.setup {
			comparable = append(comparable, cell)
		}
	}
	if len(comparable) < 2 {
		return
	}
	best := slices.MinFunc(comparable, func(a, b *TableCell) int {
		if !a.LessIsBetter {
			a, b = b, a
		}
		return cmp.Compare(a.Value, b.Value)
	}).Value
	for _, cell := range comparable {
		cell.Best = cell.Value == best
		cell.FromBestPercent = changePercent(best, cell.Value)
	}
}

// changePercent returns nil for a change from 0, which has no size in percent.
func changePercent(before, after float64) *float64 {
	if before == 0 {
		return nil
	}
	return new(clampInf((after - before) / math.Abs(before) * 100))
}

// changeStatus says what a change means. It counts from the same size on as a
// lasting change, and every change from 0 counts.
func changeStatus(before, after float64, lessIsBetter bool) string {
	percent := changePercent(before, after)
	switch {
	case before == after || percent != nil && !stats.AtLeastPercent(*percent, stats.MinStepPercent):
		return "unchanged"
	case (after < before) == lessIsBetter:
		return statusImproved
	default:
		return statusRegressed
	}
}

// benchmarkKey tells benchmarks apart by their name and tags, without those in used.
func benchmarkKey(entry tableEntry, used []string) string {
	tags := maps.Clone(entry.tags)
	for _, tag := range used {
		delete(tags, tag)
	}
	return tagText(entry.benchmark) + "\x00" + tagText(tags)
}

// benchmarkLabel names a benchmark with its tags, without those in used.
func benchmarkLabel(entry tableEntry, used []string) string {
	label := []string{entry.benchmark}
	for _, tag := range slices.Sorted(maps.Keys(entry.tags)) {
		if !slices.Contains(used, tag) {
			label = append(label, tag+"="+tagText(entry.tags[tag]))
		}
	}
	return strings.Join(label, " ")
}

func tagText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	encoded, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

// compareNatural orders text by its parts, with numbers by their value: q2
// comes before q10, and 0.7.2 before 0.10.0.
func compareNatural(a, b string) int {
	x, y := a, b
	for x != "" && y != "" {
		m, n := leadingDigits(x), leadingDigits(y)
		if m > 0 && n > 0 {
			p, q := strings.TrimLeft(x[:m], "0"), strings.TrimLeft(y[:n], "0")
			if order := cmp.Or(cmp.Compare(len(p), len(q)), cmp.Compare(p, q)); order != 0 {
				return order
			}
			x, y = x[m:], y[n:]
			continue
		}
		if x[0] != y[0] {
			return cmp.Compare(x[0], y[0])
		}
		x, y = x[1:], y[1:]
	}
	return cmp.Or(cmp.Compare(len(x), len(y)), cmp.Compare(a, b))
}

func leadingDigits(text string) int {
	for i := range len(text) {
		if text[i] < '0' || text[i] > '9' {
			return i
		}
	}
	return len(text)
}
