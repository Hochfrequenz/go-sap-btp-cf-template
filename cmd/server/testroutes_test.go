package main

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gin-gonic/gin"

	"github.com/hochfrequenz/btpingo"
	"github.com/hochfrequenz/btpingo/humapingo"
)

// testRoutes are test-local routes that buildRouter mounts through its
// routeRegistrar seam, so the tests of the middleware and defaults it
// installs do not depend on the demo routes (apply-config deletes those in
// a fork). They call no SAP.
//
//	GET  /api/test-get   huma; ?fail=1 answers a 502 through humapingo.Error
//	POST /api/test-post  huma, JSON body {"name": "..."}
func testRoutes(hapi huma.API, _ *gin.RouterGroup) {
	type getIn struct {
		Fail string `query:"fail"`
	}
	type getOut struct {
		Body struct {
			OK bool `json:"ok"`
		}
	}
	huma.Register(hapi, huma.Operation{
		OperationID: "test-get", Method: http.MethodGet, Path: "/test-get",
	}, func(ctx context.Context, in *getIn) (*getOut, error) {
		if in.Fail != "" {
			return nil, humapingo.Error(ctx, http.StatusBadGateway, btpingo.CodeUpstreamUnreachable, "test failure")
		}
		out := &getOut{}
		out.Body.OK = true
		return out, nil
	})

	type postIn struct {
		Body struct {
			Name string `json:"name" required:"true"`
		}
	}
	huma.Register(hapi, huma.Operation{
		OperationID: "test-post", Method: http.MethodPost, Path: "/test-post",
	}, func(_ context.Context, _ *postIn) (*getOut, error) {
		out := &getOut{}
		out.Body.OK = true
		return out, nil
	})
}
