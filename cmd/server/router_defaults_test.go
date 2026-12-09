package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/hochfrequenz/btpingo"
)

// erroringCaller makes every on-prem call fail, so a huma route answers
// with an error body.
type erroringCaller struct{}

func (erroringCaller) CallOnPremise(context.Context, string, string, string, http.Header, io.Reader) (*http.Response, error) {
	return nil, errors.New("unreachable")
}

// discoveryCaller answers every call with a minimal ADT discovery document.
type discoveryCaller struct{}

func (discoveryCaller) CallOnPremise(context.Context, string, string, string, http.Header, io.Reader) (*http.Response, error) {
	const doc = `<app:service xmlns:app="http://www.w3.org/2007/app" xmlns:atom="http://www.w3.org/2005/Atom"><app:workspace><atom:title>Core</atom:title></app:workspace></app:service>`
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(doc))}, nil
}

func newDefaultsRouter(t *testing.T, caller btpingo.OnPremCaller) (*gin.Engine, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	return buildRouter(func(c *gin.Context) { c.Next() }, caller, fakeRouteMutator{}, testDestination, stubReady{}, logger), &logs
}

func serve(r http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func decodeEnvelope(t *testing.T, rec *httptest.ResponseRecorder) btpingo.ErrorEnvelope {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type: got %q, want application/json; body %q", ct, rec.Body.String())
	}
	var env btpingo.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("body is not the envelope: %v; body %q", err, rec.Body.String())
	}
	if env.Error.RequestID == "" || env.Error.RequestID != rec.Header().Get(btpingo.RequestIDHeader) {
		t.Errorf("request_id: got %q, header %q", env.Error.RequestID, rec.Header().Get(btpingo.RequestIDHeader))
	}
	return env
}

// Test_WrongVerb_Is405WithAllowAndEnvelope pins HandleMethodNotAllowed +
// NoMethod: a wrong verb on an existing path is a 405 with Allow and the
// envelope, not a text/plain 404, and it is access-logged.
func Test_WrongVerb_Is405WithAllowAndEnvelope(t *testing.T) {
	r, logs := newDefaultsRouter(t, erroringCaller{})
	rec := serve(r, http.MethodPut, "/healthz")

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("PUT /healthz: got %d, want 405", rec.Code)
	}
	if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow: got %q, want %q", got, "GET, HEAD")
	}
	if env := decodeEnvelope(t, rec); env.Error.Code != btpingo.CodeMethodNotAllowed {
		t.Errorf("code: got %q", env.Error.Code)
	}
	if !strings.Contains(logs.String(), `"path":"/healthz","status":405`) {
		t.Errorf("no access-log line for the 405; logs: %s", logs.String())
	}
}

// Test_WrongVerbOnAPI_Is405BeforeAuth pins what the main.go comment and
// the README say: NoMethod is engine-wide, so a wrong verb on an /api
// path answers 405 even without a token (revealing only which verbs the
// path has), while the right verb still meets the auth middleware.
func Test_WrongVerbOnAPI_Is405BeforeAuth(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	rejectAuth := func(c *gin.Context) { c.AbortWithStatus(http.StatusUnauthorized) }
	r := buildRouter(rejectAuth, discoveryCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger)

	rec := serve(r, http.MethodPost, "/api/adt-discovery")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET" {
		t.Errorf("POST /api/adt-discovery without token: got %d Allow %q, want 405 Allow GET", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := serve(r, http.MethodGet, "/api/adt-discovery"); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/adt-discovery without token: got %d, want 401", rec.Code)
	}
}

