package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/corbym/gocrest/is"
	"github.com/corbym/gocrest/then"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"github.com/hochfrequenz/btpingo/ginpingo"
)

// claimsStubAuth is a stand-in authMW that behaves like the real JWT
// middleware just enough for the routes behind it: it stashes empty
// jwt.MapClaims and calls c.Next(). It does no token validation: these
// tests are about requireJSONBody, not auth.
func claimsStubAuth(c *gin.Context) {
	c.Set(ginpingo.ClaimsContextKey, jwt.MapClaims{})
	c.Next()
}

// Test_RequireJSONBody_Post exercises requireJSONBody through the real
// chain buildRouter assembles (auth -> requireJSONBody -> handler), not
// the middleware in isolation, so a change to where it is installed in
// buildRouter is also covered.
//
// Mutation-proved: dropping requireJSONBody from buildRouter, or letting a
// missing Content-Type through, fails this table.
func Test_RequireJSONBody_Post(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		setHeader   bool
		want415     bool
	}{
		{"application/json", "application/json", true, false},
		{"application/json with charset", "application/json; charset=utf-8", true, false},
		{"text/plain", "text/plain", true, true},
		{"form-urlencoded", "application/x-www-form-urlencoded", true, true},
		{"multipart form-data", "multipart/form-data; boundary=x", true, true},
		{"missing Content-Type", "", false, true},
		{"malformed Content-Type", ";;;not-a-media-type", true, true},
	}

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(claimsStubAuth, "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger, testRoutes)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/test-post", strings.NewReader(`{"name":"x"}`))
			if tc.setHeader {
				req.Header.Set("Content-Type", tc.contentType)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if tc.want415 {
				then.AssertThat(t, w.Code, is.EqualTo(http.StatusUnsupportedMediaType))
			} else {
				then.AssertThat(t, w.Code, is.EqualTo(http.StatusOK))
			}
		})
	}
}

// Test_RequireJSONBody_SafeMethodsUnaffected asserts GET on the /api group
// is never blocked by requireJSONBody, whatever Content-Type it carries
// (typically none) — it's a read request, and huma's own GET-only routes
// (openapi.json, docs, schemas, the test GET route) rely on that being true.
//
// HEAD and OPTIONS are exempted the same way, but no route buildRouter
// registers actually answers either method (gin 404s before any group
// middleware runs), so they are covered on a bare engine instead, in
// Test_RequireJSONBody_Methods (json_body_unit_test.go).
func Test_RequireJSONBody_SafeMethodsUnaffected(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(claimsStubAuth, "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger, testRoutes)

	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	then.AssertThat(t, w.Code, is.EqualTo(http.StatusOK))
}
