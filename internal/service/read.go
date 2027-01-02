package service

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/stats"
	"go.kenn.io/benchdb/internal/storage"
	"go.kenn.io/benchdb/internal/units"
)

// ErrNotFound is returned when a requested entity does not exist. The API layer
// maps it to 404.
var ErrNotFound = errors.New("not found")

// defaultSVSMode is the single-value-summary mode (config.py SVS_TYPE default).
// "best" picks the min or max by the unit's direction.
const defaultSVSMode = stats.SVSModeBest

// Reader serves the read endpoints (result detail, history) over the store. It
// computes the single value summary from persisted data; it holds no state.
type Reader struct {
	store storage.Store
	// A status is computed, not stored, so a status filter reads series until a
	// page fills. These bound how many it reads at a time and per request.
	seriesFilterBatch int
	seriesFilterLimit int
	// trendSeriesLimit bounds the series of one trends answer. Comparable suites
	// have a few dozen benchmarks, each with a few series.
	trendSeriesLimit int
	releases         commit.ReleaseSource // nil without one
}

// NewReader builds a Reader over the store.
func NewReader(store storage.Store) *Reader {
	return &Reader{store: store, seriesFilterBatch: 200, seriesFilterLimit: 2000, trendSeriesLimit: 500}
}

// Hardware is the hardware subset returned with a result.
type Hardware struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`
	Hash string `json:"hash"`
}

// Commit is the commit subset returned with a result. It is null for a result
// submitted without a commit sha. The blank nullable marker makes huma emit the
// Commit schema itself as nullable (huma panics on `nullable:"true"` applied to
// a $ref field, so the nullability lives on this single-use type) — without it
// the contract would claim commit is a required non-null object while the API
// returns null for commitless results.
type Commit struct {
	_               struct{}   `json:"-" nullable:"true"`
	ID              string     `json:"id"`
	Sha             string     `json:"sha"`
	Repository      string     `json:"repository"`
	Message         string     `json:"message"`
	Timestamp       *time.Time `json:"timestamp"`
	IsDefaultBranch bool       `json:"is_default_branch"`
}

// Aggregates is the persisted sample statistics block. Every field is nullable
// (an errored result has none; a result with fewer than three samples has only
// the mean).
type Aggregates struct {
	Mean   *float64 `json:"mean"`
	Min    *float64 `json:"min"`
	Max    *float64 `json:"max"`
	Median *float64 `json:"median"`
	Q1     *float64 `json:"q1"`
	Q3     *float64 `json:"q3"`
	Stdev  *float64 `json:"stdev"`
	Iqr    *float64 `json:"iqr"`
}

// ResultDetail is the GET /api/benchmark-results/{id} response: the persisted
// result with its related entities and the computed single value summary.
type ResultDetail struct {
	Artifacts          []storage.ArtifactMetadata `json:"artifacts,omitempty"`
	ID                 string                     `json:"id"`
	BenchmarkID        string                     `json:"benchmark_id"`
	RunID              string                     `json:"run_id"`
	RunTags            map[string]any             `json:"run_tags"`
	RunReason          *string                    `json:"run_reason"`
	BatchID            *string                    `json:"batch_id"`
	Timestamp          time.Time                  `json:"timestamp"`
	CommitRepoURL      string                     `json:"commit_repo_url"`
	HistoryFingerprint string                     `json:"history_fingerprint"`
	Tags               map[string]any             `json:"tags"`
	Context            map[string]any             `json:"context"`
	Info               map[string]any             `json:"info"`
	Hardware           Hardware                   `json:"hardware"`
	Commit             *Commit                    `json:"commit"`
	Unit               *string                    `json:"unit"`
	LessIsBetter       *bool                      `json:"less_is_better"`
	TimeUnit           *string                    `json:"time_unit"`
	Iterations         *int32                     `json:"iterations"`
	Data               []*float64                 `json:"data"`
	Times              []*float64                 `json:"times"`
	Stats              Aggregates                 `json:"stats"`
	Error              NullableObject             `json:"error" nullable:"true"`

	OptionalBenchmarkInfo NullableObject `json:"optional_benchmark_info" nullable:"true"`
	Validation            NullableObject `json:"validation" nullable:"true"`
	ChangeAnnotations     map[string]any `json:"change_annotations"`

	SVS     *float64 `json:"single_value_summary"`
	SVSType string   `json:"single_value_summary_type"`
}

// HistorySample is one point in a history series, a HistorySample subset (no
// z-score). The single value summary is the plotted value.
type HistorySample struct {
	BenchmarkResultID string         `json:"benchmark_result_id"`
	ResultTimestamp   time.Time      `json:"result_timestamp"`
	Mean              *float64       `json:"mean"`
	Data              []float64      `json:"data"`
	SVS               float64        `json:"single_value_summary"`
	SVSType           string         `json:"single_value_summary_type"`
	Unit              *string        `json:"unit"`
	HardwareHash      string         `json:"hardware_hash"`
	CommitHash        string         `json:"commit_hash"`
	CommitRepository  string         `json:"commit_repository"`
	CommitMessage     string         `json:"commit_message"`
	CommitTimestamp   *time.Time     `json:"commit_timestamp"`
	RunTags           map[string]any `json:"run_tags"`
	Info              map[string]any `json:"info"`
	ChangeAnnotations map[string]any `json:"change_annotations"`
	ZScoreStats       *ZScoreStats   `json:"zscorestats"`
}

// ZScoreStats is the per-point rolling-statistics block (legacy
// HistorySampleZscoreStats). The four float fields are null where the engine
// returns nil: outlier rows null all four, and rolling_stddev is additionally
// null when its residual window has fewer than two points. Segment-start rows
// keep their mean fields (the engine fills them with the point's own SVS). The
// whole block is null for every sample of a mixed-unit series. The blank
// nullable marker makes huma emit this schema itself as nullable.
type ZScoreStats struct {
	_                        struct{} `json:"-" nullable:"true"`
	BeginsDistributionChange bool     `json:"begins_distribution_change"`
	FixedBaseline            bool     `json:"fixed_baseline" doc:"The rolling means are a fixed baseline override averaged from a selected range of results, not a rolling window."`
	IsStep                   bool     `json:"is_step"`
	IsOutlier                bool     `json:"is_outlier"`
	SegmentID                int      `json:"segment_id"`
	RollingMeanExcludingThis *float64 `json:"rolling_mean_excluding_this_commit"`
	RollingMean              *float64 `json:"rolling_mean"`
	Residual                 *float64 `json:"residual"`
	RollingStddev            *float64 `json:"rolling_stddev"`
}

func zscoreStatsFrom(rs stats.RollingStats) *ZScoreStats {
	return &ZScoreStats{
		BeginsDistributionChange: rs.BeginsDistributionChange,
		FixedBaseline:            rs.FixedBaseline,
		IsStep:                   rs.IsStep,
		IsOutlier:                rs.IsOutlier,
		SegmentID:                rs.SegmentID,
		RollingMeanExcludingThis: finiteFloatPtr(rs.RollingMeanExcludingThis),
		RollingMean:              finiteFloatPtr(rs.RollingMean),
		Residual:                 finiteFloatPtr(rs.Residual),
		RollingStddev:            finiteFloatPtr(rs.RollingStddev),
	}
}

// beginsDistributionChange reads the manual distribution-change flag out of a
// result's change_annotations jsonb. Ports history.py:602 (`bool(x.get(
// "begins_distribution_change", False)) if x else False`): absent column, empty
// object, or a non-boolean value all read as false.
func beginsDistributionChange(raw []byte) (bool, error) {
	a, err := decodeSegmentAnnotations(raw)
	return a.begins, err
}

// baselineOverrideKey is the change annotation that fixes a series' baseline
// from its result onward. The server computes it from a selected range of
// results; see Ingester.SetBaselineOverride.
const baselineOverrideKey = "baseline_override"

// BaselineOverride is the stored baseline_override annotation: the mean of the
// selected results' single value summaries, the last result in the selection,
// and how many results it averaged. The value includes results committed after
// the result that carries it.
type BaselineOverride struct {
	Value           float64 `json:"value"`
	ThroughResultID string  `json:"through_result_id"`
	ResultCount     int     `json:"result_count"`
}

type segmentAnnotations struct {
	begins   bool
	override *float64
}

// decodeSegmentAnnotations reads the annotations that start a new segment. An
// override without a finite numeric value is ignored, as a non-boolean
// begins_distribution_change is.
func decodeSegmentAnnotations(raw []byte) (segmentAnnotations, error) {
	var out segmentAnnotations
	if len(raw) == 0 {
		return out, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return out, fmt.Errorf("decode change_annotations: %w", err)
	}
	out.begins, _ = m["begins_distribution_change"].(bool)
	if override, ok := m[baselineOverrideKey].(map[string]any); ok {
		if value, ok := override["value"].(float64); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
			out.override = &value
		}
	}
	return out, nil
}

// seriesPointFromRow builds the engine input for one membership row, using the
// caller's already-computed SVS. The membership queries require a non-null
// commit timestamp, so a member always has one; the zero-time fallback is a
// defensive guard rather than a reachable degradation.
func seriesPointFromRow(row storage.HistoryRow, svs float64) (stats.SeriesPoint, error) {
	annotations, err := decodeSegmentAnnotations(row.ChangeAnnotations)
	if err != nil {
		return stats.SeriesPoint{}, err
	}
	ct := time.Time{}
	if row.CommitTimestamp != nil {
		ct = *row.CommitTimestamp
	}
	return stats.SeriesPoint{
		CommitTimestamp:          ct,
		ResultTimestamp:          row.Timestamp,
		SVS:                      svs,
		BeginsDistributionChange: annotations.begins,
		BaselineOverride:         annotations.override,
	}, nil
}

// sameUnitPtr reports whether two unit pointers are both non-nil and equal.
// A nil unit cannot anchor a single-unit series, so it is never "same".
func sameUnitPtr(a, b *string) bool {
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// HistorySeries is the history endpoints' response: the fingerprint and its
// ordered samples (oldest commit first).
type HistorySeries struct {
	HistoryFingerprint string          `json:"history_fingerprint"`
	Samples            []HistorySample `json:"samples"`
}

// ResultDetail returns one persisted result with its related entities.
func (r *Reader) ResultDetail(ctx context.Context, id string) (*ResultDetail, error) {
	row, err := r.store.GetBenchmarkResultDetail(ctx, id)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("load result detail: %w", err)
	}

	tags, err := jsonObject(row.CaseTags)
	if err != nil {
		return nil, err
	}
	if tags == nil {
		tags = map[string]any{}
	}
	tags["name"] = row.CaseName // legacy puts the case name back into tags

	contextTags, err := jsonObject(row.ContextTags)
	if err != nil {
		return nil, err
	}
	infoTags, err := jsonObject(row.InfoTags)
	if err != nil {
		return nil, err
	}
	runTags, err := jsonObject(row.RunTags)
	if err != nil {
		return nil, err
	}
	errObj, err := jsonObject(row.Error)
	if err != nil {
		return nil, err
	}
	obi, err := jsonObject(row.OptionalBenchmarkInfo)
	if err != nil {
		return nil, err
	}
	validation, err := jsonObject(row.Validation)
	if err != nil {
		return nil, err
	}
	ca, err := jsonObject(row.ChangeAnnotations)
	if err != nil {
		return nil, err
	}
	if ca == nil {
		ca = map[string]any{} // legacy serializer: change_annotations or {}
	}

	svs, svsType, err := resultSVS(row.Unit, nonNullFloats(row.Data), row.Error != nil)
	if err != nil {
		return nil, err
	}

	artifacts, err := r.store.ListResultArtifacts(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("load result artifacts: %w", err)
	}
	return &ResultDetail{Artifacts: artifacts,
		ID:                 row.ID,
		BenchmarkID:        stats.BenchmarkID(row.CaseID, row.CommitRepoUrl),
		RunID:              row.RunID,
		RunTags:            runTags,
		RunReason:          row.RunReason,
		BatchID:            row.BatchID,
		Timestamp:          safeJSONTime(row.Timestamp),
		CommitRepoURL:      row.CommitRepoUrl,
		HistoryFingerprint: row.HistoryFingerprint,
		Tags:               tags,
		Context:            contextTags,
		Info:               infoTags,
		Hardware: Hardware{
			ID:   row.HardwareID,
			Type: row.HardwareType,
			Name: row.HardwareName,
			Hash: row.HardwareHash,
		},
		Commit:       commitFromRow(row),
		Unit:         row.Unit,
		LessIsBetter: lessIsBetterPtr(row.Unit),
		TimeUnit:     row.TimeUnit,
		Iterations:   row.Iterations,
		Data:         finiteFloatPtrSlice(row.Data),
		Times:        finiteFloatPtrSlice(row.Times),
		Stats: Aggregates{
			Mean:   finiteFloatPtr(row.Mean),
			Min:    finiteFloatPtr(row.Min),
			Max:    finiteFloatPtr(row.Max),
			Median: finiteFloatPtr(row.Median),
			Q1:     finiteFloatPtr(row.Q1),
			Q3:     finiteFloatPtr(row.Q3),
			Stdev:  finiteFloatPtr(row.Stdev),
			Iqr:    finiteFloatPtr(row.Iqr),
		},
		Error:                 errObj,
		OptionalBenchmarkInfo: obi,
		Validation:            validation,
		ChangeAnnotations:     ca,
		SVS:                   finiteFloatPtr(svs),
		SVSType:               svsType,
	}, nil
}

// History returns the membership-filtered series for a fingerprint, each sample
// carrying its rolling-statistics block. The block is null for every sample when
// the series spans more than one unit (rolling stats across incompatible scales
// are meaningless).
func (r *Reader) History(ctx context.Context, fingerprint string) (*HistorySeries, error) {
	rows, err := r.store.SelectHistoryForFingerprint(ctx, fingerprint)
	if err != nil {
		return nil, fmt.Errorf("select history: %w", err)
	}
	samples, err := historySamples(rows)
	if err != nil {
		return nil, err
	}
	return &HistorySeries{HistoryFingerprint: fingerprint, Samples: samples}, nil
}

func historySamples(rows []storage.HistoryRow) ([]HistorySample, error) {
	singleUnit := true
	if len(rows) > 0 {
		firstUnit := rows[0].Unit
		for _, row := range rows[1:] {
			if !sameUnitPtr(firstUnit, row.Unit) {
				singleUnit = false
				break
			}
		}
	}
	kept, err := buildHistoryPoints(rows)
	if err != nil {
		return nil, err
	}
	samples := make([]HistorySample, 0, len(kept))
	points := make([]stats.SeriesPoint, 0, len(kept))
	for _, item := range kept {
		row := rows[item.rowIndex]
		runTags, err := jsonObject(row.RunTags)
		if err != nil {
			return nil, fmt.Errorf("decode history run tags: %w", err)
		}
		if runTags == nil {
			runTags = map[string]any{}
		}
		info, err := jsonObject(row.InfoTags)
		if err != nil {
			return nil, fmt.Errorf("decode history info: %w", err)
		}
		if info == nil {
			info = map[string]any{}
		}
		changeAnnotations, err := jsonObject(row.ChangeAnnotations)
		if err != nil {
			return nil, fmt.Errorf("decode history change annotations: %w", err)
		}
		if changeAnnotations == nil {
			changeAnnotations = map[string]any{}
		}
		points = append(points, item.point)
		samples = append(samples, HistorySample{
			BenchmarkResultID: row.ID,
			ResultTimestamp:   safeJSONTime(row.Timestamp),
			Mean:              finiteFloatPtr(row.Mean),
			Data:              finiteFloatSlice(row.Data),
			SVS:               item.svs,
			SVSType:           item.svsType,
			Unit:              row.Unit,
			HardwareHash:      row.HardwareHash,
			CommitHash:        row.CommitSha,
			CommitRepository:  row.CommitRepository,
			CommitMessage:     row.CommitMessage,
			CommitTimestamp:   safeJSONTimePtr(row.CommitTimestamp),
			RunTags:           runTags,
			Info:              info,
			ChangeAnnotations: changeAnnotations,
		})
	}
	if singleUnit && len(samples) > 0 {
		rolling := stats.RollingStatsForSeries(points, false, stats.DistributionCommitsDefault)
		for i := range samples {
			samples[i].ZScoreStats = zscoreStatsFrom(rolling[i])
		}
	}
	return samples, nil
}

// HistoryForResult loads a result, then returns the history series for its
// fingerprint. The result itself need not be a member (it may be errored).
func (r *Reader) HistoryForResult(ctx context.Context, id string) (*HistorySeries, error) {
	row, err := r.store.GetBenchmarkResultByID(ctx, id)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("load result: %w", err)
	}
	return r.History(ctx, row.HistoryFingerprint)
}

