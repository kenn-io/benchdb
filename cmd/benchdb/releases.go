package main

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"go.kenn.io/benchdb/sdk/go/benchdb"
)

type releasesConfig struct {
	server     serverTarget
	repository string
}

func releasesCommand(stdout io.Writer) *cobra.Command {
	var cfg releasesConfig
	cmd := configureCommand(&cobra.Command{
		Use:   "releases",
		Short: "List the releases of a repository with their commits.",
		Args: func(cmd *cobra.Command, args []string) error {
			switch {
			case len(args) > 0:
				return commandUsageError(cmd, "releases does not accept positional arguments")
			case cfg.repository == "":
				return commandUsageError(cmd, "--repository is required")
			}
			return cfg.server.resolve(cmd)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runReleases(cmd.Context(), cfg, stdout)
		},
	})
	cmd.Flags().StringVar(&cfg.server.url, "server", "", "BenchDB server base URL (default: BENCHDB_SERVER_URL, then the saved server)")
	cmd.Flags().StringVar(&cfg.repository, "repository", "", "repository URL (required)")
	return cmd
}

func runReleases(ctx context.Context, cfg releasesConfig, stdout io.Writer) error {
	client, err := connect(cfg.server, "", tokenForRemote)
	if err != nil {
		return err
	}
	resp, err := client.ListReleasesWithResponse(ctx,
		&benchdb.ListReleasesRequestOptions{Query: &benchdb.ListReleasesQuery{Repository: cfg.repository}}, bearerRequestEditor(client.bearer))
	if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
		return fmt.Errorf("list releases from %s: %w", cfg.server.url, err)
	}
	if resp.JSON200 == nil {
		return statusError(resp.HTTPResponse, resp.Body)
	}
	return writeJSONLine(stdout, resp.JSON200)
}
