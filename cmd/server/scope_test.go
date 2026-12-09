package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/corbym/gocrest/is"
	"github.com/corbym/gocrest/then"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"github.com/hochfrequenz/btpingo"
	"github.com/hochfrequenz/btpingo/btpingotest"
	"github.com/hochfrequenz/btpingo/ginpingo"
)

// testScope is a qualified scope as XSUAA emits it, never the bare "User".
const testScope = "go-btp-mwe!t4242.User"

// authWithScopes stands in for ginpingo.JWT: a token that carries scopes
// (and no user), the way a client_credentials token does.
func authWithScopes(scopes ...string) gin.HandlerFunc {
	list := make([]any, len(scopes))
	for i, s := range scopes {
		list[i] = s
	}
	return authWithClaims(jwt.MapClaims{"scope": list})
}

func scopeRouter(t *testing.T, authMW gin.HandlerFunc, requiredScope string) *gin.Engine {
	t.Helper()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	return buildRouter(authMW, requiredScope, fakeRouteCaller{}, fakeRouteMutator{}, testDestination, stubReady{}, logger, testRoutes)
}

// Test_buildRouter_ScopeGateCoversEveryAPIRoute is the placement test.
// gin applies Use() only to routes registered after it, so a RequireScope
// appended at the end of buildRouter compiles, passes handler tests and
// enforces nothing. This walks the REAL route table: with the gate on, a
// token that lacks the scope must get 403 on every route under /api (the
// OpenAPI document and the docs page included, every method), and the
// probes outside /api stay public. A route that escapes the gate, for
// example one on a sibling group, fails here.
//
// Mutation-proved: moving RequireScope behind the huma registration, behind
// requireJSONBody, or dropping it from apiGuard fails this test. (Its order
// relative to callerContext is not observable from outside and is not
// pinned; callerContext only copies claims.)
func Test_buildRouter_ScopeGateCoversEveryAPIRoute(t *testing.T) {
	r := scopeRouter(t, authWithScopes("go-btp-mwe!t4242.SomethingElse"), testScope)

	checked := 0
	for _, ri := range r.Routes() {
		if !strings.HasPrefix(ri.Path, "/api/") {
			continue
		}
		path := routeParamValues(ri.Path)
		req := httptest.NewRequest(ri.Method, path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		checked++

		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: got %d, want 403 from the scope gate", ri.Method, ri.Path, rec.Code)
			continue
		}
		var env btpingo.ErrorEnvelope
		then.AssertThat(t, json.Unmarshal(rec.Body.Bytes(), &env), is.Nil())
		then.AssertThat(t, env.Error.Code, is.EqualTo(btpingo.CodeForbidden))
		then.AssertThat(t, env.Error.Message, is.EqualTo(btpingo.MissingScopeMessage(testScope)))
	}
	// Same walk with a body the JSON-only rule would refuse: the scope gate
	// must answer first (403), not requireJSONBody (415, which discloses the
	// payload rule to a caller without the scope).
	for _, ri := range r.Routes() {
		if !strings.HasPrefix(ri.Path, "/api/") || ri.Method == http.MethodGet || ri.Method == http.MethodHead {
			continue
		}
		req := httptest.NewRequest(ri.Method, routeParamValues(ri.Path), strings.NewReader("<x/>"))
		req.Header.Set("Content-Type", "text/plain")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with a text/plain body: got %d, want 403 before requireJSONBody", ri.Method, ri.Path, rec.Code)
		}
	}
	if checked < 8 {
		t.Fatalf("only %d /api routes checked; the route walk found too few to mean anything", checked)
	}

	for _, probe := range []string{"/healthz", "/version", "/readyz"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, probe, nil))
		then.AssertThat(t, rec.Code, is.EqualTo(http.StatusOK))
	}
}

// A token WITH the scope passes the gate, and the bare "User" does not
// count: it is the XSUAA qualified-scope gotcha the README names.
func Test_buildRouter_ScopeGate_ExactMatchOnTheQualifiedScope(t *testing.T) {
	for name, tc := range map[string]struct {
		scopes []string
		want   int
	}{
		"qualified scope present": {[]string{testScope}, http.StatusOK},
		"other scope only":        {[]string{"go-btp-mwe!t4242.Admin"}, http.StatusForbidden},
		"bare User":               {[]string{"User"}, http.StatusForbidden},
		"suffix lookalike":        {[]string{"x" + testScope}, http.StatusForbidden},
		"no scopes at all":        {nil, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			r := scopeRouter(t, authWithScopes(tc.scopes...), testScope)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
			then.AssertThat(t, rec.Code, is.EqualTo(tc.want))
		})
	}
}

