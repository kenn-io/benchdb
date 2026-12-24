package service

import (
	"context"
	"time"

	"go.kenn.io/benchdb/internal/storage"
	"go.kenn.io/benchdb/internal/units"
)

type TrackChoice struct {
	BenchmarkID string         `json:"-"`
	Track       string         `json:"track"`
	Name        string         `json:"name"`
	Repository  string         `json:"repository"`
	Tags        map[string]any `json:"tags"`
	Machine     string         `json:"machine"`
}

func (r *Reader) BenchmarkTracks(ctx context.Context, repository *string, after storage.TrackKey, size int) ([]TrackChoice, error) {
	rows, err := r.store.SelectBenchmarkTracks(ctx, repository, after, int32(size+1))
	if err != nil {
		return nil, err
	}
	out := make([]TrackChoice, len(rows))
	for i, row := range rows {
		tags, err := jsonObject(row.Tags)
		if err != nil {
			return nil, err
		}
		out[i] = TrackChoice{
			BenchmarkID: row.BenchmarkID, Machine: row.Machine,
			Name: row.Name, Tags: tags, Repository: row.Repository,
		}
	}
	return out, nil
}

type TrackPoint struct {
	CommitTimestamp    time.Time      `json:"commit_timestamp"`
	ResultID           string         `json:"result_id"`
	Unit               string         `json:"unit"`
	Value              float64        `json:"value"`
	RunID              string         `json:"run_id"`
	HardwareID         string         `json:"hardware_id"`
	HistoryFingerprint string         `json:"history_fingerprint"`
	Context            map[string]any `json:"context"`
}

type TrackPage struct {
	Units  []string                   `json:"units"`
	Points []TrackPoint               `json:"points"`
	Next   *storage.SeriesMemberBound `json:"-"`
}

// TrackHistory discovers units or reads one page in descending commit order.
// Page raw members first so a skipped summary cannot stall the cursor.
func (r *Reader) TrackHistory(ctx context.Context, q storage.TrackQuery, size int) (*TrackPage, error) {
	// Both stores use microsecond timestamps. Round inward to stay within the requested range.
	if lower := q.Since.Truncate(time.Microsecond); lower.Before(q.Since) {
		q.Since = lower.Add(time.Microsecond)
	}
	q.Until = q.Until.Truncate(time.Microsecond)
	if q.Since.After(q.Until) {
		return &TrackPage{}, nil
	}

	q.Take = int32(size + 1)
	rows, err := r.store.SelectTrackHistory(ctx, q)
	if err != nil {
		return nil, err
	}
	page := &TrackPage{}
	if q.Unit == "" {
		for _, row := range rows {
			if units.Known(row.Unit) {
				page.Units = append(page.Units, row.Unit)
			}
		}
		return page, nil
	}
	if len(rows) > size {
		rows = rows[:size]
		page.Next = &rows[size-1].SeriesMemberBound
	}
	for _, row := range rows {
		v, _, err := historySVS(&row.Unit, row.Data)
		if err != nil {
			continue
		}
		tags, err := jsonObject(row.ContextTags)
		if err != nil {
			return nil, err
		}
		page.Points = append(page.Points, TrackPoint{
			CommitTimestamp: row.CommitTimestamp, ResultID: row.ResultID, RunID: row.RunID,
			Unit: row.Unit, Value: v, HardwareID: row.HardwareID, HistoryFingerprint: row.HistoryFingerprint, Context: tags,
		})
	}
	return page, nil
}
