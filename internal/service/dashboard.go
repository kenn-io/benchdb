package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/storage"
)

const (
	maxDashboardMachines = 20
	maxDashboardSections = 50
	maxSectionBenchmarks = 50
	maxDashboardText     = 2000
	maxMachineLabel      = 100
)

var dashboardNamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)

// Dashboard defines a page of related benchmarks. The YAML file that people
// write and the JSON that the API takes have the same fields.
type Dashboard struct {
	Name        string   `json:"name" yaml:"name" doc:"Names the dashboard in its address: lowercase letters, digits, and hyphens."`
	Title       string   `json:"title,omitempty" yaml:"title,omitempty" doc:"Heading of the page. Defaults to the name."`
	Description string   `json:"description,omitempty" yaml:"description,omitempty" doc:"One or two sentences below the heading."`
	Repository  string   `json:"repository" yaml:"repository" doc:"URL of the repository whose results it shows."`
	Machines    []string `json:"machines,omitempty" yaml:"machines,omitempty" doc:"Hardware names, in the order in which the page offers them. It opens with the first one. Without any, the page offers every machine with results."`
	// MachineLabels is about what readers see. Queries and addresses use the hardware names.
	MachineLabels map[string]string  `json:"machine_labels,omitempty" yaml:"machine_labels,omitempty" doc:"What the page calls a machine, by hardware name. Each of them has to be in machines. A machine without a label keeps its name."`
	Commits       int                `json:"commits,omitzero" yaml:"commits,omitempty" doc:"How many of the newest commits the page shows at first. Defaults to 500."`
	Sections      []DashboardSection `json:"sections" yaml:"sections" nullable:"false" doc:"Groups of benchmarks, from top to bottom."`
}

// DashboardSection is one group of benchmarks, such as the queries of a suite.
type DashboardSection struct {
	Title      string   `json:"title" yaml:"title" doc:"Heading of the group."`
	Benchmarks []string `json:"benchmarks" yaml:"benchmarks" nullable:"false" doc:"Benchmark names. * stands for any text, as in suite-q*. Each benchmark gets a chart."`
	Total      string   `json:"total,omitempty" yaml:"total,omitempty" doc:"The benchmark that sums up the group. It gets a large chart above the others."`
	// Table replaces the charts.
	Table *DashboardTable `json:"table,omitempty" yaml:"table,omitempty" doc:"Shows the newest results in a table instead of charts."`
}

// DashboardTable names the two properties that lay out a section's results.
type DashboardTable struct {
	Rows    string `json:"rows" yaml:"rows" doc:"The property that the rows have: benchmark, machine, commit, tags.NAME, or run_tags.NAME."`
	Columns string `json:"columns" yaml:"columns" doc:"The property that the columns have. Commits and run tags go from old to new, and each cell shows its change from the column before."`
	Commits int    `json:"commits,omitzero" yaml:"commits,omitempty" doc:"How many of the newest commits count. Defaults to 10 if rows or columns are commits, to 500 with a run tag, and else to 100."`
}

// SavedDashboard is a dashboard with the time of its last change.
type SavedDashboard struct {
	Dashboard
	UpdatedAt time.Time `json:"updated_at"`
}

