// Package api exposes the HTTP surface as thin huma handlers over the service
// layer. Handlers authenticate, decode, delegate to the service, and map service
// errors to status codes; all ingestion behavior lives in internal/service.
package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/service"
	"go.kenn.io/benchdb/internal/storage"
)

// Handler serves the result write endpoints. It holds the ingestion service, the
// reader (PUT responds with the updated result detail), and the authenticator; it
// owns no business logic of its own.
type Handler struct {
	ingester *service.Ingester
	reader   *service.Reader
	auth     *auth.Authenticator
}

// NewHandler builds a Handler over the ingestion service, the reader (PUT
// responds with the updated result detail), and the authenticator.
func NewHandler(ingester *service.Ingester, reader *service.Reader, authn *auth.Authenticator) *Handler {
	return &Handler{ingester: ingester, reader: reader, auth: authn}
}

// Register wires the handler's operations onto a huma API, so the same
// registration is used by the server and by humatest.
func (h *Handler) Register(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID:   "submit-result",
		Summary:       "Submit a benchmark result",
		Method:        http.MethodPost,
		Path:          "/api/results",
		DefaultStatus: http.StatusCreated,
	}, h.submit)

	huma.Register(api, huma.Operation{
		OperationID: "update-result",
		Summary:     "Update a benchmark result's change_annotations",
		Method:      http.MethodPut,
		Path:        "/api/benchmark-results/{id}",
	}, h.update)

	huma.Register(api, huma.Operation{
		OperationID: "set-result-baseline-override",
		Summary:     "Fix the series baseline from this result using the average of a selected range",
		Description: "Averages the single value summaries of the series' default-branch results committed from this " +
			"result through through_result_id, inclusive, and stores it on this result as the " +
			"change_annotations.baseline_override. History, comparisons and alert checks then score against " +
			"that fixed value from this result until the next distribution change or selected baseline. " +
			"Remove it by setting change_annotations.baseline_override to null.",
		Method: http.MethodPut,
		Path:   "/api/benchmark-results/{id}/baseline-override",
	}, h.setBaselineOverride)

	huma.Register(api, huma.Operation{
		OperationID:   "delete-result",
		Summary:       "Delete a benchmark result",
		Method:        http.MethodDelete,
		Path:          "/api/benchmark-results/{id}",
		DefaultStatus: http.StatusNoContent,
	}, h.delete)
}

// SubmitInput is the POST /api/results request: the bearer token header and the
// result body. Authorization is optional in the schema so a missing token is
// rejected by the authenticator (401) rather than by schema validation (422).
type SubmitInput struct {
	Authorization string `header:"Authorization" doc:"Bearer token, e.g. 'Bearer <token>'."`
	// Session cookie; an alternative to the bearer token for browser writes.
	Session string `cookie:"benchdb_session"`
	Body    service.SubmitRequest
}

// SubmitOutput is the 201 response carrying the created result's id and the
// fingerprint of the history series it joined.
type SubmitOutput struct {
	Body struct {
		ID                 string `json:"id"`
		RunID              string `json:"run_id"`
		HistoryFingerprint string `json:"history_fingerprint"`
	}
}

func (h *Handler) submit(ctx context.Context, in *SubmitInput) (*SubmitOutput, error) {
	if err := h.auth.Authenticate(ctx, in.Authorization, in.Session); err != nil {
		return nil, huma.Error401Unauthorized("authentication required")
	}

	res, err := h.ingester.Submit(ctx, in.Body)
	if err != nil {
		if errors.Is(err, storage.ErrRunFinalized) {
			return nil, huma.Error409Conflict("benchmark run is finalized")
		}
		if errors.Is(err, service.ErrSubmissionConflict) {
			return nil, huma.Error409Conflict("submission key already exists with different content")
		}
		if ve, ok := errors.AsType[*service.ValidationError](err); ok {
			return nil, huma.Error422UnprocessableEntity(ve.Message)
		}
		return nil, err // unexpected: huma maps to 500
	}

	out := &SubmitOutput{}
	out.Body.ID = res.ID
	out.Body.RunID = res.RunID
	out.Body.HistoryFingerprint = res.HistoryFingerprint
	return out, nil
}

