package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gin-gonic/gin"
)

// ginOnlyAPIRoutes are the /api routes that are deliberately NOT huma
// operations, with the reason for each ("METHOD /api/path" -> reason).
// Every /api route is a huma route by default, because a route registered
// directly on the gin group is invisible to /api/openapi.json and to every
// client generated from it. The justified exception is a response huma
// cannot model, such as a stream: register it on gin, describe it by hand
// in the document if it needs describing, and add it here with the reason.
// An entry with an empty reason fails the test, and so does an entry that
// matches no route.
var ginOnlyAPIRoutes = map[string]string{}

// huma serves these itself under the /api group; they are the document, not
// operations in it.
var humaServedRoutes = map[string]bool{
	"GET /api/openapi.json":     true,
	"GET /api/openapi-3.0.json": true,
	"GET /api/openapi.yaml":     true,
	"GET /api/openapi-3.0.yaml": true,
	"GET /api/docs":             true,
	"GET /api/schemas/:schema":  true,
}

// undocumentedAPIRoutes returns every "METHOD /api/path" in the gin route
// table that is neither in the OpenAPI document nor a justified exception.
func undocumentedAPIRoutes(t *testing.T, r *gin.Engine) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/openapi.json: got %d", rec.Code)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}

	var missing []string
	for _, ri := range r.Routes() {
		key := ri.Method + " " + ri.Path
		if !strings.HasPrefix(ri.Path, "/api/") || humaServedRoutes[key] {
			continue
		}
		if _, ok := ginOnlyAPIRoutes[key]; ok {
			continue
		}
		// gin ":id" is OpenAPI "{id}"; the document's paths are relative to
		// the "/api" server URL.
		path := strings.TrimPrefix(ri.Path, "/api")
		parts := strings.Split(path, "/")
		for i, p := range parts {
			if strings.HasPrefix(p, ":") {
				parts[i] = "{" + p[1:] + "}"
			}
		}
		if _, ok := spec.Paths[strings.Join(parts, "/")][strings.ToLower(ri.Method)]; !ok {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	return missing
}

// Test_EveryAPIRouteIsInTheOpenAPIDocument fails when a route lands on the
// /api group without being a huma operation (or a justified, listed gin
// exception), so the published document cannot silently stop describing
// the API.
func Test_EveryAPIRouteIsInTheOpenAPIDocument(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(func(c *gin.Context) { c.Next() }, "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger, testRoutes)

	if missing := undocumentedAPIRoutes(t, r); len(missing) > 0 {
		t.Errorf("routes on /api that are not in the OpenAPI document and not in ginOnlyAPIRoutes:\n  %s\n"+
			"register them with huma.Register, or, for a response huma cannot model such as a stream, add the "+
			"route with its reason to ginOnlyAPIRoutes", strings.Join(missing, "\n  "))
	}

	// The exceptions list must not rot.
	have := map[string]bool{}
	for _, ri := range r.Routes() {
		have[ri.Method+" "+ri.Path] = true
	}
	for key, reason := range ginOnlyAPIRoutes {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("ginOnlyAPIRoutes[%q] has no reason", key)
		}
		if !have[key] {
			t.Errorf("ginOnlyAPIRoutes[%q] matches no route", key)
		}
	}
}

// The test above must be able to fail: a gin-only route is reported, a
// huma route is not.
func Test_UndocumentedAPIRoutes_SeesAGinOnlyRoute(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	gone := func(_ huma.API, api *gin.RouterGroup) {
		api.POST("/stream", func(c *gin.Context) { c.Status(http.StatusOK) })
	}
	r := buildRouter(func(c *gin.Context) { c.Next() }, "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger, testRoutes, gone)

	missing := undocumentedAPIRoutes(t, r)
	if len(missing) != 1 || missing[0] != "POST /api/stream" {
		t.Errorf("want exactly [POST /api/stream], got %v", missing)
	}
}