// commitFromRow builds the commit subset, or nil when the result has no commit.
func commitFromRow(row storage.ResultDetailRow) *Commit {
	if row.CommitID == nil {
		return nil
	}
	return &Commit{
		ID:              *row.CommitID,
		Sha:             derefString(row.CommitSha),
		Repository:      derefString(row.CommitRepository),
		Message:         derefString(row.CommitMessage),
		Timestamp:       safeJSONTimePtr(row.CommitTimestamp),
		IsDefaultBranch: row.CommitIsDefaultBranch,
	}
}

// lessIsBetterPtr derives the unit's orientation, returning nil for a null or
// unrecognized unit so an errored result with an unvalidated raw unit never 500s.
func lessIsBetterPtr(unit *string) *bool {
	if unit == nil {
		return nil
	}
	lib, err := units.LessIsBetter(*unit)
	if err != nil {
		return nil
	}
	return &lib
}

// resultSVS computes a result's single value summary. The type is always
// derivable from the unit; the value is nil for an errored result or one with no
// measurements.
func resultSVS(unit *string, data []float64, errored bool) (*float64, string, error) {
	if errored || len(data) == 0 {
		// A failed or measurement-less result has no single value. Its unit is
		// stored raw and may be unrecognized (errored results skip unit
		// validation), so a failed direction lookup must not fail the read: fall
		// back to the "n/a" type rather than returning an error.
		svsType, err := stats.SVSType(unit, defaultSVSMode)
		if err != nil {
			svsType = "n/a"
		}
		return nil, svsType, nil
	}
	svsType, err := stats.SVSType(unit, defaultSVSMode)
	if err != nil {
		return nil, "", err
	}
	v, err := stats.SingleValueSummary(data, unit, defaultSVSMode)
	if err != nil {
		return nil, "", err
	}
	return &v, svsType, nil
}

