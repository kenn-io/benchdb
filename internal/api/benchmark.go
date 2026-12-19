package api

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
	"go.kenn.io/benchdb/internal/units"
)

type ListBenchmarksInput struct {
	Q           string `query:"q" doc:"Substring match on benchmark name and tags."`
	Hardware    string `query:"hardware" doc:"Only this machine's track of each benchmark: its status, latest value and history."`
	Repository  string `query:"repository" doc:"Filter by repository URL."`
	BenchmarkID string `query:"benchmark_id" doc:"Filter by stable benchmark identifier."`
	ActiveSince string `query:"active_since" doc:"Only machine tracks whose latest commit is at or after this instant, RFC3339."`
	ActiveUntil string `query:"active_until" doc:"Only machine tracks whose latest commit is at or before this instant, RFC3339."`
	Status      string `query:"status" enum:"regressed,improved,stable,insufficient" doc:"Only benchmarks with this status."`
	Cursor      string `query:"cursor" doc:"Pagination cursor from a previous page."`
	PageSize    int    `query:"page_size" default:"100" doc:"Page size (max 1000)."`
}

// BenchmarkPage is one page of benchmarks, regressions first, then by name.
// Status counts cover every benchmark the filters other than status match.
type BenchmarkPage struct {
	Benchmarks      []service.BenchmarkListItem   `json:"benchmarks"`
	StatusCounts    service.BenchmarkStatusCounts `json:"status_counts"`
	StatusesPending bool                          `json:"statuses_pending" doc:"A queued recompute can still change benchmarks in the repository filter; statuses settle within seconds."`
	NextPageCursor  *string                       `json:"next_page_cursor"`
}

type ListBenchmarksOutput struct {
	Body BenchmarkPage
}

type BenchmarkPathInput struct {
	BenchmarkID string `path:"benchmark_id" doc:"Stable benchmark identifier."`
}

type BenchmarkHistoryOutput struct {
	Body service.BenchmarkHistory
}

func (h *ReadHandler) getBenchmarks(ctx context.Context, in *ListBenchmarksInput) (*ListBenchmarksOutput, error) {
	q := service.BenchmarkQuery{PageSize: in.PageSize}
	setIfNonEmpty(&q.Q, in.Q)
	setIfNonEmpty(&q.Hardware, in.Hardware)
	setIfNonEmpty(&q.Repository, in.Repository)
	setIfNonEmpty(&q.BenchmarkID, in.BenchmarkID)
	setIfNonEmpty(&q.Status, in.Status)
	if err := parseUTCBound(in.ActiveSince, "active_since", &q.ActiveSince); err != nil {
		return nil, err
	}
	if err := parseUTCBound(in.ActiveUntil, "active_until", &q.ActiveUntil); err != nil {
		return nil, err
	}
	if in.Cursor != "" && in.Cursor != "null" {
		cursor, err := decodeBenchmarkCursor(in.Cursor)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity("invalid cursor: " + err.Error())
		}
		q.Cursor = cursor
	}
	result, err := h.reader.ListBenchmarks(ctx, q)
	if err != nil {
		return nil, mapReadError(err)
	}
	body := BenchmarkPage{
		Benchmarks:      result.Benchmarks,
		StatusCounts:    result.StatusCounts,
		StatusesPending: result.StatusesPending,
	}
	if result.NextCursor != nil {
		encoded := encodeBenchmarkCursor(*result.NextCursor)
		body.NextPageCursor = &encoded
	}
	return &ListBenchmarksOutput{Body: body}, nil
}

func (h *ReadHandler) getBenchmarkHistory(ctx context.Context, in *BenchmarkPathInput) (*BenchmarkHistoryOutput, error) {
	history, err := h.reader.BenchmarkHistory(ctx, in.BenchmarkID)
	if err != nil {
		return nil, mapReadError(err)
	}
	return &BenchmarkHistoryOutput{Body: *history}, nil
}

