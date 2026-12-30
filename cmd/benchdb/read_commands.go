package main

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"go.kenn.io/benchdb/sdk/go/benchdb"
)

type compareConfig struct {
	server        serverTarget
	baseline      string
	contender     string
	threshold     float64
	thresholdSet  bool
	thresholdZ    float64
	thresholdZSet bool
}

type seriesListConfig struct {
	server      serverTarget
	q           string
	hardware    string
	repository  string
	fingerprint string
	activeSince string
	activeUntil string
	cursor      string
	pageSize    int64
	pageSizeSet bool
}

func compareCommand(stdout io.Writer) *cobra.Command {
	return newCompareCommand(stdout, runCompareConfig)
}

func newCompareCommand(
	stdout io.Writer,
	run func(context.Context, compareConfig, io.Writer) error,
) *cobra.Command {
	var cfg compareConfig
	cmd := configureCommand(&cobra.Command{
		Use:   "compare <baseline-id> <contender-id>",
		Short: "Compare two benchmark results.",
		Args: func(cmd *cobra.Command, args []string) error {
			cfg.thresholdSet = cmd.Flags().Changed("threshold")
			cfg.thresholdZSet = cmd.Flags().Changed("threshold-z")
			switch {
			case len(args) == 0:
				return commandUsageError(cmd, "missing baseline benchmark result id")
			case len(args) == 1:
				return commandUsageError(cmd, "missing contender benchmark result id")
			case len(args) > 2:
				return commandUsageError(cmd, "too many benchmark result ids")
			}
			cfg.baseline = args[0]
			cfg.contender = args[1]
			return cfg.server.resolve(cmd)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), cfg, stdout)
		},
	})
	cmd.Flags().StringVar(&cfg.server.url, "server", "", "BenchDB server base URL (default: BENCHDB_SERVER_URL, then the saved server)")
	cmd.Flags().Float64Var(&cfg.threshold, "threshold", 0, "pairwise percent-change threshold")
	cmd.Flags().Float64Var(&cfg.thresholdZ, "threshold-z", 0, "lookback z-score threshold")
	return cmd
}

func runCompareConfig(ctx context.Context, cfg compareConfig, stdout io.Writer) error {
	client, err := connect(cfg.server, "", tokenForRemote)
	if err != nil {
		return err
	}
	params := &benchdb.CompareBenchmarkResultsQuery{
		BaselineResultID:  cfg.baseline,
		ContenderResultID: cfg.contender,
	}
	if cfg.thresholdSet {
		params.Threshold = &cfg.threshold
	}
	if cfg.thresholdZSet {
		params.ThresholdZ = &cfg.thresholdZ
	}

	resp, err := client.CompareBenchmarkResultsWithResponse(ctx, &benchdb.CompareBenchmarkResultsRequestOptions{Query: params}, bearerRequestEditor(client.bearer))
	if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
		return fmt.Errorf("compare results from %s: %w", cfg.server.url, err)
	}
	if resp.JSON200 == nil {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return writeJSONLine(stdout, resp.JSON200)
}

func seriesListCommand(stdout io.Writer) *cobra.Command {
	return newSeriesListCommand(stdout, runSeriesListConfig)
}

func newSeriesListCommand(
	stdout io.Writer,
	run func(context.Context, seriesListConfig, io.Writer) error,
) *cobra.Command {
	var cfg seriesListConfig
	cmd := configureCommand(&cobra.Command{
		Use:   "list",
		Short: "List benchmark series.",
		Args: func(cmd *cobra.Command, args []string) error {
			cfg.pageSizeSet = cmd.Flags().Changed("page-size")
			switch {
			case len(args) > 0:
				return commandUsageError(cmd, "series list does not accept positional arguments")
			}
			return cfg.server.resolve(cmd)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), cfg, stdout)
		},
	})
	cmd.Flags().StringVar(&cfg.server.url, "server", "", "BenchDB server base URL (default: BENCHDB_SERVER_URL, then the saved server)")
	cmd.Flags().StringVar(&cfg.q, "q", "", "substring match on case name and case tags")
	cmd.Flags().StringVar(&cfg.hardware, "hardware", "", "hardware name")
	cmd.Flags().StringVar(&cfg.repository, "repository", "", "repository URL")
	cmd.Flags().StringVar(&cfg.fingerprint, "fingerprint", "", "history fingerprint")
	cmd.Flags().StringVar(&cfg.activeSince, "active-since", "", "latest commit at or after this RFC3339 instant")
	cmd.Flags().StringVar(&cfg.activeUntil, "active-until", "", "latest commit at or before this RFC3339 instant")
	cmd.Flags().StringVar(&cfg.cursor, "cursor", "", "pagination cursor")
	cmd.Flags().Int64Var(&cfg.pageSize, "page-size", 0, "page size")
	return cmd
}

func runSeriesListConfig(ctx context.Context, cfg seriesListConfig, stdout io.Writer) error {
	client, err := connect(cfg.server, "", tokenForRemote)
	if err != nil {
		return err
	}
	params := benchdb.ListSeriesQuery{
		Q:           optionalString(cfg.q),
		Hardware:    optionalString(cfg.hardware),
		Repository:  optionalString(cfg.repository),
		Fingerprint: optionalString(cfg.fingerprint),
		ActiveSince: optionalString(cfg.activeSince),
		ActiveUntil: optionalString(cfg.activeUntil),
		Cursor:      optionalString(cfg.cursor),
	}
	if cfg.pageSizeSet {
		params.PageSize = &cfg.pageSize
	}

	resp, err := client.ListSeriesWithResponse(ctx, &benchdb.ListSeriesRequestOptions{Query: &params}, bearerRequestEditor(client.bearer))
	if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
		return fmt.Errorf("list series from %s: %w", cfg.server.url, err)
	}
	if resp.JSON200 == nil {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return writeJSONLine(stdout, resp.JSON200)
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