// errNonFiniteHistorySVS marks a pre-existing history row whose stored
// measurements are non-empty but produce a NaN or infinite summary. Callers
// skip only this condition while still propagating data-integrity errors such
// as empty data or an unrecognized unit.
var errNonFiniteHistorySVS = errors.New("history sample has a non-finite single value summary")

// historySVS computes a history point's single value summary. Membership
// guarantees a non-errored result with data, so the value is never null; an
// empty-data row would be a data-integrity error rather than a valid point.
func historySVS(unit *string, data []float64) (float64, string, error) {
	if len(data) == 0 {
		return 0, "", fmt.Errorf("history sample has no single value summary (empty data)")
	}
	svsType, err := stats.SVSType(unit, defaultSVSMode)
	if err != nil {
		return 0, "", err
	}
	v, err := stats.SingleValueSummary(data, unit, defaultSVSMode)
	if err != nil {
		return 0, "", err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, "", errNonFiniteHistorySVS
	}
	return v, svsType, nil
}

type keptHistoryRow struct {
	rowIndex int
	svs      float64
	svsType  string
	point    stats.SeriesPoint
}

func rowCommitTime(row storage.HistoryRow) time.Time {
	if row.CommitTimestamp == nil {
		return time.Time{}
	}
	return row.CommitTimestamp.UTC()
}

