package service

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"go.kenn.io/benchdb/internal/storage"
)

const benchmarkPreviewLen = 20

type BenchmarkPreviewPoint struct {
	CommitTimestamp time.Time `json:"commit_timestamp"`
	ResultID        string    `json:"result_id"`
	Value           float64   `json:"value"`
	Unit            *string   `json:"unit"`
}

type BenchmarkPreviewTrack struct {
	MachineName        string                  `json:"machine_name"`
	HistoryFingerprint *string                 `json:"history_fingerprint,omitempty" doc:"The series that sets this machine's status. Absent until the track's status is next computed."`
	Points             []BenchmarkPreviewPoint `json:"points"`
}

// BenchmarkListItem is one logical benchmark in the fleet browse response.
type BenchmarkListItem struct {
	BenchmarkID           string                  `json:"benchmark_id"`
	Name                  string                  `json:"name"`
	Tags                  map[string]any          `json:"tags"`
	Repository            string                  `json:"repository"`
	Unit                  *string                 `json:"unit"`
	LessIsBetter          *bool                   `json:"less_is_better"`
	Status                string                  `json:"status" enum:"regressed,improved,stable,insufficient"`
	ChangePercent         *float64                `json:"change_percent" doc:"How far the latest point on change_machine moved from its history window's mean, in percent of the mean; positive means a higher value. Null when the tracks share no unit or the mean is zero."`
	ChangeMachine         *string                 `json:"change_machine" doc:"The machine whose track sets status and change_percent."`
	LatestResultID        string                  `json:"latest_result_id"`
	LatestSVS             *float64                `json:"latest_single_value_summary"`
	LatestSVSType         *string                 `json:"latest_single_value_summary_type"`
	MachineNames          []string                `json:"machine_names"`
	LatestCommitSha       string                  `json:"latest_commit_sha"`
	LatestCommitTimestamp time.Time               `json:"latest_commit_timestamp"`
	LatestResultTimestamp time.Time               `json:"latest_result_timestamp"`
	PointCount            int64                   `json:"point_count"`
	PreviewTracks         []BenchmarkPreviewTrack `json:"preview_tracks"`
}

// BenchmarkQuery filters and paginates the benchmark list. Hardware keeps one
// machine's track, the active window keeps tracks whose latest commit falls
// inside it, and Status keeps benchmarks with that status.
type BenchmarkQuery struct {
	Q           *string
	Hardware    *string
	Repository  *string
	BenchmarkID *string
	ActiveSince *time.Time
	ActiveUntil *time.Time
	Status      *string
	Cursor      *BenchmarkCursor
	PageSize    int
}

// BenchmarkCursor is the last row of the previous page. Pages run in status
// order, regressions first, then by name and ID.
type BenchmarkCursor = storage.BenchmarkCursor

// BenchmarkStatusCounts counts the benchmarks in a list's scope by status,
// before the status filter.
type BenchmarkStatusCounts struct {
	Regressed    int64 `json:"regressed"`
	Improved     int64 `json:"improved"`
	Stable       int64 `json:"stable"`
	Insufficient int64 `json:"insufficient"`
}

// BenchmarkResult is one page of benchmarks. StatusesPending reports that a
// queued recompute can still change benchmarks in the repository filter.
type BenchmarkResult struct {
	Benchmarks      []BenchmarkListItem
	StatusCounts    BenchmarkStatusCounts
	StatusesPending bool
	NextCursor      *BenchmarkCursor
}

// BenchmarkSegment is one directly-comparable history fingerprint within a
// machine track. Context and hardware changes intentionally begin new segments.
type BenchmarkSegment struct {
	HistoryFingerprint string          `json:"history_fingerprint"`
	Context            map[string]any  `json:"context"`
	Hardware           Hardware        `json:"hardware"`
	Samples            []HistorySample `json:"samples"`
}

// BenchmarkTrack groups a machine's fingerprint segments for fleet display.
type BenchmarkTrack struct {
	MachineName string             `json:"machine_name"`
	Segments    []BenchmarkSegment `json:"segments"`
}