// Normalize fills in defaults and checks the definition. An error names the
// field as the file spells it.
func (d *Dashboard) Normalize() error {
	invalid := func(format string, args ...any) error {
		return &ValidationError{Message: fmt.Sprintf(format, args...)}
	}
	if !dashboardNamePattern.MatchString(d.Name) {
		return invalid("name must have 1 to 64 lowercase letters, digits, or hyphens, and start and end with a letter or digit; got %q", d.Name)
	}
	d.Title = strings.TrimSpace(d.Title)
	if d.Title == "" {
		d.Title = d.Name
	}
	d.Description = strings.TrimSpace(d.Description)
	if len(d.Title) > maxDashboardText || len(d.Description) > maxDashboardText {
		return invalid("title and description can have at most %d characters", maxDashboardText)
	}
	d.Repository = commit.NormalizeRepoURL(strings.TrimSpace(d.Repository))
	if parsed, err := url.Parse(d.Repository); err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return invalid("repository must be a URL such as https://github.com/org/repo; got %q", d.Repository)
	}
	if len(d.Machines) > maxDashboardMachines {
		return invalid("machines can have at most %d entries", maxDashboardMachines)
	}
	for i, machine := range d.Machines {
		if strings.TrimSpace(machine) == "" || slices.Contains(d.Machines[:i], machine) {
			return invalid("machines[%d] is empty or listed twice: %q", i, machine)
		}
	}
	// A machine without a label shows its name, which no other machine's label may repeat.
	shown := make(map[string]string, len(d.Machines))
	for _, machine := range d.Machines {
		if _, ok := d.MachineLabels[machine]; !ok {
			shown[machine] = machine
		}
	}
	for _, machine := range slices.Sorted(maps.Keys(d.MachineLabels)) {
		label := strings.TrimSpace(d.MachineLabels[machine])
		if label == "" || len(label) > maxMachineLabel {
			return invalid("machine_labels: the label of %q must have 1 to %d characters", machine, maxMachineLabel)
		}
		if !slices.Contains(d.Machines, machine) {
			return invalid("machine_labels: machines has to list %q", machine)
		}
		if other, ok := shown[label]; ok {
			return invalid("machine_labels: the page would show both %q and %q as %q", other, machine, label)
		}
		shown[label] = machine
		d.MachineLabels[machine] = label
	}
	if d.Commits < 0 || d.Commits > trendCommitsMax {
		return invalid("commits must be between 1 and %d", trendCommitsMax)
	}
	if len(d.Sections) == 0 || len(d.Sections) > maxDashboardSections {
		return invalid("sections must have 1 to %d entries", maxDashboardSections)
	}
	for i := range d.Sections {
		section := &d.Sections[i]
		section.Title = strings.TrimSpace(section.Title)
		if section.Title == "" || len(section.Title) > maxDashboardText {
			return invalid("sections[%d] needs a title", i)
		}
		if slices.ContainsFunc(d.Sections[:i], func(other DashboardSection) bool { return other.Title == section.Title }) {
			return invalid("two sections have the title %q", section.Title)
		}
		if len(section.Benchmarks) == 0 || len(section.Benchmarks) > maxSectionBenchmarks {
			return invalid("section %q: benchmarks must have 1 to %d names", section.Title, maxSectionBenchmarks)
		}
		if slices.ContainsFunc(section.Benchmarks, func(name string) bool { return strings.TrimSpace(name) == "" }) {
			return invalid("section %q: a benchmark name is empty", section.Title)
		}
		if strings.Contains(section.Total, "*") {
			return invalid("section %q: total names one benchmark, so it cannot contain *", section.Title)
		}
		if table := section.Table; table != nil {
			if section.Total != "" {
				return invalid("section %q: a table shows no total; list that benchmark with the others", section.Title)
			}
			if err := checkTableProperties(table.Rows, table.Columns); err != nil {
				return invalid("section %q: table: %v", section.Title, err)
			}
			if table.Commits < 0 || table.Commits > trendCommitsMax {
				return invalid("section %q: table: commits must be between 1 and %d", section.Title, trendCommitsMax)
			}
		}
	}
	return nil
}

// DashboardStore keeps dashboard definitions.
type DashboardStore interface {
	ListDashboards(ctx context.Context) ([]storage.Dashboard, error)
	GetDashboard(ctx context.Context, name string) (storage.Dashboard, error)
	PutDashboard(ctx context.Context, name string, definition []byte, now time.Time) (storage.Dashboard, error)
	DeleteDashboard(ctx context.Context, name string) error
}

// Dashboards reads and writes dashboards.
type Dashboards struct{ store DashboardStore }

// NewDashboards returns the service over store.
func NewDashboards(store DashboardStore) *Dashboards { return &Dashboards{store: store} }

// List returns every dashboard by name.
func (s *Dashboards) List(ctx context.Context) ([]SavedDashboard, error) {
	rows, err := s.store.ListDashboards(ctx)
	if err != nil {
		return nil, fmt.Errorf("list dashboards: %w", err)
	}
	out := make([]SavedDashboard, len(rows))
	for i, row := range rows {
		if out[i], err = savedDashboard(row); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Get returns one dashboard, or ErrNotFound.
func (s *Dashboards) Get(ctx context.Context, name string) (SavedDashboard, error) {
	row, err := s.store.GetDashboard(ctx, name)
	if errors.Is(err, storage.ErrNotFound) {
		return SavedDashboard{}, ErrNotFound
	}
	if err != nil {
		return SavedDashboard{}, fmt.Errorf("get dashboard: %w", err)
	}
	return savedDashboard(row)
}

// Put creates the dashboard, or replaces the one with the same name.
func (s *Dashboards) Put(ctx context.Context, d Dashboard) (SavedDashboard, error) {
	if err := d.Normalize(); err != nil {
		return SavedDashboard{}, err
	}
	definition, err := json.Marshal(d)
	if err != nil {
		return SavedDashboard{}, fmt.Errorf("encode dashboard: %w", err)
	}
	row, err := s.store.PutDashboard(ctx, d.Name, definition, time.Now().UTC())
	if err != nil {
		return SavedDashboard{}, fmt.Errorf("save dashboard: %w", err)
	}
	return savedDashboard(row)
}

// Delete removes one dashboard, or returns ErrNotFound.
func (s *Dashboards) Delete(ctx context.Context, name string) error {
	err := s.store.DeleteDashboard(ctx, name)
	if errors.Is(err, storage.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete dashboard: %w", err)
	}
	return nil
}

func savedDashboard(row storage.Dashboard) (SavedDashboard, error) {
	out := SavedDashboard{UpdatedAt: row.UpdatedAt}
	if err := json.Unmarshal(row.Definition, &out.Dashboard); err != nil {
		return SavedDashboard{}, fmt.Errorf("decode dashboard %q: %w", row.Name, err)
	}
	return out, nil
}