// buildHistoryPoints computes finite single-value summaries and segment points
// for history rows. Rows whose non-empty data yields a non-finite summary are
// dropped while preserving their segment annotations: annotations from dropped
// rows apply to all surviving rows sharing the same original commit timestamp
// (preserving first-override priority), and carry forward to the next commit
// timestamp only when no rows at that timestamp survive. Data-integrity errors
// (such as empty data, unknown units, or corrupt annotations) are returned.
func buildHistoryPoints(rows []storage.HistoryRow) ([]keptHistoryRow, error) {
	type parsedRow struct {
		ann     segmentAnnotations
		keptIdx int
	}
	parsed := make([]parsedRow, len(rows))
	kept := make([]keptHistoryRow, 0, len(rows))
	for i, row := range rows {
		ann, err := decodeSegmentAnnotations(row.ChangeAnnotations)
		if err != nil {
			return nil, err
		}
		svs, svsType, err := historySVS(row.Unit, row.Data)
		if err != nil {
			if errors.Is(err, errNonFiniteHistorySVS) {
				parsed[i] = parsedRow{ann: ann, keptIdx: -1}
				continue
			}
			return nil, err
		}
		ct := time.Time{}
		if row.CommitTimestamp != nil {
			ct = *row.CommitTimestamp
		}
		idx := len(kept)
		kept = append(kept, keptHistoryRow{
			rowIndex: i,
			svs:      svs,
			svsType:  svsType,
			point: stats.SeriesPoint{
				CommitTimestamp:          ct,
				ResultTimestamp:          row.Timestamp,
				SVS:                      svs,
				BeginsDistributionChange: ann.begins,
				BaselineOverride:         ann.override,
			},
		})
		parsed[i] = parsedRow{ann: ann, keptIdx: idx}
	}
	if len(kept) == 0 {
		return kept, nil
	}

	// Group rows by original commit timestamp in chronological order, keeping
	// input order within each timestamp so override priority matches
	// stats.RollingStatsForSeries.
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		return rowCommitTime(rows[a]).Compare(rowCommitTime(rows[b]))
	})

	var carried *segmentAnnotations
	for start := 0; start < len(order); {
		ts := rowCommitTime(rows[order[start]])
		end := start + 1
		for end < len(order) && rowCommitTime(rows[order[end]]).Equal(ts) {
			end++
		}

		var (
			groupBegins              bool
			groupFirstOverride       *float64
			firstOverrideFromDropped bool
			anySurvivingBegins       bool
			droppedBegins            bool
			surviving                []int
		)
		for _, idx := range order[start:end] {
			p := parsed[idx]
			if p.ann.begins {
				groupBegins = true
				if p.keptIdx < 0 {
					droppedBegins = true
				} else {
					anySurvivingBegins = true
				}
			}
			if p.ann.override != nil {
				if groupFirstOverride == nil {
					groupFirstOverride = p.ann.override
					firstOverrideFromDropped = p.keptIdx < 0
				}
			}
			if p.keptIdx >= 0 {
				surviving = append(surviving, p.keptIdx)
			}
		}

		// Attach a promoted or carried boundary to the first survivor of the
		// commit timestamp only. RollingStatsForSeries assigns every row at
		// that commit rank to the same segment, and increments segment_id once
		// per boundary flag, so duplicating a flag across tied survivors would
		// advance segment_id multiple times.
		switch {
		case len(surviving) == 0:
			if groupBegins || groupFirstOverride != nil {
				carried = &segmentAnnotations{
					begins:   groupBegins,
					override: groupFirstOverride,
				}
			}
		case groupBegins || groupFirstOverride != nil:
			carried = nil
			first := &kept[surviving[0]].point
			if droppedBegins && !anySurvivingBegins {
				first.BeginsDistributionChange = true
			}
			if firstOverrideFromDropped && groupFirstOverride != nil {
				first.BaselineOverride = groupFirstOverride
			}
		case carried != nil:
			first := &kept[surviving[0]].point
			first.BeginsDistributionChange = carried.begins
			first.BaselineOverride = carried.override
			carried = nil
		}

		start = end
	}
	return kept, nil
}