// BenchmarkHistory is the logical benchmark identity and all fleet tracks.
type BenchmarkHistory struct {
	BenchmarkID  string           `json:"benchmark_id"`
	Name         string           `json:"name"`
	Tags         map[string]any   `json:"tags"`
	Repository   string           `json:"repository"`
	Unit         *string          `json:"unit"`
	LessIsBetter *bool            `json:"less_is_better"`
	Tracks       []BenchmarkTrack `json:"tracks"`
}

// ListBenchmarks returns one page of benchmarks from their stored machine
// tracks, with whole-scope status counts. Point counts and previews cover the
// active window; a preview holds a track's latest stored points within it.
func (r *Reader) ListBenchmarks(ctx context.Context, q BenchmarkQuery) (*BenchmarkResult, error) {
	pageSize := q.PageSize
	if pageSize <= 0 {
		pageSize = listPageSizeDefault
	}
	if pageSize > listPageSizeMax {
		pageSize = listPageSizeMax
	}
	params := storage.BenchmarkListParams{
		Q: q.Q, Hardware: q.Hardware, Repository: repositoryFilter(q.Repository),
		BenchmarkID: q.BenchmarkID, ActiveSince: q.ActiveSince,
		ActiveUntil: q.ActiveUntil, Status: q.Status, Cursor: q.Cursor,
		PageSize: int32(pageSize),
	}
	list, err := r.store.SelectBenchmarkList(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list benchmarks: %w", err)
	}
	rows, counts := list.Rows, list.StatusCounts
	items := make([]BenchmarkListItem, 0, len(rows))
	for _, row := range rows {
		tags, err := jsonObject(row.CaseTags)
		if err != nil {
			return nil, err
		}
		preview, err := windowedPreview(row.PreviewTracks, q.ActiveSince)
		if err != nil {
			return nil, fmt.Errorf("decode preview for benchmark %s: %w", row.BenchmarkID, err)
		}
		if tags == nil {
			tags = map[string]any{}
		}
		tags["name"] = row.CaseName
		latestSVS, latestSVSType := latestSeriesSVS(row.LatestUnit, row.LatestData)
		items = append(items, BenchmarkListItem{
			BenchmarkID: row.BenchmarkID, Name: row.CaseName, Tags: tags,
			Repository: row.Repository, Unit: row.Unit, LessIsBetter: lessIsBetterPtr(row.Unit),
			Status:        row.Status,
			ChangePercent: finiteFloatPtr(row.ChangePercent), ChangeMachine: row.ChangeMachine,
			LatestResultID: row.LatestResultID, LatestSVS: finiteFloatPtr(latestSVS),
			LatestSVSType: latestSVSType,
			MachineNames:  row.MachineNames, LatestCommitSha: row.LatestCommitSha,
			LatestCommitTimestamp: safeJSONTime(row.LatestCommitTimestamp),
			LatestResultTimestamp: safeJSONTime(row.LatestResultTimestamp),
			PointCount:            row.PointCount,
			PreviewTracks:         preview,
		})
	}
	result := &BenchmarkResult{
		Benchmarks: items,
		StatusCounts: BenchmarkStatusCounts{
			Regressed: counts[statusRegressed], Improved: counts[statusImproved],
			Stable: counts[statusStable], Insufficient: counts[statusInsufficient],
		},
		StatusesPending: list.Pending,
	}
	if list.More {
		last := rows[len(rows)-1]
		result.NextCursor = &BenchmarkCursor{Status: last.Status, Name: last.CaseName, ID: last.BenchmarkID}
	}
	return result, nil
}

func benchmarkIdentityUnit(units []string) (*string, *bool) {
	if len(units) != 1 || units[0] == "" {
		return nil, nil
	}
	unit := &units[0]
	lessIsBetter := lessIsBetterPtr(unit)
	if lessIsBetter == nil {
		return nil, nil
	}
	return unit, lessIsBetter
}

