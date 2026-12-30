package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/sdk/go/benchdb"
)

const dashboardExample = `  # quixote.yaml
  name: quixote
  title: Quixote
  repository: https://github.com/org/quixote
  machines: [bench-01, bench-02]
  sections:
    - title: TPC-H
      benchmarks: [tpch-q*]
      total: tpch-total

  benchdb dashboards apply quixote.yaml --server https://bench.example.com`

func dashboardsCommand(stdout io.Writer) *cobra.Command {
	cmd := configureCommand(&cobra.Command{
		Use:     "dashboards",
		Short:   "Define pages of related benchmarks in YAML files.",
		Example: dashboardExample,
		Args:    cobra.NoArgs,
	})
	cmd.AddCommand(
		dashboardsApplyCommand(stdout),
		dashboardsValidateCommand(stdout),
		dashboardsListCommand(stdout),
		dashboardsGetCommand(stdout),
		dashboardsDeleteCommand(stdout),
	)
	return cmd
}

// dashboardServer holds the flags of the commands that talk to a server.
type dashboardServer struct {
	server serverTarget
	token  string
}

func (s *dashboardServer) flags(cmd *cobra.Command, writes bool) {
	cmd.Flags().StringVar(&s.server.url, "server", "", "BenchDB server base URL (default: BENCHDB_SERVER_URL, then the saved server)")
	if writes {
		cmd.Flags().StringVar(&s.token, "token", "", "API token (or saved login)")
	}
}

func (s *dashboardServer) client(cmd *cobra.Command, use tokenUse) (connection, error) {
	if err := s.server.resolve(cmd); err != nil {
		return connection{}, err
	}
	return connect(s.server, s.token, use)
}

func dashboardsApplyCommand(stdout io.Writer) *cobra.Command {
	var target dashboardServer
	cmd := configureCommand(&cobra.Command{
		Use:   "apply FILE...",
		Short: "Create or replace the dashboards that the files define.",
		Long: "Checks all files first, then creates each dashboard, or replaces the one with the same name. " +
			"Applying an unchanged file changes nothing. Dashboards without a file stay as they are.",
		Example: dashboardExample,
		RunE: func(cmd *cobra.Command, files []string) error {
			dashboards, err := readDashboards(cmd, files)
			if err != nil {
				return err
			}
			client, err := target.client(cmd, tokenAlways)
			if err != nil {
				return err
			}
			for _, dashboard := range dashboards {
				if err := applyDashboard(cmd.Context(), client, target.server.url, dashboard, stdout); err != nil {
					return err
				}
			}
			return nil
		},
	})
	target.flags(cmd, true)
	return cmd
}

func applyDashboard(ctx context.Context, client connection, server string, dashboard service.Dashboard, stdout io.Writer) error {
	raw, err := json.Marshal(dashboard)
	if err != nil {
		return fmt.Errorf("encode dashboard %s: %w", dashboard.Name, err)
	}
	var body benchdb.PutDashboardBody
	if err := json.Unmarshal(raw, &body); err != nil {
		return fmt.Errorf("encode dashboard %s: %w", dashboard.Name, err)
	}
	resp, err := client.PutDashboardWithResponse(ctx, &benchdb.PutDashboardRequestOptions{
		PathParams: &benchdb.PutDashboardPath{Name: dashboard.Name}, Body: &body,
	}, bearerRequestEditor(client.bearer))
	if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
		return fmt.Errorf("apply dashboard %s to %s: %w", dashboard.Name, server, err)
	}
	if resp.JSON200 == nil {
		return fmt.Errorf("apply dashboard %s: %w", dashboard.Name, statusError(resp.HTTPResponse, resp.Body))
	}
	return writeJSONLine(stdout, struct {
		Name      string    `json:"name"`
		URL       string    `json:"url"`
		UpdatedAt time.Time `json:"updated_at"`
	}{dashboard.Name, strings.TrimRight(server, "/") + "/dashboards/" + dashboard.Name, resp.JSON200.UpdatedAt})
}

func dashboardsValidateCommand(stdout io.Writer) *cobra.Command {
	return configureCommand(&cobra.Command{
		Use:   "validate FILE...",
		Short: "Check dashboard files without a server.",
		RunE: func(cmd *cobra.Command, files []string) error {
			dashboards, err := readDashboards(cmd, files)
			if err != nil {
				return err
			}
			for i, dashboard := range dashboards {
				if err := writeJSONLine(stdout, map[string]string{"file": files[i], "name": dashboard.Name}); err != nil {
					return err
				}
			}
			return nil
		},
	})
}

