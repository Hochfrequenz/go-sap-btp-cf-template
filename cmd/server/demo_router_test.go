package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"

	"github.com/gin-gonic/gin"
)

// Test_ServedOpenAPISpec_PublishesEnvelopeErrors pins that the served
// document publishes the btpingo envelope (application/json) as the error
// schema of an operation, not huma's application/problem+json. It cannot
// catch a wrong ORDER of Install and Register on its own: Install runs
// once per process, and an earlier test's buildRouter has already run it.
// Test_HumapingoInstall_PrecedesRegistration checks the order. It needs a
// registered operation, so it lives with the demo routes.
func Test_ServedOpenAPISpec_PublishesEnvelopeErrors(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(func(c *gin.Context) { c.Next() }, fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/openapi.json: got %d", rec.Code)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]json.RawMessage `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	def, ok := spec.Paths["/adt-discovery"]["get"].Responses["default"]
	if !ok {
		t.Fatalf("no default (error) response published for GET /adt-discovery")
	}
	if _, ok := def.Content["application/json"]; !ok {
		t.Errorf("default response content types: got %v, want application/json (the btpingo envelope)", keys(def.Content))
	}
	if _, ok := def.Content["application/problem+json"]; ok {
		t.Errorf("default response still published as application/problem+json: humapingo.Install ran too late")
	}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