// windowedPreview decodes a benchmark's stored track previews and keeps the
// points at or after the window start. A track stores its latest points, so
// these are exactly its latest points inside the window. The window end needs
// no filter: the list keeps only tracks whose latest commit, and so every
// stored point, is at or before it. Tracks left without points are dropped.
func windowedPreview(data []byte, since *time.Time) ([]BenchmarkPreviewTrack, error) {
	var stored []BenchmarkPreviewTrack
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, err
	}
	tracks := make([]BenchmarkPreviewTrack, 0, len(stored))
	for _, track := range stored {
		points := slices.DeleteFunc(track.Points, func(point BenchmarkPreviewPoint) bool {
			return since != nil && point.CommitTimestamp.Before(*since)
		})
		for i := range points {
			points[i].CommitTimestamp = safeJSONTime(points[i].CommitTimestamp)
		}
		if len(points) > 0 {
			tracks = append(tracks, BenchmarkPreviewTrack{MachineName: track.MachineName, HistoryFingerprint: track.HistoryFingerprint, Points: points})
		}
	}
	return tracks, nil
}

// trackPreview returns a track's latest chart points across its fingerprints,
// oldest first in the order the list picks a latest result: by commit time,
// then by result ID. Members whose single value summary cannot be computed
// are skipped, so one bad result never empties the chart.
func trackPreview(members map[string][]storage.HistoryRow) []BenchmarkPreviewPoint {
	points := make([]BenchmarkPreviewPoint, 0)
	for _, segment := range members {
		for _, member := range segment {
			value, _, err := historySVS(member.Unit, member.Data)
			if err != nil {
				continue
			}
			points = append(points, BenchmarkPreviewPoint{
				CommitTimestamp: *member.CommitTimestamp, ResultID: member.ID, Value: value, Unit: member.Unit,
			})
		}
	}
	slices.SortFunc(points, func(a, b BenchmarkPreviewPoint) int {
		if byCommit := a.CommitTimestamp.Compare(b.CommitTimestamp); byCommit != 0 {
			return byCommit
		}
		return strings.Compare(a.ResultID, b.ResultID)
	})
	if len(points) > benchmarkPreviewLen {
		points = points[len(points)-benchmarkPreviewLen:]
	}
	for i := range points {
		points[i].CommitTimestamp = safeJSONTime(points[i].CommitTimestamp)
	}
	return points
}

// trackPointCount counts history points without retaining a timestamp per result.
func trackPointCount(members map[string][]storage.HistoryRow) int64 {
	var count int64
	for _, segment := range members {
		count += int64(len(segment))
	}
	return count
}

// statusOrder ranks statuses as the list orders them, worst first.
var statusOrder = map[string]int{statusRegressed: 0, statusImproved: 1, statusStable: 2, statusInsufficient: 3}

// trackVerdict scores a machine's track by its current segments: the worst
// status among them, and the change of the segment that sets it, the largest
// change when several share that status. The verdict's fingerprint names that
// segment; it is empty when no segment sets the status.
func trackVerdict(
	fingerprints []string,
	members map[string][]storage.HistoryRow,
	unit *string,
	lessIsBetter *bool,
) seriesVerdict {
	best := seriesVerdict{status: statusInsufficient}
	if unit == nil || lessIsBetter == nil {
		return best
	}
	for _, segment := range currentSegments(fingerprints, members) {
		verdict := scoreSeries(segment, unit, lessIsBetter)
		verdict.fingerprint = segment[0].HistoryFingerprint
		if worseVerdict(verdict, best) {
			best = verdict
		}
	}
	return best
}

func worseVerdict(a, b seriesVerdict) bool {
	if rankA, rankB := statusOrder[a.status], statusOrder[b.status]; rankA != rankB {
		return rankA < rankB
	}
	return changeSize(a.changePercent) > changeSize(b.changePercent)
}

// changeSize orders changes by magnitude; a missing change is smallest.
func changeSize(change *float64) float64 {
	if change == nil {
		return -1
	}
	return math.Abs(*change)
}

