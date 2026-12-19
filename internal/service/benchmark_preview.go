package service

import (
	"context"
	"errors"
	"time"

	"go.kenn.io/benchdb/internal/storage"
)

type PreviewChoice struct {
	BenchmarkID string         `json:"benchmark_id"`
	Name        string         `json:"name"`
	Repository  string         `json:"repository"`
	Tags        map[string]any `json:"tags"`
	Machine     string         `json:"machine"`
	Unit        string         `json:"unit"`
}

type PreviewMeasurement struct {
	BenchmarkPreviewPoint
	RunID              string         `json:"run_id"`
	HistoryFingerprint string         `json:"history_fingerprint"`
	Context            map[string]any `json:"context"`
}

type PreviewPage struct {
	Choices    []PreviewChoice      `json:"choices"`
	Points     []PreviewMeasurement `json:"points"`
	Limited    bool                 `json:"limited" doc:"At least one benchmark on this page has history outside its stored preview."`
	NextCursor *BenchmarkCursor     `json:"-"`
}

// BenchmarkPreview filters stored points by commit time, independently of the
// latest commit used for verdicts. Only a single selected track needs facts.
func (r *Reader) BenchmarkPreview(ctx context.Context, q BenchmarkQuery, unit string, since, until *time.Time) (*PreviewPage, error) {
	if q.PageSize <= 0 {
		q.PageSize = listPageSizeDefault
	}
	q.PageSize = min(q.PageSize, listPageSizeMax)
	rows, err := r.store.SelectPreviewPage(ctx, storage.BenchmarkListParams{
		Repository: q.Repository, BenchmarkID: q.BenchmarkID, Hardware: q.Hardware,
		Cursor: q.Cursor, PageSize: int32(q.PageSize + 1),
	})
	if err != nil {
		return nil, err
	}
	out := &PreviewPage{}
	if len(rows) > q.PageSize {
		rows = rows[:q.PageSize]
		last := rows[len(rows)-1]
		out.NextCursor = &BenchmarkCursor{Status: last.Status, Name: last.CaseName, ID: last.BenchmarkID}
	}
	var selected []BenchmarkPreviewPoint
	for _, b := range rows {
		tracks, err := windowedPreview(b.PreviewTracks, nil)
		if err != nil {
			return nil, err
		}
		tags, err := jsonObject(b.CaseTags)
		if err != nil {
			return nil, err
		}
		remaining := b.PointCount
		for _, track := range tracks {
			remaining -= int64(len(track.Points))
			seen := map[string]bool{}
			for _, point := range track.Points {
				if since != nil && point.CommitTimestamp.Before(*since) || until != nil && point.CommitTimestamp.After(*until) {
					continue
				}
				u := derefString(point.Unit)
				if unit != "" {
					if u == unit {
						selected = append(selected, point)
					}
				} else if !seen[u] {
					seen[u] = true
					out.Choices = append(out.Choices, PreviewChoice{
						BenchmarkID: b.BenchmarkID, Name: b.CaseName, Tags: tags,
						Repository: b.Repository, Machine: track.MachineName, Unit: u,
					})
				}
			}
		}
		out.Limited = out.Limited || remaining > 0
	}
	if len(selected) == 0 {
		return out, nil
	}
	if len(selected) > benchmarkPreviewLen {
		return nil, errors.New("selected preview exceeds one track")
	}
	ids := make([]string, len(selected))
	for i, p := range selected {
		ids[i] = p.ResultID
	}
	details, err := r.store.SelectPreviewDetails(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]storage.PreviewDetail, len(details))
	for _, d := range details {
		byID[d.ID] = d
	}
	for _, p := range selected {
		d, ok := byID[p.ResultID]
		if !ok {
			return nil, ErrNotFound
		}
		tags, err := jsonObject(d.ContextTags)
		if err != nil {
			return nil, err
		}
		out.Points = append(out.Points, PreviewMeasurement{BenchmarkPreviewPoint: p, RunID: d.RunID, HistoryFingerprint: d.HistoryFingerprint, Context: tags})
	}
	return out, nil
}