var (
	minJSONTime = time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)
	maxJSONTime = time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
)

// safeJSONTime clamps t to the RFC 3339 year range [0, 9999] so Go's JSON
// encoder never fails on a pre-existing stored row whose timestamp predates
// ingest validation.
func safeJSONTime(t time.Time) time.Time {
	u := t.UTC()
	if y := u.Year(); y < 0 {
		return minJSONTime
	} else if y > 9999 {
		return maxJSONTime
	}
	return u
}

func safeJSONTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	clamped := safeJSONTime(*t)
	return &clamped
}

// restoreSavedCommitTimestamp returns saved unless it was clamped to RFC 3339
// bounds when saving the report and live holds the original out-of-range time.
func restoreSavedCommitTimestamp(saved, live *time.Time) *time.Time {
	if saved != nil && live != nil {
		u := live.UTC()
		if (saved.Equal(maxJSONTime) && u.After(maxJSONTime)) ||
			(saved.Equal(minJSONTime) && u.Before(minJSONTime)) {
			return live
		}
	}
	return saved
}

// finiteFloatPtr drops NaN and infinite values read from pre-existing rows so
// JSON responses stay encodable instead of dropping the connection.
func finiteFloatPtr(v *float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return nil
	}
	return v
}

func finiteFloatPtrSlice(xs []*float64) []*float64 {
	if xs == nil {
		return nil
	}
	out := make([]*float64, len(xs))
	for i, v := range xs {
		out[i] = finiteFloatPtr(v)
	}
	return out
}

func finiteFloatSlice(xs []float64) []float64 {
	if xs == nil {
		return nil
	}
	out := make([]float64, 0, len(xs))
	for _, v := range xs {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			out = append(out, v)
		}
	}
	return out
}

// jsonObject decodes a jsonb column into a map, returning nil for a NULL
// column. Numbers that float64 can represent without losing digits decode to
// float64; larger integers and higher-precision decimals stay jsontext.Value so
// HTTP responses emit their exact stored digits.
func jsonObject(b []byte) (map[string]any, error) {
	if len(b) == 0 {
		return nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m, json.WithUnmarshalers(exactJSONNumberUnmarshaler())); err != nil {
		return nil, fmt.Errorf("decode json object: %w", err)
	}
	return m, nil
}

func exactJSONNumberUnmarshaler() *json.Unmarshalers {
	return json.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *any) error {
		if dec.PeekKind() != '0' {
			return errors.ErrUnsupported
		}
		raw, err := dec.ReadValue()
		if err != nil {
			return err
		}
		s := string(raw)
		if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) &&
			canonicalJSONNumber(s) == formatNumber(f) {
			*dst = f
			return nil
		}
		*dst = raw.Clone()
		return nil
	})
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
