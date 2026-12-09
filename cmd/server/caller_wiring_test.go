package main

import (
	"encoding/json"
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

// authWithClaims stands in for ginpingo.JWT: it stores jwt.MapClaims under
// ginpingo.ClaimsContextKey, the type and key the real middleware uses.
func authWithClaims(claims jwt.MapClaims) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(ginpingo.ClaimsContextKey, claims)
		c.Next()
	}
}

// Test_CallerContext_ClaimsReachAHumaHandler pins the real wiring: claims
// that the (stand-in) JWT middleware put on the gin context reach a huma
// handler through the request context. GET /api/me is that handler; the
// test fails if callerContext is missing, runs before the auth middleware,
// or stops recognising the claims type.
func Test_CallerContext_ClaimsReachAHumaHandler(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	claims := jwt.MapClaims{"user_name": "bob@example", "scope": []any{"app!t1.User"}, "cid": "client-7"}
	r := buildRouter(authWithClaims(claims), "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	then.AssertThat(t, rec.Code, is.EqualTo(http.StatusOK))

	var body struct {
		Claims map[string]any `json:"claims"`
	}
	then.AssertThat(t, json.Unmarshal(rec.Body.Bytes(), &body), is.Nil())
	then.AssertThat(t, body.Claims["user_name"], is.EqualTo(any("bob@example")))
	then.AssertThat(t, body.Claims["cid"], is.EqualTo(any("client-7")))
}

// Without claims (a stub auth that sets none) the handler sees none:
// null, as before the migration, never a panic.
func Test_CallerContext_NoClaimsMeansNull(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(func(c *gin.Context) { c.Next() }, "", fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	then.AssertThat(t, rec.Code, is.EqualTo(http.StatusOK))
	then.AssertThat(t, strings.TrimSpace(rec.Body.String()), is.EqualTo(`{"claims":null}`))
}