// Test_UnknownPath_Is404Envelope pins NoRoute.
func Test_UnknownPath_Is404Envelope(t *testing.T) {
	r, logs := newDefaultsRouter(t, erroringCaller{})
	rec := serve(r, http.MethodGet, "/nope")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /nope: got %d, want 404", rec.Code)
	}
	if env := decodeEnvelope(t, rec); env.Error.Code != btpingo.CodeNotFound {
		t.Errorf("code: got %q", env.Error.Code)
	}
	if !strings.Contains(logs.String(), `"path":"/nope","status":404`) {
		t.Errorf("no access-log line for the 404; logs: %s", logs.String())
	}
}

// Test_TrailingSlash_IsNotRedirected pins RedirectTrailingSlash = false
// and RedirectFixedPath = false: gin's redirects happen before any
// middleware, so they would carry no request_id and no access-log line.
func Test_TrailingSlash_IsNotRedirected(t *testing.T) {
	r, _ := newDefaultsRouter(t, discoveryCaller{})
	for _, path := range []string{"/api/adt-discovery/", "/healthz/", "/API/adt-discovery", "/api//adt-discovery"} {
		rec := serve(r, http.MethodGet, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: got %d (Location %q), want a 404", path, rec.Code, rec.Header().Get("Location"))
			continue
		}
		decodeEnvelope(t, rec)
	}
}

// Test_Probes_AnswerHEAD pins HEAD on /healthz and /version.
func Test_Probes_AnswerHEAD(t *testing.T) {
	r, _ := newDefaultsRouter(t, erroringCaller{})
	for _, path := range []string{"/healthz", "/version", "/readyz"} {
		if rec := serve(r, http.MethodHead, path); rec.Code != http.StatusOK {
			t.Errorf("HEAD %s: got %d, want 200", path, rec.Code)
		}
	}
}

// Test_HumaResponses_CarryNoSchemaLink pins cfg.CreateHooks = nil: huma's
// default SchemaLinkTransformer would add a host-derived "$schema" key to
// every body and a Link header, so bodies would differ per hostname and
// be partly caller-controlled (X-Forwarded-Host).
func Test_HumaResponses_CarryNoSchemaLink(t *testing.T) {
	for name, caller := range map[string]btpingo.OnPremCaller{
		"success": discoveryCaller{},
		"error":   erroringCaller{},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newDefaultsRouter(t, caller)
			req := httptest.NewRequest(http.MethodGet, "/api/adt-discovery", nil)
			req.Header.Set("X-Forwarded-Host", "evil.example")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if strings.Contains(rec.Body.String(), "$schema") {
				t.Errorf("body carries $schema: %s", rec.Body.String())
			}
			if l := rec.Header().Get("Link"); l != "" {
				t.Errorf("Link header present: %q", l)
			}
		})
	}
}

// Test_OpenAPIVersion_IsTheBuildVersion pins that info.version comes from
// the -ldflags version (tag without the leading "v"), not a literal.
func Test_OpenAPIVersion_IsTheBuildVersion(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	version = "v1.2.3"

	r, _ := newDefaultsRouter(t, erroringCaller{})
	rec := serve(r, http.MethodGet, "/api/openapi.json")
	var spec struct {
		Info struct {
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Info.Version != "1.2.3" {
		t.Errorf("info.version: got %q, want 1.2.3", spec.Info.Version)
	}
}

// Test_OpenAPIVersion_NoLiteralInSource fails if a version literal comes
// back into the huma.DefaultConfig call: a literal that humans are asked
// to bump goes stale (a reminder comment is not a mechanism).
func Test_OpenAPIVersion_NoLiteralInSource(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := regexp.MustCompile(`huma\.DefaultConfig\([^)]*\)?\)`).FindAll(src, -1)
	if len(calls) != 1 {
		t.Fatalf("want exactly one huma.DefaultConfig call in main.go, found %d", len(calls))
	}
	if !regexp.MustCompile(`^huma\.DefaultConfig\("(?:\\.|[^"\\])*",\s*openAPIVersion\(\)\)$`).Match(calls[0]) {
		t.Errorf("huma.DefaultConfig must take openAPIVersion() as its version, got %s", calls[0])
	}
}
