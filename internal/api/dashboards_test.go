package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/dbtest"
	"go.kenn.io/benchdb/internal/service"
)

func TestDashboardsAreAppliedReadAndDeleted(t *testing.T) {
	pool, _ := dbtest.NewPool(t)
	store := db.NewStore(pool)
	_, tapi := humatest.New(t)
	api.NewDashboardHandler(service.NewDashboards(store), auth.New(testToken, false, store, nil)).Register(tapi)
	const token = "Authorization: Bearer " + testToken
	put := func(name string, definition service.Dashboard, headers ...any) (saved service.SavedDashboard, status int) {
		resp := tapi.Put("/api/dashboards/"+name, append(headers, definition)...)
		if resp.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &saved))
		}
		return saved, resp.Code
	}
	list := func() (names []string) {
		var body struct{ Dashboards []service.SavedDashboard }
		resp := tapi.Get("/api/dashboards")
		require.Equal(t, http.StatusOK, resp.Code)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
		for _, one := range body.Dashboards {
			names = append(names, one.Name)
		}
		return names
	}
	definition := service.Dashboard{
		Name: "db", Title: "Database", Repository: "https://github.com/org/repo", Machines: []string{"m2", "m1"},
		Sections: []service.DashboardSection{{Title: "Queries", Benchmarks: []string{"db-q*"}, Total: "db-total"}},
	}

	_, status := put("db", definition)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Empty(t, list())

	created, status := put("db", definition, token)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, definition, created.Dashboard)
	unchanged, _ := put("db", definition, token)
	assert.Equal(t, created, unchanged, "applying the same file again changes nothing")
	definition.Title = "Database on main"
	changed, _ := put("db", definition, token)
	assert.Equal(t, definition, changed.Dashboard)
	assert.True(t, changed.UpdatedAt.After(created.UpdatedAt))

	_, status = put("other", definition, token)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "the path and the definition must agree")
	invalid := definition
	invalid.Name, invalid.Repository = "invalid", "org/repo"
	resp := tapi.Put("/api/dashboards/invalid", token, invalid)
	assert.Equal(t, http.StatusUnprocessableEntity, resp.Code)
	assert.Contains(t, resp.Body.String(), "repository must be a URL")

	var read service.SavedDashboard
	resp = tapi.Get("/api/dashboards/db")
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &read))
	assert.Equal(t, changed, read)
	assert.Equal(t, []string{"db"}, list())

	assert.Equal(t, http.StatusUnauthorized, tapi.Delete("/api/dashboards/db").Code)
	assert.Equal(t, http.StatusNoContent, tapi.Delete("/api/dashboards/db", token).Code)
	assert.Equal(t, http.StatusNotFound, tapi.Delete("/api/dashboards/db", token).Code)
	assert.Equal(t, http.StatusNotFound, tapi.Get("/api/dashboards/db").Code)
}