// readDashboards reads and checks every file before anything is applied.
func readDashboards(cmd *cobra.Command, files []string) ([]service.Dashboard, error) {
	if len(files) == 0 {
		return nil, commandUsageError(cmd, "at least one file is required")
	}
	dashboards := make([]service.Dashboard, len(files))
	defined := map[string]string{}
	for i, file := range files {
		dashboard, err := readDashboard(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if other, ok := defined[dashboard.Name]; ok {
			return nil, fmt.Errorf("%s: %s defines the dashboard %q too", file, other, dashboard.Name)
		}
		defined[dashboard.Name], dashboards[i] = file, dashboard
	}
	return dashboards, nil
}

func readDashboard(file string) (service.Dashboard, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return service.Dashboard{}, err
	}
	var dashboard service.Dashboard
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true) // A misspelled field must not be ignored.
	if err := decoder.Decode(&dashboard); err != nil {
		if errors.Is(err, io.EOF) {
			return service.Dashboard{}, errors.New("the file is empty")
		}
		if fields, ok := errors.AsType[*yaml.TypeError](err); ok {
			// The library names Go types, which mean nothing to the file's author.
			problems := strings.Join(fields.Errors, "; ")
			problems = strings.NewReplacer(" in type service.DashboardSection", " in a section", " in type service.Dashboard", "").Replace(problems)
			return service.Dashboard{}, errors.New(problems)
		}
		return service.Dashboard{}, err
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return service.Dashboard{}, errors.New("a file defines one dashboard; put the next one into its own file")
	}
	return dashboard, dashboard.Normalize()
}

func dashboardsListCommand(stdout io.Writer) *cobra.Command {
	var target dashboardServer
	cmd := configureCommand(&cobra.Command{
		Use:   "list",
		Short: "List the dashboards on a server as JSON.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := target.client(cmd, tokenForRemote)
			if err != nil {
				return err
			}
			resp, err := client.ListDashboardsWithResponse(cmd.Context(), bearerRequestEditor(client.bearer))
			if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
				return fmt.Errorf("list dashboards on %s: %w", target.server.url, err)
			}
			if resp.JSON200 == nil {
				return statusError(resp.HTTPResponse, resp.Body)
			}
			return writeJSONLine(stdout, resp.JSON200)
		},
	})
	target.flags(cmd, false)
	return cmd
}

func dashboardsGetCommand(stdout io.Writer) *cobra.Command {
	var target dashboardServer
	cmd := configureCommand(&cobra.Command{
		Use:   "get NAME",
		Short: "Print a dashboard as YAML, ready to edit and apply.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := target.client(cmd, tokenForRemote)
			if err != nil {
				return err
			}
			resp, err := client.GetDashboardWithResponse(cmd.Context(), &benchdb.GetDashboardRequestOptions{
				PathParams: &benchdb.GetDashboardPath{Name: url.PathEscape(args[0])},
			}, bearerRequestEditor(client.bearer))
			if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
				return fmt.Errorf("get dashboard from %s: %w", target.server.url, err)
			}
			if resp.JSON200 == nil {
				return statusError(resp.HTTPResponse, resp.Body)
			}
			var dashboard service.Dashboard
			if err := json.Unmarshal(resp.Body, &dashboard); err != nil {
				return fmt.Errorf("decode dashboard: %w", err)
			}
			encoder := yaml.NewEncoder(stdout)
			encoder.SetIndent(2)
			return errors.Join(encoder.Encode(dashboard), encoder.Close())
		},
	})
	target.flags(cmd, false)
	return cmd
}

func dashboardsDeleteCommand(stdout io.Writer) *cobra.Command {
	var target dashboardServer
	cmd := configureCommand(&cobra.Command{
		Use:   "delete NAME",
		Short: "Delete a dashboard. The benchmark results stay.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := target.client(cmd, tokenAlways)
			if err != nil {
				return err
			}
			resp, err := client.DeleteDashboardWithResponse(cmd.Context(), &benchdb.DeleteDashboardRequestOptions{
				PathParams: &benchdb.DeleteDashboardPath{Name: url.PathEscape(args[0])},
			}, bearerRequestEditor(client.bearer))
			if err != nil && (resp == nil || resp.StatusCode/100 == 2) {
				return fmt.Errorf("delete dashboard on %s: %w", target.server.url, err)
			}
			if resp.StatusCode/100 != 2 {
				return statusError(resp.HTTPResponse, resp.Body)
			}
			return writeJSONLine(stdout, map[string]string{"deleted": args[0]})
		},
	})
	target.flags(cmd, true)
	return cmd
}
