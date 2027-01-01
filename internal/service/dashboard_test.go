package service

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validDashboard() Dashboard {
	return Dashboard{
		Name: "db", Repository: "https://github.com/org/repo/",
		Sections: []DashboardSection{{Title: " Queries ", Benchmarks: []string{"db-q*"}, Total: "db-total"}},
	}
}

func TestDashboardNormalizeFillsInDefaults(t *testing.T) {
	t.Parallel()
	d := validDashboard()
	require.NoError(t, d.Normalize())
	assert.Equal(t, "db", d.Title)
	assert.Equal(t, "https://github.com/org/repo", d.Repository, "the form that results use")
	assert.Equal(t, "Queries", d.Sections[0].Title)
}

func TestDashboardNormalizeTakesALabelForSomeMachines(t *testing.T) {
	t.Parallel()
	d := validDashboard()
	d.Machines, d.MachineLabels = []string{"m1", "m2"}, map[string]string{"m1": " Laptop "}
	require.NoError(t, d.Normalize())
	assert.Equal(t, map[string]string{"m1": "Laptop"}, d.MachineLabels)
}

func TestDashboardNormalizeNamesTheField(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		change func(*Dashboard)
		want   string
	}{
		"name with a space":       {func(d *Dashboard) { d.Name = "my db" }, `name must have 1 to 64 lowercase letters`},
		"name with a slash":       {func(d *Dashboard) { d.Name = "a/b" }, `got "a/b"`},
		"no repository":           {func(d *Dashboard) { d.Repository = "" }, "repository must be a URL"},
		"repository without host": {func(d *Dashboard) { d.Repository = "org/repo" }, `got "org/repo"`},
		"machine twice":           {func(d *Dashboard) { d.Machines = []string{"m1", "m1"} }, "machines[1]"},
		"label of a machine that is not listed": {func(d *Dashboard) {
			d.Machines, d.MachineLabels = []string{"m1"}, map[string]string{"m2": "Laptop"}
		}, `machines has to list "m2"`},
		"empty label": {func(d *Dashboard) { d.Machines, d.MachineLabels = []string{"m1"}, map[string]string{"m1": " "} }, `the label of "m1"`},
		"same label twice": {func(d *Dashboard) {
			d.Machines, d.MachineLabels = []string{"m1", "m2"}, map[string]string{"m1": "Laptop", "m2": "Laptop "}
		}, `both "m1" and "m2" as "Laptop"`},
		"label without a list of machines": {func(d *Dashboard) { d.MachineLabels = map[string]string{"m1": "Laptop"} }, `machines has to list "m1"`},
		"label that is another machine's name": {func(d *Dashboard) {
			d.Machines, d.MachineLabels = []string{"m1", "m2"}, map[string]string{"m1": "m2"}
		}, `both "m2" and "m1" as "m2"`},
		"too many commits":      {func(d *Dashboard) { d.Commits = 1001 }, "commits must be between 1 and 1000"},
		"no sections":           {func(d *Dashboard) { d.Sections = nil }, "sections must have 1"},
		"section without title": {func(d *Dashboard) { d.Sections[0].Title = "" }, "sections[0] needs a title"},
		"section title twice":   {func(d *Dashboard) { d.Sections = append(d.Sections, d.Sections[0]) }, `the title "Queries"`},
		"section without names": {func(d *Dashboard) { d.Sections[0].Benchmarks = nil }, `section "Queries": benchmarks`},
		"empty benchmark name":  {func(d *Dashboard) { d.Sections[0].Benchmarks = []string{""} }, "a benchmark name is empty"},
		"total beside a table": {func(d *Dashboard) {
			d.Sections[0].Total, d.Sections[0].Table = "db-total", &DashboardTable{Rows: "machine", Columns: "commit"}
		}, "a table shows no total"},
		"table without columns": {func(d *Dashboard) { d.Sections[0].Total, d.Sections[0].Table = "", &DashboardTable{Rows: "machine"} }, "table: columns must be benchmark, machine"},
		"table over time twice": {func(d *Dashboard) {
			d.Sections[0].Total, d.Sections[0].Table = "", &DashboardTable{Rows: "commit", Columns: "run_tags.version"}
		}, "cannot both be commits"},
		"table of many commits": {func(d *Dashboard) {
			d.Sections[0].Total, d.Sections[0].Table = "", &DashboardTable{Rows: "machine", Columns: "commit", Commits: 1001}
		}, "table: commits must be between 1 and 1000"},
		"total with a star": {func(d *Dashboard) { d.Sections[0].Total = "db-*" }, "total names one benchmark"},
	} {
		d := validDashboard()
		tt.change(&d)
		assert.ErrorContains(t, d.Normalize(), tt.want, name)
	}
}