// encodeBenchmarkCursor renders the opaque benchmark page token:
// base64(std) of "<status>|<benchmark id>|<name>". Status and ID never contain
// the separator, so the name, which can, goes last.
func encodeBenchmarkCursor(c service.BenchmarkCursor) string {
	raw := c.Status + cursorSeparator + c.ID + cursorSeparator + c.Name
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

// decodeBenchmarkCursor reverses encodeBenchmarkCursor.
func decodeBenchmarkCursor(token string) (*service.BenchmarkCursor, error) {
	decoded, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(string(decoded), cursorSeparator, 3)
	if len(parts) != 3 {
		return nil, &cursorError{reason: "missing separator"}
	}
	switch parts[0] {
	case "regressed", "improved", "stable", "insufficient":
	default:
		return nil, &cursorError{reason: "unknown status " + parts[0]}
	}
	return &service.BenchmarkCursor{Status: parts[0], ID: parts[1], Name: parts[2]}, nil
}

type TracksInput struct {
	Repository string `query:"repository" doc:"Filter by repository URL."`
	Cursor     string `query:"cursor" doc:"Next track cursor from the preceding page."`
	PageSize   int    `query:"page_size" default:"500" minimum:"1" maximum:"500"`
}

type TracksOutput struct {
	Body struct {
		Tracks         []service.TrackChoice `json:"tracks"`
		NextPageCursor *string               `json:"next_page_cursor"`
	}
}

const trackPrefix = "1" + cursorSeparator

// Only the machine name may contain separators. Preserve it exactly,
// including an empty name.
func decodeTrack(token string) (storage.TrackKey, error) {
	data, err := base64.RawURLEncoding.DecodeString(token)
	payload, known := strings.CutPrefix(string(data), trackPrefix)
	id, machine, ok := strings.Cut(payload, cursorSeparator)
	_, idErr := hex.DecodeString(id)
	if err != nil || !known || !ok || len(id) != 32 || idErr != nil ||
		!utf8.ValidString(machine) || strings.IndexByte(machine, 0) >= 0 {
		return storage.TrackKey{}, huma.Error422UnprocessableEntity("invalid track")
	}
	return storage.TrackKey{BenchmarkID: id, Machine: machine}, nil
}

func (h *ReadHandler) getTracks(ctx context.Context, in *TracksInput) (*TracksOutput, error) {
	var after storage.TrackKey
	if in.Cursor != "" {
		key, err := decodeTrack(in.Cursor)
		if err != nil {
			return nil, err
		}
		after = key
	}
	var repo *string
	setIfNonEmpty(&repo, in.Repository)
	tracks, err := h.reader.BenchmarkTracks(ctx, repo, after, in.PageSize)
	if err != nil {
		return nil, mapReadError(err)
	}
	out := &TracksOutput{}
	if len(tracks) > in.PageSize {
		tracks = tracks[:in.PageSize]
		out.Body.NextPageCursor = &tracks[len(tracks)-1].Track
	}
	for i, t := range tracks {
		tracks[i].Track = base64.RawURLEncoding.EncodeToString([]byte(trackPrefix + t.BenchmarkID + cursorSeparator + t.Machine))
	}
	out.Body.Tracks = tracks
	return out, nil
}

type TrackHistoryInput struct {
	Track      string `query:"track" required:"true" doc:"Opaque key from /api/benchmark-tracks."`
	Repository string `query:"repository" doc:"Filter by repository URL."`
	Since      string `query:"since" required:"true" doc:"Inclusive lower commit time, RFC3339."`
	Until      string `query:"until" required:"true" doc:"Inclusive upper commit time, at most 31 days after since."`
	Unit       string `query:"unit" doc:"Omit to discover units. Set to page through measurements."`
	Cursor     string `query:"cursor" doc:"Next points cursor for these exact filters."`
	PageSize   int    `query:"page_size" default:"100" minimum:"1" maximum:"100" doc:"Members examined before skipping unusable summaries."`
}

type TrackHistoryOutput struct {
	Body struct {
		service.TrackPage
		NextPageCursor *string `json:"next_page_cursor"`
	}
}

const pointCursorVersion = 1

type pointCursor struct {
	Version                 int `json:"version"`
	Track, Repository, Unit string
	Since, Until            time.Time
	Before                  storage.SeriesMemberBound
}

func (cur pointCursor) matches(in *TrackHistoryInput, q storage.TrackQuery) bool {
	return cur.Version == pointCursorVersion && in.Unit != "" && cur.Unit == in.Unit &&
		cur.Track == in.Track && cur.Repository == in.Repository &&
		cur.Since.Equal(q.Since) && cur.Until.Equal(q.Until) &&
		cur.Before.ResultID != "" && strings.IndexByte(cur.Before.ResultID, 0) < 0 &&
		!cur.Before.CommitTimestamp.Before(q.Since) && !cur.Before.CommitTimestamp.After(q.Until)
}

func (h *ReadHandler) getTrackHistory(ctx context.Context, in *TrackHistoryInput) (*TrackHistoryOutput, error) {
	key, err := decodeTrack(in.Track)
	if err != nil {
		return nil, err
	}
	var since, until *time.Time
	if err := parseUTCBound(in.Since, "since", &since); err != nil {
		return nil, err
	}
	if err := parseUTCBound(in.Until, "until", &until); err != nil {
		return nil, err
	}
	if until.Before(*since) || until.Sub(*since) > 31*24*time.Hour {
		return nil, huma.Error422UnprocessableEntity("choose an ordered commit range of at most 31 days")
	}
	if in.Unit != "" && !units.Known(in.Unit) {
		return nil, huma.Error422UnprocessableEntity("unknown unit")
	}
	q := storage.TrackQuery{TrackKey: key, Since: *since, Until: *until, Unit: in.Unit}
	setIfNonEmpty(&q.Repository, in.Repository)
	if in.Cursor != "" {
		data, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		var cur pointCursor
		if err != nil || json.Unmarshal(data, &cur, json.RejectUnknownMembers(true)) != nil || !cur.matches(in, q) {
			return nil, huma.Error422UnprocessableEntity("invalid points cursor for these filters")
		}
		q.Before = cur.Before
	}
	page, err := h.reader.TrackHistory(ctx, q, in.PageSize)
	if err != nil {
		return nil, mapReadError(err)
	}
	out := &TrackHistoryOutput{}
	out.Body.TrackPage = *page
	if page.Next != nil {
		data, err := json.Marshal(pointCursor{
			Version: pointCursorVersion, Track: in.Track, Repository: in.Repository, Unit: in.Unit,
			Since: *since, Until: *until, Before: *page.Next,
		})
		if err != nil {
			return nil, err
		}
		out.Body.NextPageCursor = new(base64.RawURLEncoding.EncodeToString(data))
	}
	return out, nil
}
