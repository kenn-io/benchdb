package main

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"go.kenn.io/benchdb/sdk/go/benchdb"
)

type trendsConfig struct {
	server     serverTarget
	repository string
	hardware   string
	names      []string
	since      string
	until      string
	commits    int64
	commitsSet bool
}

func trendsCommand(stdout io.Writer) *cobra.Command {
	return newTrendsCommand(stdout, runTrendsConfig)
}

func newTrendsCommand(
	stdout io.Writer,
	run func(context.Context, trendsConfig, io.Writer) error,
) *cobra.Command {
	var cfg trendsConfig
	cmd := configureCommand(&cobra.Command{
		Use:   "trends",
		Short: "Show how a group of benchmarks changed on one machine.",
		Args: func(cmd *cobra.Command, args []string) error {
			cfg.commitsSet = cmd.Flags().Changed("commits")
			switch {
			case len(args) > 0:
				return commandUsageError(cmd, "trends does not accept positional arguments")
			case cfg.repository == "":
				return commandUsageError(cmd, "--repository is required")
			case cfg.hardware == "":
				return commandUsageError(cmd, "--hardware is required")
			case len(cfg.names) == 0:
				return commandUsageError(cmd, "--name is required")
			}
			return cfg.server.resolve(cmd)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), cfg, stdout)
		},
	})
	cmd.Flags().StringVar(&cfg.server.url, "server", "", "BenchDB server base URL (default: BENCHDB_SERVER_URL, then the saved server)")
	cmd.Flags().StringVar(&cfg.repository, "repository", "", "repository URL (required)")
	cmd.Flags().StringVar(&cfg.hardware, "hardware", "", "hardware name (required)")
	cmd.Flags().StringArrayVar(&cfg.names, "name", nil, "benchmark name; * stands for any text, as in 'suite-*' (required; repeat it for several)")
	cmd.Flags().StringVar(&cfg.since, "since", "", "only commits at or after this RFC3339 instant")
	cmd.Flags().StringVar(&cfg.until, "until", "", "only commits at or before this RFC3339 instant")
	cmd.Flags().Int64Var(&cfg.commits, "commits", 0, "keep this many of the newest commits")
	return cmd
}

func runTrendsConfig(ctx context.Context, cfg trendsConfig, stdout io.Writer) error {
	client, err := connect(cfg.server, "", tokenForRemote)
	if err != nil {
		return err
	}
	params := benchdb.GetTrendsQuery{
		Repository: cfg.repository,
		Hardware:   cfg.hardware,
		Name:       cfg.names,
		Since:      optionalString(cfg.since),
		Until:      optionalString(cfg.until),
	}
	if cfg.commitsSet {
		params.Commits = &cfg.commits
	}
	resp, err := client.GetTrendsWithResponse(ctx, &benchdb.GetTrendsRequestOptions{Query: &params}, bearerRequestEditor(client.bearer))
	if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
		return fmt.Errorf("get trends from %s: %w", cfg.server.url, err)
	}
	if resp.JSON200 == nil {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return writeJSONLine(stdout, resp.JSON200)
}
