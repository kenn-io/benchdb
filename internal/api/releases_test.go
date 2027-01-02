package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"testing"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/benchdb/internal/api"
	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/db"
	"go.kenn.io/benchdb/internal/service"
)

type releaseSource func(repository string) ([]commit.Release, error)

func (s releaseSource) Releases(_ context.Context, repository string) ([]commit.Release, error) {
	return s(repository)
}

func TestListReleases(t *testing.T) {
	tapi, pool, _ := seedAPI(t)
	seedResult(t, tapi, seedOpts{sha: "c1", ts: day(1), data: []float64{1}})
	var asked []string
	var failure error
	source := releaseSource(func(repository string) ([]commit.Release, error) {
		asked = append(asked, repository)
		return []commit.Release{{Version: "v1.0.0", Sha: "c1", CommittedAt: day(1)}}, failure
	})
	list := func(source commit.ReleaseSource, repository string) (int, service.ReleaseList, string) {
		_, releases := humatest.New(t)
		api.NewReadHandler(service.NewReader(db.NewStore(pool)).WithReleases(source)).Register(releases)
		resp := releases.Get("/api/releases?repository=" + url.QueryEscape(repository))
		var body service.ReleaseList
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &body))
		return resp.Code, body, resp.Body.String()
	}

	code, body, _ := list(source, defaultRepo+"/")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, service.ReleaseList{
		Repository: defaultRepo, Releases: []service.Release{{Version: "v1.0.0", CommitSHA: "c1", CommittedAt: day(1)}},
	}, body)

	code, _, raw := list(source, "https://github.com/org/unknown")
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, raw, `"releases":[]`)
	assert.Equal(t, []string{defaultRepo}, asked, "the source is only asked about repositories with results")

	code, _, raw = list(nil, defaultRepo)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, raw, `"releases":[]`)

	failure = errors.New("token abc may not read this")
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	code, _, raw = list(source, "https://user:secret@github.com/org/repo")
	assert.Equal(t, http.StatusBadGateway, code)
	assert.NotContains(t, raw, "abc")
	assert.Contains(t, logged.String(), defaultRepo)
	assert.NotContains(t, logged.String(), "secret")
}