// With XSUAA_REQUIRED_SCOPE unset the check is off, whatever the token
// carries: the documented default.
func Test_buildRouter_ScopeGate_OffWhenNoScopeIsConfigured(t *testing.T) {
	r := scopeRouter(t, authWithScopes(), "")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	then.AssertThat(t, rec.Code, is.EqualTo(http.StatusOK))
}

// Authentication still comes first: an unauthenticated caller gets the
// auth middleware's answer, not a 403 that hints at the scope.
func Test_buildRouter_ScopeGate_RunsAfterAuthentication(t *testing.T) {
	reject := func(c *gin.Context) { c.AbortWithStatus(http.StatusUnauthorized) }
	r := scopeRouter(t, reject, testScope)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/me", nil))
	then.AssertThat(t, rec.Code, is.EqualTo(http.StatusUnauthorized))
}

// A sibling group built from authChain keeps the scope check; one built from
// authMW alone, which the README used to recommend, does not. This is the
// reason the README now says to build sibling chains from authChain.
func Test_authChain_SiblingGroupKeepsTheScopeCheck(t *testing.T) {
	gin.SetMode(gin.TestMode)
	authMW := authWithScopes("go-btp-mwe!t4242.SomethingElse")

	guarded := gin.New()
	guarded.Group("/api", authChain(authMW, testScope)...).POST("/raw", func(c *gin.Context) { c.Status(http.StatusOK) })
	bare := gin.New()
	bare.Group("/api", authMW).POST("/raw", func(c *gin.Context) { c.Status(http.StatusOK) })

	do := func(r *gin.Engine) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/raw", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		return rec.Code
	}
	then.AssertThat(t, do(guarded), is.EqualTo(http.StatusForbidden))
	then.AssertThat(t, do(bare), is.EqualTo(http.StatusOK)) // the pitfall, pinned
}

// xs-security.json must carry the scope as an authority, so the app's own
// client_credentials token has it: without that, switching the check on
// locks out every machine client of the instance.
func Test_xsSecurityJSON_GrantsTheUserScopeAsAuthority(t *testing.T) {
	raw, err := os.ReadFile("../../xs-security.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Scopes      []struct{ Name string } `json:"scopes"`
		Authorities []string                `json:"authorities"`
	}
	then.AssertThat(t, json.Unmarshal(raw, &doc), is.Nil())
	then.AssertThat(t, doc.Authorities, is.EqualTo([]string{"$XSAPPNAME.User"}))
	found := false
	for _, s := range doc.Scopes {
		found = found || s.Name == "$XSAPPNAME.User"
	}
	then.AssertThat(t, found, is.True())
}

// End to end with the production auth middleware: ginpingo.JWT validating a
// REAL signed token minted by the btpingotest XSUAA mock, in front of the
// scope gate. The stand-in middleware in the tests above matches the claim
// type JWT stores today; this one fails if a btpingo upgrade changes how
// scopes travel from the token to RequireScope.
func Test_buildRouter_ScopeGate_WithARealJWT(t *testing.T) {
	const clientID = "sb-go-btp-mwe!t4242"
	xsuaa, err := btpingotest.NewXSUAA(btpingotest.XSUAAConfig{
		XSAppName:   "go-btp-mwe!t4242",
		AppClientID: clientID,
		Clients: []btpingotest.XSUAAClient{
			{ClientID: clientID, Secret: "s", Scopes: []string{testScope, "go-btp-mwe!t4242.Admin"}},
		},
	})
	then.AssertThat(t, err, is.Nil())
	srv := httptest.NewServer(xsuaa)
	t.Cleanup(srv.Close)
	validator, err := btpingo.NewJWTValidator(t.Context(), xsuaa.Credentials(srv.URL))
	then.AssertThat(t, err, is.Nil())
	r := scopeRouter(t, ginpingo.JWT(validator), testScope)

	get := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	with, err := xsuaa.MintToken(clientID, testScope)
	then.AssertThat(t, err, is.Nil())
	then.AssertThat(t, get(with).Code, is.EqualTo(http.StatusOK))

	without, err := xsuaa.MintToken(clientID, "go-btp-mwe!t4242.Admin")
	then.AssertThat(t, err, is.Nil())
	rec := get(without)
	then.AssertThat(t, rec.Code, is.EqualTo(http.StatusForbidden))
	then.AssertThat(t, strings.Contains(rec.Body.String(), btpingo.MissingScopeMessage(testScope)), is.True())
}
