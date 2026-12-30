package api

import (
	"context"
	"net/http"
	"os"

	"github.com/danielgtaylor/huma/v2"

	"go.kenn.io/benchdb/internal/buildinfo"
)

// HealthOutput is the /api/ping response.
type HealthOutput struct {
	Body struct {
		Status   string `json:"status"`
		OK       bool   `json:"ok" doc:"Always true when the server answers."`
		Service  string `json:"service" doc:"Always benchdb, so that a client can tell what answers on a port."`
		PID      int    `json:"pid" doc:"Process ID of the server on its own host."`
		Version  string `json:"version" doc:"Release the server was built from, or dev."`
		Revision string `json:"revision" doc:"Git commit the server was built from; empty when the build did not record one."`
	}
}

// RegisterHealth wires an unauthenticated liveness endpoint used by `make dev`
// and container health checks. It does not touch the database.
func RegisterHealth(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "ping",
		Summary:     "Liveness check",
		Method:      http.MethodGet,
		Path:        "/api/ping",
	}, func(_ context.Context, _ *struct{}) (*HealthOutput, error) {
		out := &HealthOutput{}
		out.Body.Status = "ok"
		out.Body.OK = true
		out.Body.Service = buildinfo.Service
		out.Body.PID = os.Getpid()
		out.Body.Version = buildinfo.Version()
		out.Body.Revision = buildinfo.Revision()
		return out, nil
	})
}
