package api

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"strings"
	"time"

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

type TrackHistoryInput struct {
	BenchmarkID string `query:"benchmark_id" required:"true" pattern:"^[0-9a-f]{32}$" doc:"Benchmark identifier from /api/benchmarks."`
	Hardware    string `query:"hardware" doc:"Exact machine name, from machine_names in /api/benchmarks. Omit or leave empty to select the unnamed machine."`
	Repository  string `query:"repository" doc:"Filter by repository URL."`
	Since       string `query:"since" required:"true" doc:"Inclusive lower commit time, RFC3339."`
	Until       string `query:"until" required:"true" doc:"Inclusive upper commit time, at most 31 days after since."`
	Unit        string `query:"unit" doc:"Omit to list the units with results in the time range. Set to list the results in that unit, newest first."`
	Cursor      string `query:"cursor" doc:"Pagination cursor from a previous page with the same benchmark, hardware, repository, and unit."`
	PageSize    int    `query:"page_size" default:"100" minimum:"1" maximum:"100" doc:"Page size (max 100). Results that cannot be summarized count toward it but are left out."`
}

type TrackHistoryOutput struct {
	Body struct {
		service.TrackPage
		NextPageCursor *string `json:"next_page_cursor"`
	}
}

type pointCursor struct {
	BenchmarkID, Hardware, Repository, Unit string
	BeforeUnixMicro                         *int64
	BeforeResultID                          string
}

func (cur pointCursor) matches(in *TrackHistoryInput) bool {
	return in.Unit != "" && cur.Unit == in.Unit &&
		cur.BenchmarkID == in.BenchmarkID && cur.Hardware == in.Hardware && cur.Repository == in.Repository &&
		cur.BeforeUnixMicro != nil &&
		cur.BeforeResultID != "" && strings.IndexByte(cur.BeforeResultID, 0) < 0
}

func (h *ReadHandler) getTrackHistory(ctx context.Context, in *TrackHistoryInput) (*TrackHistoryOutput, error) {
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
	q := storage.TrackQuery{BenchmarkID: in.BenchmarkID, Machine: in.Hardware, Since: *since, Until: *until, Unit: in.Unit}
	setIfNonEmpty(&q.Repository, in.Repository)
	if in.Cursor != "" && in.Cursor != "null" {
		data, err := base64.RawURLEncoding.DecodeString(in.Cursor)
		var cur pointCursor
		if err != nil || json.Unmarshal(data, &cur, json.RejectUnknownMembers(true)) != nil || !cur.matches(in) {
			return nil, huma.Error422UnprocessableEntity("invalid points cursor for these filters")
		}
		q.Before = storage.SeriesMemberBound{
			CommitTimestamp: time.UnixMicro(*cur.BeforeUnixMicro).UTC(),
			ResultID:        cur.BeforeResultID,
		}
	}
	page, err := h.reader.TrackHistory(ctx, q, in.PageSize)
	if err != nil {
		return nil, mapReadError(err)
	}
	out := &TrackHistoryOutput{}
	out.Body.TrackPage = *page
	if page.Next != nil {
		us := page.Next.CommitTimestamp.UTC().UnixMicro()
		data, err := json.Marshal(pointCursor{
			BenchmarkID: in.BenchmarkID, Hardware: in.Hardware, Repository: in.Repository, Unit: in.Unit,
			BeforeUnixMicro: &us,
			BeforeResultID:  page.Next.ResultID,
		})
		if err != nil {
			return nil, err
		}
		out.Body.NextPageCursor = new(base64.RawURLEncoding.EncodeToString(data))
	}
	return out, nil
}
