package api

import (
	"context"

	"go.kenn.io/benchdb/internal/service"
)

// TrendsInput selects a group of benchmarks on one machine.
type TrendsInput struct {
	Repository string   `query:"repository" required:"true" minLength:"1" doc:"Repository URL."`
	Hardware   string   `query:"hardware" required:"true" minLength:"1" doc:"Hardware name."`
	Name       []string `query:"name,explode" required:"true" minItems:"1" maxItems:"51" doc:"Benchmark name. * stands for any text, as in suite-*. Repeat it for several names."`
	Since      string   `query:"since" doc:"Only commits at or after this instant, RFC3339."`
	Until      string   `query:"until" doc:"Only commits at or before this instant, RFC3339."`
	Commits    int      `query:"commits" default:"500" minimum:"1" maximum:"1000" doc:"Keep this many of the newest commits."`
}

// TrendsOutput carries the trends body.
type TrendsOutput struct {
	Body service.Trends
}

func (h *ReadHandler) getTrends(ctx context.Context, in *TrendsInput) (*TrendsOutput, error) {
	q := service.TrendQuery{Repository: in.Repository, Hardware: in.Hardware, Names: in.Name, Commits: in.Commits}
	if err := parseUTCBound(in.Since, "since", &q.Since); err != nil {
		return nil, err
	}
	if err := parseUTCBound(in.Until, "until", &q.Until); err != nil {
		return nil, err
	}
	trends, err := h.reader.Trends(ctx, q)
	if err != nil {
		return nil, mapReadError(err)
	}
	return &TrendsOutput{Body: *trends}, nil
}
