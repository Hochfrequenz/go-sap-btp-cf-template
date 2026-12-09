package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// fakeRouteCaller is a one-method fake satisfying btpingo.OnPremCaller, in the
// shape of examples/adtdiscovery/handler_test.go's fakeCaller. The
// route-table test never invokes it; buildRouter just needs a value.
type fakeRouteCaller struct{}

func (fakeRouteCaller) CallOnPremise(_ context.Context, _, _, _ string,
	_ http.Header, _ io.Reader) (*http.Response, error) {
	return nil, nil
}

// fakeRouteMutator is a one-method fake satisfying btpingo.OnPremMutator, in the
// shape of examples/adtcheckrun/handler_test.go's fakeMutator. Unused at
// call time; buildRouter just needs a value.
type fakeRouteMutator struct{}

func (fakeRouteMutator) CallOnPremiseMutating(_ context.Context, _, _, _ string,
	_ http.Header, _ io.Reader) (*http.Response, error) {
	return nil, nil
}

// stubReady stands in for the /readyz handler (btpingo.Readiness in
// production) so router tests never probe anything.
type stubReady struct{}

func (stubReady) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"status":"ok","upstream":"ok"}`)
}

// Test_RouterAllowList pins the exact set of routes buildRouter mounts.
// It walks the REAL gin route table (r.Routes()), not the OpenAPI document,
// so a route registered directly on gin, which no OpenAPI spec lists, cannot
// slip past it (Test_EveryAPIRouteIsInTheOpenAPIDocument covers the other
// direction: huma is the default, a gin-only /api route needs a reason). It
// covers the root router too: a demo mounted on the root sits outside the JWT middleware
// entirely, the worse case.
//
// A fork that consciously mounts a new route adds it to want and the gate
// passes again. A route that lands without a want entry fails the build —
// the surprise #125 is about.
func Test_RouterAllowList(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(func(c *gin.Context) { c.Next() }, "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger)

	got := make(map[string]bool) // "METHOD /path" -> true
	for _, ri := range r.Routes() {
		got[ri.Method+" "+ri.Path] = true
	}

	// want is pinned from the first run of r.Routes() output. The
	// huma-generated block (four OpenAPI-spec variants + /docs +
	// /schemas/:schema) is captured wholesale rather than hand-guessed,
	// because huma v2.38.0 registers two /api/openapi-3.0.* downgrade
	// routes that a hand-list is easy to miss.
	want := map[string]bool{
		"GET /healthz":  true,
		"GET /version":  true,
		"HEAD /healthz": true,
		"HEAD /version": true,
		"GET /readyz":   true,
		"HEAD /readyz":  true,
		"GET /api/me":   true,
		// huma-generated (spec variants incl. 3.0 downgrades, docs UI, schemas)
		"GET /api/openapi.json":     true,
		"GET /api/openapi-3.0.json": true,
		"GET /api/openapi.yaml":     true,
		"GET /api/openapi-3.0.yaml": true,
		"GET /api/docs":             true,
		"GET /api/schemas/:schema":  true,
	}

	for route := range demoRoutes {
		want[route] = true
	}

	missing := diff(want, got)
	unexpected := diff(got, want)

	if len(missing) > 0 || len(unexpected) > 0 {
		sort.Strings(missing)
		sort.Strings(unexpected)
		t.Errorf("route table drifted from allow-list\n"+
			"  missing (in want, not in router):\n    %s\n"+
			"  unexpected (in router, not in want):\n    %s",
			strings.Join(missing, "\n    "),
			strings.Join(unexpected, "\n    "))
	}
}

// diff returns the keys in a that are not in b.
func diff(a, b map[string]bool) []string {
	var out []string
	for k := range a {
		if !b[k] {
			out = append(out, k)
		}
	}
	return out
}

// Test_ServedOpenAPISpec_DeclaresAPIServer pins a real regression: huma
// mounts every operation's path relative to the "api" gin.Group (so the
// spec's own paths read "/adt-discovery", not "/api/adt-discovery"), and
// without an explicit `servers` entry the spec never says those relative
// paths are rooted at /api. A generated client, or the "Try it" button
// on /api/docs, would then call the un-prefixed path against the current
// origin and 404. openAPIConfig sets cfg.Servers = []*huma.Server{{URL:
// "/api"}} to fix that; this test serves the real route and asserts the
// JSON actually carries it, rather than only unit-testing openAPIConfig()
// in isolation.
func Test_ServedOpenAPISpec_DeclaresAPIServer(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(func(c *gin.Context) { c.Next() }, "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger)

	req := httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/openapi.json: got status %d, want 200; body: %s", rec.Code, rec.Body.String())
	}

	var spec struct {
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatalf("decode /api/openapi.json: %v; body: %s", err, rec.Body.String())
	}
	if len(spec.Servers) == 0 {
		t.Fatal("served spec has no `servers` entry; relative operation paths (e.g. /adt-discovery) are not rooted at /api")
	}
	if spec.Servers[0].URL != "/api" {
		t.Errorf("spec.servers[0].url = %q, want %q", spec.Servers[0].URL, "/api")
	}
}

// Test_HumapingoInstall_PrecedesRegistration checks in the source that
// buildRouter calls humapingo.Install before it builds the huma API and
// registers operations. huma derives the published error schema at
// registration, and Install is once-per-process, so a served-document
// test in this package cannot see a wrong order; production, which calls
// buildRouter once, would publish application/problem+json.
func Test_HumapingoInstall_PrecedesRegistration(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	install := bytes.Index(src, []byte("\thumapingo.Install()"))
	if install < 0 {
		t.Fatal("main.go: no humapingo.Install() call")
	}
	for _, later := range []string{"humagin.NewWithGroup(", "registerRoutes("} {
		i := bytes.Index(src, []byte(later))
		if i < 0 {
			t.Fatalf("main.go: no %s call", later)
		}
		if i < install {
			t.Errorf("main.go: %s comes before humapingo.Install()", later)
		}
	}
}

// Test_ServedOpenAPISpec_PublishesEnvelopeErrors pins that the served
// document publishes the btpingo envelope (application/json) as the error
// schema of an operation, not huma's application/problem+json. It cannot
// catch a wrong ORDER of Install and Register on its own: Install runs
// once per process, and an earlier test's buildRouter has already run it.
// Test_HumapingoInstall_PrecedesRegistration checks the order..
func Test_ServedOpenAPISpec_PublishesEnvelopeErrors(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(func(c *gin.Context) { c.Next() }, "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger, testRoutes)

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
	def, ok := spec.Paths["/test-get"]["get"].Responses["default"]
	if !ok {
		t.Fatalf("no default (error) response published for GET /test-get")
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
