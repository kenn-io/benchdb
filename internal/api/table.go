package api

import (
	"context"
	"errors"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/benchdb/internal/service"
)

// TableInput selects results and the two properties that lay them out.
type TableInput struct {
	Repository string   `query:"repository" required:"true" minLength:"1" doc:"Repository URL."`
	Name       []string `query:"name,explode" required:"true" minItems:"1" maxItems:"50" doc:"Benchmark name. * stands for any text, as in suite-*. Repeat it for several names."`
	Rows       string   `query:"rows" required:"true" doc:"The property that the rows have: benchmark, machine, commit, tags.NAME for a tag of the benchmark, or run_tags.NAME for a tag of the run, such as run_tags.version."`
	Columns    string   `query:"columns" required:"true" doc:"The property that the columns have. The same choices as for rows."`
	Hardware   []string `query:"hardware,explode" maxItems:"20" doc:"Hardware name, in the order in which the table shows them. Repeat it for several. Without any, every machine with results counts."`
	Since      string   `query:"since" doc:"Only commits at or after this instant, RFC3339."`
	Until      string   `query:"until" doc:"Only commits at or before this instant, RFC3339."`
	Commits    int      `query:"commits" minimum:"0" maximum:"1000" doc:"Look at this many of the newest commits. Defaults to 10 if rows or columns are commits, to 500 with a run tag, and else to 100. With a run tag, only commits with this tag count."`
}

// TableOutput carries the table body.
type TableOutput struct {
	Body service.Table
}

func (h *ReadHandler) getTable(ctx context.Context, in *TableInput) (*TableOutput, error) {
	q := service.TableQuery{
		Repository: in.Repository, Machines: in.Hardware, Names: in.Name, Rows: in.Rows, Columns: in.Columns, Commits: in.Commits,
	}
	if err := parseUTCBound(in.Since, "since", &q.Since); err != nil {
		return nil, err
	}
	if err := parseUTCBound(in.Until, "until", &q.Until); err != nil {
		return nil, err
	}
	table, err := h.reader.Table(ctx, q)
	if invalid, ok := errors.AsType[*service.ValidationError](err); ok {
		return nil, huma.Error422UnprocessableEntity(invalid.Message)
	}
	if err != nil {
		return nil, mapReadError(err)
	}
	return &TableOutput{Body: *table}, nil
}
