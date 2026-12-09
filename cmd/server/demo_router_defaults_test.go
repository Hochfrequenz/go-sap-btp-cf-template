package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/hochfrequenz/btpingo"
)

// Router-default tests that need a real route behind them. They drive
// the demo routes, so apply-config deletes this file together with them
// (README §"Not rewritten - manual fork chores"); the generic defaults
// are pinned in router_defaults_test.go. Re-create the ones you want
// against your own first route.

// discoveryCaller answers every call with a minimal ADT discovery document.
type discoveryCaller struct{}

func (discoveryCaller) CallOnPremise(context.Context, string, string, string, http.Header, io.Reader) (*http.Response, error) {
	const doc = `<app:service xmlns:app="http://www.w3.org/2007/app" xmlns:atom="http://www.w3.org/2005/Atom"><app:workspace><atom:title>Core</atom:title></app:workspace></app:service>`
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(doc))}, nil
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

// Test_TrailingSlash_IsNotRedirected_OnDemoRoutes pins RedirectTrailingSlash = false
// and RedirectFixedPath = false: gin's redirects happen before any
// middleware, so they would carry no request_id and no access-log line.
func Test_TrailingSlash_IsNotRedirected_OnDemoRoutes(t *testing.T) {
	r, _ := newDefaultsRouter(t, discoveryCaller{})
	for _, path := range []string{"/api/adt-discovery/", "/API/adt-discovery", "/api//adt-discovery"} {
		rec := serve(r, http.MethodGet, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: got %d (Location %q), want a 404", path, rec.Code, rec.Header().Get("Location"))
			continue
		}
		decodeEnvelope(t, rec)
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
