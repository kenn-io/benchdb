package api

import (
	"context"
	"errors"
	"log/slog"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/benchdb/internal/commit"
	"go.kenn.io/benchdb/internal/service"
)

// ListReleasesInput names the repository.
type ListReleasesInput struct {
	Repository string `query:"repository" required:"true" minLength:"1" doc:"Repository URL."`
}

// ListReleasesOutput carries the releases.
type ListReleasesOutput struct {
	Body service.ReleaseList
}

func (h *ReadHandler) getReleases(ctx context.Context, in *ListReleasesInput) (*ListReleasesOutput, error) {
	list, err := h.reader.ListReleases(ctx, in.Repository)
	if errors.Is(err, service.ErrReleasesUnavailable) {
		// The cause can name what the server's credentials may not read.
		slog.WarnContext(ctx, "list releases", "repository", commit.NormalizeRepoURL(in.Repository), "error", err)
		return nil, huma.Error502BadGateway(service.ErrReleasesUnavailable.Error() + "; try again in a minute")
	}
	if err != nil {
		return nil, mapReadError(err)
	}
	return &ListReleasesOutput{Body: *list}, nil
}
