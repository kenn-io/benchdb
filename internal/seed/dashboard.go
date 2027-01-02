package seed

import (
	"context"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
)

const queriesRepo = "https://github.com/benchdb/demo-queries"

// queryCommits are the suite's commits, one per day. factors holds what a
// commit multiplies a query's time by, from then on.
var queryCommits = []struct {
	message string
	factors map[int]float64
}{
	{"Add a benchmark for each query", nil},
	{"Report the plan of a slow query", nil},
	{"Share buffers between scans", nil},
	{"Name columns in parser errors", nil},
	{"Read dates without a copy", nil},
	{"Push filters into the scan", map[int]float64{1: 0.62, 6: 0.81}},
	{"Test queries on empty tables", nil},
	{"Update the column store", nil},
	{"Clean up temporary files after a crash", nil},
	{"Check for overflow when adding decimals", map[int]float64{1: 1.12, 5: 1.09}},
	{"Print row counts with a separator", nil},
	{"Choose the smaller side of a join", map[int]float64{3: 0.71, 7: 0.88}},
	{"Document the memory limit", nil},
	{"Split large groups between threads", map[int]float64{2: 0.84}},
	{"Rename the statistics module", nil},
	{"Keep statistics for text columns", nil},
	{"Sort with a stable order", map[int]float64{2: 1.07, 8: 1.31}},
	{"Fix a leak in the result cache", nil},
	{"Accept intervals in filters", nil},
	{"Skip row groups by their minimum and maximum", map[int]float64{6: 0.74}},
	{"Move tests of the parser", nil},
	{"Compare text without decoding it", map[int]float64{4: 0.77}},
	{"Update the compiler", nil},
	{"Reuse hash tables between batches", nil},
	{"Restore the fast path for sorted input", map[int]float64{8: 0.78}},
	{"Explain how to add a query", nil},
	{"Validate foreign keys while loading", nil},
	{"Limit the threads of small queries", nil},
}

// queryReleases are the versions of the commits that were released. They have a Git
// tag, and their runs have a run tag.
var queryReleases = map[int]string{2: "1.8", 9: "1.9", 16: "1.10", 25: "2.0"}

// queryUnmeasured is a commit without results, right before one that changes
// some queries, so either of the two can be the cause.
const queryUnmeasured = 8

// querySeconds is each query's time on the first commit and the first machine.
var querySeconds = []float64{4.2, 1.1, 2.6, 0.38, 3.3, 0.92, 5.7, 1.9}

// Provider stands in for GitHub where a demo server has no access to it.
type Provider struct{ commit.LocalProvider }

// Releases implements commit.ReleaseSource.
func (Provider) Releases(_ context.Context, repository string) ([]commit.Release, error) {
	if repository != queriesRepo {
		return nil, nil
	}
	releases := make([]commit.Release, 0, len(queryReleases))
	for _, i := range slices.Backward(slices.Sorted(maps.Keys(queryReleases))) {
		releases = append(releases, commit.Release{Version: "v" + queryReleases[i], Sha: querySha(i), CommittedAt: queryDay(i)})
	}
	return releases, nil
}

func querySha(i int) string { return fmt.Sprintf("query-%02d", i+1) }

func queryDay(i int) time.Time { return day(i - len(queryCommits) - 1) }

// Dashboard adds a query suite in a project of its own, and the dashboards that
// show it. Its results are older than those of Run, which stay the newest.
func Dashboard(ctx context.Context, store interface {
	storage.Store
	service.DashboardStore
},
) error {
	commits := map[string]commit.Info{}
	for i, c := range queryCommits {
		info := commit.Info{Message: c.message, Timestamp: new(queryDay(i))}
		if i > 0 {
			info.Parent = new(querySha(i - 1))
		}
		commits[querySha(i)] = info
	}
	ingester := service.NewIngester(store, commit.MapProvider{Commits: commits})
	noise := rand.New(rand.NewPCG(1, 2))
	submit := func(i int, machine demoMachine, name string, seconds float64) error {
		run := fmt.Sprintf("queries-%s-%s", querySha(i), machine.label)
		var tags map[string]any
		if version, released := queryReleases[i]; released {
			tags = map[string]any{"version": version}
		}
		_, err := ingester.Submit(ctx, service.SubmitRequest{
			Tags:        map[string]any{"name": name},
			Context:     map[string]any{"threads": 8},
			Info:        map[string]any{"scale": "small"},
			MachineInfo: machineInfo(machine),
			GitHub:      service.GitHubInfo{Commit: querySha(i), Repository: queriesRepo},
			RunID:       run, RunName: new("nightly"), RunTags: tags, BatchID: run, Timestamp: queryDay(i),
			Stats: &service.StatsInput{Data: []*float64{&seconds}, Unit: "s"},
		})
		if err != nil {
			return fmt.Errorf("seed %s at %s: %w", name, querySha(i), err)
		}
		return nil
	}
	unmeasured := commits[querySha(queryUnmeasured)]
	if _, err := store.GetOrCreateCommit(ctx, storage.InsertCommitParams{
		Sha: querySha(queryUnmeasured), Repository: queriesRepo, Parent: unmeasured.Parent, Message: unmeasured.Message,
		Timestamp: unmeasured.Timestamp, ForkPointSha: new(querySha(queryUnmeasured)),
	}); err != nil {
		return fmt.Errorf("seed a commit without results: %w", err)
	}
	for m, machine := range demoMachines {
		level := make([]float64, len(querySeconds))
		for q, seconds := range querySeconds {
			level[q] = seconds * (1 + 0.35*float64(m))
		}
		for i, c := range queryCommits {
			if i == queryUnmeasured {
				continue
			}
			total := 0.0
			for q := range level {
				if factor, ok := c.factors[q+1]; ok {
					level[q] *= factor
				}
				seconds := math.Round(level[q]*(1+0.012*noise.NormFloat64())*1e4) / 1e4
				total += seconds
				if err := submit(i, machine, fmt.Sprintf("queries-q%02d", q+1), seconds); err != nil {
					return err
				}
			}
			if err := submit(i, machine, "queries-total", total); err != nil {
				return err
			}
		}
	}
	machines := []string{demoMachines[0].name, demoMachines[1].name}
	for _, dashboard := range []service.Dashboard{
		{
			Name: "queries", Title: "Query suite", Repository: queriesRepo, Machines: machines,
			Description: "Each query of the demo suite, and the time that all of them take together.",
			Sections:    []service.DashboardSection{{Title: "Queries", Benchmarks: []string{"queries-q*"}, Total: "queries-total"}},
		},
		{
			Name: "releases", Title: "Releases", Repository: queriesRepo, Machines: machines,
			Description: "What each release of the demo project changed.",
			Sections: []service.DashboardSection{
				{
					Title: "All queries together", Benchmarks: []string{"queries-total"},
					Table: &service.DashboardTable{Rows: service.PropertyMachine, Columns: "run_tags.version"},
				},
				{
					Title: "Each query", Benchmarks: []string{"queries-q*"},
					Table: &service.DashboardTable{Rows: service.PropertyBenchmark, Columns: "run_tags.version"},
				},
			},
		},
	} {
		if _, err := service.NewDashboards(store).Put(ctx, dashboard); err != nil {
			return fmt.Errorf("seed dashboard %s: %w", dashboard.Name, err)
		}
	}
	return nil
}