// UpdateResultInput is the PUT /api/benchmark-results/{id} request. Only
// change_annotations is updatable: new keys merge over stored ones and a null
// value deletes the key (legacy parity). An explicit null for the whole field
// is a no-op merge, so the schema advertises it as nullable.
type UpdateResultInput struct {
	Authorization string `header:"Authorization" doc:"Bearer token, e.g. 'Bearer <token>'."`
	// Session cookie; an alternative to the bearer token for browser writes.
	Session string `cookie:"benchdb_session"`
	ID      string `path:"id"`
	Body    struct {
		ChangeAnnotations map[string]any `json:"change_annotations,omitempty" nullable:"true"`
	}
}

// UpdateResultOutput is the 200 response: the updated result detail.
type UpdateResultOutput struct {
	Body service.ResultDetail
}

func (h *Handler) update(ctx context.Context, in *UpdateResultInput) (*UpdateResultOutput, error) {
	if err := h.auth.Authenticate(ctx, in.Authorization, in.Session); err != nil {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if err := h.ingester.UpdateChangeAnnotations(ctx, in.ID, in.Body.ChangeAnnotations); err != nil {
		if errors.Is(err, service.ErrNotFound) {
			return nil, huma.Error404NotFound("benchmark result not found")
		}
		if ve, ok := errors.AsType[*service.ValidationError](err); ok {
			return nil, huma.Error422UnprocessableEntity(ve.Message)
		}
		return nil, err
	}
	// Update-then-read is not transactional: the echoed detail reflects the row
	// as of this read, not a snapshot of this PUT (same shape as legacy). A row
	// deleted in that window is still a 404, not a 500.
	detail, err := h.reader.ResultDetail(ctx, in.ID)
	if err != nil {
		if errors.Is(err, service.ErrNotFound) {
			return nil, huma.Error404NotFound("benchmark result not found")
		}
		return nil, err
	}
	return &UpdateResultOutput{Body: *detail}, nil
}

// SetBaselineOverrideInput is the PUT /api/benchmark-results/{id}/baseline-override
// request. The path result is the first selected result.
type SetBaselineOverrideInput struct {
	Authorization string `header:"Authorization" doc:"Bearer token, e.g. 'Bearer <token>'."`
	// Session cookie; an alternative to the bearer token for browser writes.
	Session string `cookie:"benchdb_session"`
	ID      string `path:"id"`
	Body    struct {
		ThroughResultID string `json:"through_result_id" minLength:"1" doc:"The last selected result in the same series."`
	}
}

func (h *Handler) setBaselineOverride(ctx context.Context, in *SetBaselineOverrideInput) (*UpdateResultOutput, error) {
	if err := h.auth.Authenticate(ctx, in.Authorization, in.Session); err != nil {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if err := h.ingester.SetBaselineOverride(ctx, in.ID, in.Body.ThroughResultID); err != nil {
		if errors.Is(err, service.ErrNotFound) {
			return nil, huma.Error404NotFound("benchmark result not found")
		}
		if ve, ok := errors.AsType[*service.ValidationError](err); ok {
			return nil, huma.Error422UnprocessableEntity(ve.Message)
		}
		if tooLarge := tooLargeError(err); tooLarge != nil {
			return nil, tooLarge
		}
		return nil, err
	}
	// The change is saved. Do not fail the response because the history used up
	// the request's read budget.
	detail, err := h.reader.ResultDetail(storage.WithReadBudget(ctx, storage.MaxReadBytes), in.ID)
	if err != nil {
		if errors.Is(err, service.ErrNotFound) {
			return nil, huma.Error404NotFound("benchmark result not found")
		}
		return nil, err
	}
	return &UpdateResultOutput{Body: *detail}, nil
}

// DeleteResultInput is the DELETE /api/benchmark-results/{id} request.
type DeleteResultInput struct {
	Authorization string `header:"Authorization" doc:"Bearer token, e.g. 'Bearer <token>'."`
	// Session cookie; an alternative to the bearer token for browser writes.
	Session string `cookie:"benchdb_session"`
	ID      string `path:"id"`
}

func (h *Handler) delete(ctx context.Context, in *DeleteResultInput) (*struct{}, error) {
	if err := h.auth.Authenticate(ctx, in.Authorization, in.Session); err != nil {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if err := h.ingester.DeleteResult(ctx, in.ID); err != nil {
		if errors.Is(err, service.ErrNotFound) {
			return nil, huma.Error404NotFound("benchmark result not found")
		}
		return nil, err
	}
	return nil, nil
}