// currentSegments returns the fingerprint segments that still describe their
// machine's current state: those measured at the machine's latest commit. A
// context or hardware change starts a new fingerprint on the same machine, and
// the old fingerprint often shares the switchover commit or overlaps it by a
// few results, so its last point is history, not the benchmark's latest
// comparable point. Contexts measured side by side at the latest commit all
// remain current.
func currentSegments(
	fingerprints []string,
	members map[string][]storage.HistoryRow,
) [][]storage.HistoryRow {
	segments := make([][]storage.HistoryRow, 0, len(fingerprints))
	latestByMachine := make(map[string]time.Time)
	for _, fingerprint := range fingerprints {
		segment := members[fingerprint]
		if len(segment) == 0 {
			continue
		}
		segments = append(segments, segment)
		machine := segment[0].HardwareName
		if latest := latestHistoryRowTime(segment); latest.After(latestByMachine[machine]) {
			latestByMachine[machine] = latest
		}
	}
	current := make([][]storage.HistoryRow, 0, len(segments))
	for _, segment := range segments {
		if latestHistoryRowTime(segment).Equal(latestByMachine[segment[0].HardwareName]) {
			current = append(current, segment)
		}
	}
	return current
}

// benchmarkTrack accumulates one machine's history while benchmarkVerdicts
// reads a benchmark's rows.
type benchmarkTrack struct {
	verdict      storage.BenchmarkVerdict
	fingerprints []string
	members      map[string][]storage.HistoryRow
	units        map[string]bool
	latest       storage.HistoryRow
}

// benchmarkVerdicts derives each machine's stored track from a benchmark's
// full default-branch history, as SelectHistoryForBenchmark returns it. A
// track's status is the worst over its current segments; a track without one
// unit of known direction is insufficient.
func benchmarkVerdicts(rows []storage.BenchmarkHistoryRow) ([]storage.BenchmarkVerdict, error) {
	tracks := make(map[string]*benchmarkTrack)
	machines := make([]string, 0)
	for _, row := range rows {
		if row.CommitTimestamp == nil {
			continue
		}
		track, ok := tracks[row.HardwareName]
		if !ok {
			track = &benchmarkTrack{
				verdict: storage.BenchmarkVerdict{
					BenchmarkID: row.BenchmarkID, MachineName: row.HardwareName,
					Repository: row.Repository, CaseID: row.CaseID,
				},
				members: make(map[string][]storage.HistoryRow),
				units:   make(map[string]bool),
			}
			tracks[row.HardwareName] = track
			machines = append(machines, row.HardwareName)
		}
		if _, seen := track.members[row.HistoryFingerprint]; !seen {
			track.fingerprints = append(track.fingerprints, row.HistoryFingerprint)
		}
		track.members[row.HistoryFingerprint] = append(track.members[row.HistoryFingerprint], row.HistoryRow)
		track.units[derefString(row.Unit)] = true
		if track.latest.CommitTimestamp == nil || laterHistoryRow(row.HistoryRow, track.latest) {
			track.latest = row.HistoryRow
		}
	}
	slices.Sort(machines)
	verdicts := make([]storage.BenchmarkVerdict, 0, len(machines))
	for _, machine := range machines {
		track := tracks[machine]
		units := slices.Sorted(maps.Keys(track.units))
		unit, lessIsBetter := benchmarkIdentityUnit(units)
		slices.Sort(track.fingerprints)
		preview, err := json.Marshal(trackPreview(track.members))
		if err != nil {
			return nil, fmt.Errorf("encode preview for %s on %s: %w", track.verdict.BenchmarkID, machine, err)
		}
		verdict := track.verdict
		verdict.PointCount = trackPointCount(track.members)
		verdict.PreviewPoints = preview
		verdict.Unit = unit
		scored := trackVerdict(track.fingerprints, track.members, unit, lessIsBetter)
		verdict.Status = scored.status
		verdict.ChangePercent = scored.changePercent
		verdict.StatusFingerprint = cmp.Or(scored.fingerprint, track.latest.HistoryFingerprint)
		verdict.LatestResultID = track.latest.ID
		verdict.LatestResultTimestamp = track.latest.Timestamp
		verdict.LatestCommitSHA = track.latest.CommitSha
		verdict.LatestCommitTimestamp = *track.latest.CommitTimestamp
		verdicts = append(verdicts, verdict)
	}
	return verdicts, nil
}

