package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/benchdb/internal/auth"
	"go.kenn.io/benchdb/internal/service"
)

// DashboardHandler serves dashboard definitions. Reading needs no credential,
// like every other page; writing takes any credential that can submit results.
type DashboardHandler struct {
	dashboards *service.Dashboards
	auth       *auth.Authenticator
}

func NewDashboardHandler(dashboards *service.Dashboards, authn *auth.Authenticator) *DashboardHandler {
	return &DashboardHandler{dashboards: dashboards, auth: authn}
}

func (h *DashboardHandler) Register(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "list-dashboards", Summary: "List dashboards",
		Method: http.MethodGet, Path: "/api/dashboards",
	}, h.list)
	huma.Register(api, huma.Operation{
		OperationID: "get-dashboard", Summary: "Get one dashboard",
		Method: http.MethodGet, Path: "/api/dashboards/{name}",
	}, h.get)
	huma.Register(api, huma.Operation{
		OperationID: "put-dashboard", Summary: "Create or replace a dashboard",
		Method: http.MethodPut, Path: "/api/dashboards/{name}",
	}, h.put)
	huma.Register(api, huma.Operation{
		OperationID: "delete-dashboard", Summary: "Delete a dashboard. The benchmark results stay.",
		Method: http.MethodDelete, Path: "/api/dashboards/{name}", DefaultStatus: http.StatusNoContent,
	}, h.delete)
}

type dashboardListBody struct {
	Dashboards []service.SavedDashboard `json:"dashboards" nullable:"false" doc:"Ordered by name."`
}

type dashboardListOutput struct{ Body dashboardListBody }

type dashboardOutput struct{ Body service.SavedDashboard }

type dashboardInput struct {
	Name string `path:"name"`
}

type putDashboardInput struct {
	Authorization string `header:"Authorization" doc:"Bearer token."`
	Session       string `cookie:"benchdb_session"`
	Name          string `path:"name"`
	Body          service.Dashboard
}

type deleteDashboardInput struct {
	Authorization string `header:"Authorization" doc:"Bearer token."`
	Session       string `cookie:"benchdb_session"`
	Name          string `path:"name"`
}

func (h *DashboardHandler) list(ctx context.Context, _ *struct{}) (*dashboardListOutput, error) {
	dashboards, err := h.dashboards.List(ctx)
	if err != nil {
		return nil, err
	}
	return &dashboardListOutput{Body: dashboardListBody{Dashboards: dashboards}}, nil
}

func (h *DashboardHandler) get(ctx context.Context, in *dashboardInput) (*dashboardOutput, error) {
	dashboard, err := h.dashboards.Get(ctx, in.Name)
	if err != nil {
		return nil, mapReadError(err)
	}
	return &dashboardOutput{Body: dashboard}, nil
}

func (h *DashboardHandler) put(ctx context.Context, in *putDashboardInput) (*dashboardOutput, error) {
	if err := h.auth.Authenticate(ctx, in.Authorization, in.Session); err != nil {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if in.Body.Name != in.Name {
		return nil, huma.Error422UnprocessableEntity("the name in the body must match the name in the path")
	}
	dashboard, err := h.dashboards.Put(ctx, in.Body)
	if invalid, ok := errors.AsType[*service.ValidationError](err); ok {
		return nil, huma.Error422UnprocessableEntity(invalid.Message)
	}
	if err != nil {
		return nil, err
	}
	return &dashboardOutput{Body: dashboard}, nil
}

func (h *DashboardHandler) delete(ctx context.Context, in *deleteDashboardInput) (*struct{}, error) {
	if err := h.auth.Authenticate(ctx, in.Authorization, in.Session); err != nil {
		return nil, huma.Error401Unauthorized("authentication required")
	}
	if err := h.dashboards.Delete(ctx, in.Name); err != nil {
		return nil, mapReadError(err)
	}
	return nil, nil
}
