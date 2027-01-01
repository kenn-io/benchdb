package main

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"github.com/spf13/cobra"
	"go.kenn.io/benchdb/sdk/go/benchdb"
)

type tableConfig struct {
	server     serverTarget
	repository string
	hardware   []string
	names      []string
	rows       string
	columns    string
	since      string
	until      string
	commits    int64
	commitsSet bool
}

func tableCommand(stdout io.Writer) *cobra.Command {
	return newTableCommand(stdout, runTableConfig)
}

func newTableCommand(
	stdout io.Writer,
	run func(context.Context, tableConfig, io.Writer) error,
) *cobra.Command {
	var cfg tableConfig
	cmd := configureCommand(&cobra.Command{
		Use:   "table",
		Short: "Lay out the newest results by two properties, such as machine and version.",
		Args: func(cmd *cobra.Command, args []string) error {
			cfg.commitsSet = cmd.Flags().Changed("commits")
			switch {
			case len(args) > 0:
				return commandUsageError(cmd, "table does not accept positional arguments")
			case cfg.repository == "":
				return commandUsageError(cmd, "--repository is required")
			case len(cfg.names) == 0:
				return commandUsageError(cmd, "--name is required")
			case cfg.rows == "" || cfg.columns == "":
				return commandUsageError(cmd, "--rows and --columns are required")
			}
			return cfg.server.resolve(cmd)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), cfg, stdout)
		},
	})
	cmd.Flags().StringVar(&cfg.server.url, "server", "", "BenchDB server base URL (default: BENCHDB_SERVER_URL, then the saved server)")
	cmd.Flags().StringVar(&cfg.repository, "repository", "", "repository URL (required)")
	cmd.Flags().StringArrayVar(&cfg.names, "name", nil, "benchmark name; * stands for any text, as in 'suite-*' (required; repeat it for several)")
	cmd.Flags().StringVar(&cfg.rows, "rows", "", "property of the rows: benchmark, machine, commit, tags.NAME, or run_tags.NAME (required)")
	cmd.Flags().StringVar(&cfg.columns, "columns", "", "property of the columns, with the same choices (required)")
	cmd.Flags().StringArrayVar(&cfg.hardware, "hardware", nil, "hardware name; repeat it for several (default: every machine with results)")
	cmd.Flags().StringVar(&cfg.since, "since", "", "only commits at or after this RFC3339 instant")
	cmd.Flags().StringVar(&cfg.until, "until", "", "only commits at or before this RFC3339 instant")
	cmd.Flags().Int64Var(&cfg.commits, "commits", 0, "look at this many of the newest commits (default: 10 if rows or columns are commits, 500 with a run tag, else 100)")
	return cmd
}

func runTableConfig(ctx context.Context, cfg tableConfig, stdout io.Writer) error {
	client, err := connect(cfg.server, "", tokenForRemote)
	if err != nil {
		return err
	}
	params := benchdb.GetTableQuery{
		Repository: cfg.repository,
		Hardware:   cfg.hardware,
		Name:       cfg.names,
		Rows:       cfg.rows,
		Columns:    cfg.columns,
		Since:      optionalString(cfg.since),
		Until:      optionalString(cfg.until),
	}
	if cfg.commitsSet {
		params.Commits = &cfg.commits
	}
	resp, err := client.GetTableWithResponse(ctx, &benchdb.GetTableRequestOptions{Query: &params}, bearerRequestEditor(client.bearer), inGivenOrder(map[string][]string{"name": cfg.names, "hardware": cfg.hardware}))
	if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
		return fmt.Errorf("get table from %s: %w", cfg.server.url, err)
	}
	if resp.JSON200 == nil {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return writeJSONLine(stdout, resp.JSON200)
}

// inGivenOrder sends repeated parameters as the caller wrote them. The generated
// client sorts them, and the table shows machines and benchmarks in this order.
func inGivenOrder(params map[string][]string) runtime.RequestEditorFn {
	return func(_ context.Context, req *http.Request) error {
		query := req.URL.Query()
		for name, values := range params {
			if len(values) > 0 {
				query[name] = values
			}
		}
		req.URL.RawQuery = query.Encode()
		return nil
	}
}
