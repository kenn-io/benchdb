package service

import (
	"context"
	"time"

	"go.kenn.io/benchdb/internal/storage"
	"go.kenn.io/benchdb/internal/units"
)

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
		// Copy the bound: a pointer into rows would keep every measurement.
		page.Next = new(rows[size-1].SeriesMemberBound)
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
			CommitTimestamp: safeJSONTime(row.CommitTimestamp), ResultID: row.ResultID, RunID: row.RunID,
			Unit: row.Unit, Value: v, HardwareID: row.HardwareID, HistoryFingerprint: row.HistoryFingerprint, Context: tags,
		})
	}
	return page, nil
}