// laterHistoryRow orders members the way the list picks a latest result: by
// commit time, then by result ID.
func laterHistoryRow(a, b storage.HistoryRow) bool {
	if byCommit := a.CommitTimestamp.Compare(*b.CommitTimestamp); byCommit != 0 {
		return byCommit > 0
	}
	return a.ID > b.ID
}

func (r *Reader) BenchmarkHistory(ctx context.Context, benchmarkID string) (*BenchmarkHistory, error) {
	rows, err := r.store.SelectHistoryForBenchmark(ctx, benchmarkID)
	if err != nil {
		return nil, fmt.Errorf("select benchmark history: %w", err)
	}
	if len(rows) == 0 {
		return nil, ErrNotFound
	}
	first := rows[0]
	tags, err := jsonObject(first.CaseTags)
	if err != nil {
		return nil, err
	}
	if tags == nil {
		tags = map[string]any{}
	}
	tags["name"] = first.CaseName

	type segmentRows struct {
		meta storage.BenchmarkHistoryRow
		rows []storage.HistoryRow
	}
	segments := make([]segmentRows, 0)
	for _, row := range rows {
		if len(segments) == 0 || segments[len(segments)-1].meta.HistoryFingerprint != row.HistoryFingerprint {
			segments = append(segments, segmentRows{meta: row})
		}
		segments[len(segments)-1].rows = append(segments[len(segments)-1].rows, row.HistoryRow)
	}
	slices.SortFunc(segments, func(a, b segmentRows) int {
		if byMachine := cmp.Compare(a.meta.HardwareName, b.meta.HardwareName); byMachine != 0 {
			return byMachine
		}
		if byLatest := latestHistoryRowTime(a.rows).Compare(latestHistoryRowTime(b.rows)); byLatest != 0 {
			return byLatest
		}
		return cmp.Compare(a.meta.HistoryFingerprint, b.meta.HistoryFingerprint)
	})

	tracks := make([]BenchmarkTrack, 0)
	trackIndex := make(map[string]int)
	allRows := make([]storage.HistoryRow, 0, len(rows))
	for _, segment := range segments {
		contextTags, err := jsonObject(segment.meta.ContextTags)
		if err != nil {
			return nil, err
		}
		if contextTags == nil {
			contextTags = map[string]any{}
		}
		samples, err := historySamples(segment.rows)
		if err != nil {
			return nil, err
		}
		idx, ok := trackIndex[segment.meta.HardwareName]
		if !ok {
			idx = len(tracks)
			trackIndex[segment.meta.HardwareName] = idx
			tracks = append(tracks, BenchmarkTrack{MachineName: segment.meta.HardwareName})
		}
		tracks[idx].Segments = append(tracks[idx].Segments, BenchmarkSegment{
			HistoryFingerprint: segment.meta.HistoryFingerprint,
			Context:            contextTags,
			Hardware: Hardware{ID: segment.meta.HardwareID, Type: segment.meta.HardwareType,
				Name: segment.meta.HardwareName, Hash: segment.meta.HardwareHash},
			Samples: samples,
		})
		allRows = append(allRows, segment.rows...)
	}
	unit, lessIsBetter := seriesIdentityUnit(allRows)
	return &BenchmarkHistory{
		BenchmarkID: benchmarkID, Name: first.CaseName, Tags: tags,
		Repository: first.Repository, Unit: unit, LessIsBetter: lessIsBetter,
		Tracks: tracks,
	}, nil
}

func latestHistoryRowTime(rows []storage.HistoryRow) time.Time {
	latest := time.Time{}
	for _, row := range rows {
		if row.CommitTimestamp != nil && row.CommitTimestamp.After(latest) {
			latest = *row.CommitTimestamp
		}
	}
	return latest
}
