package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/corbym/gocrest/is"
	"github.com/corbym/gocrest/then"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"github.com/hochfrequenz/btpingo"
	"github.com/hochfrequenz/btpingo/ginpingo"
)

// scriptedCaller is one fake for both on-prem interfaces: it runs fn,
// which may cancel the request context before it returns an error, the
// way a client that hangs up while SAP is still thinking does.
type scriptedCaller struct {
	fn func() (*http.Response, error)
}

func (s scriptedCaller) CallOnPremise(_ context.Context, _, _, _ string,
	_ http.Header, _ io.Reader) (*http.Response, error) {
	return s.fn()
}

func (s scriptedCaller) CallOnPremiseMutating(_ context.Context, _, _, _ string,
	_ http.Header, _ io.Reader) (*http.Response, error) {
	return s.fn()
}

// captureLogs replaces the default slog logger for one test and returns
// the buffer the lines land in (text format, DEBUG and up). It swaps a
// process-global, so tests using it must not call t.Parallel.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// claimsMW stands in for the JWT middleware and supplies the claims the
// gin POST handler reads.
func claimsMW(c *gin.Context) {
	c.Set(ginpingo.ClaimsContextKey, jwt.MapClaims{"user_name": "tester"})
	c.Next()
}

// testDestination is an arbitrary destination name; the router takes it as a
// parameter (SAP_DESTINATION in production).
const testDestination = "SAPTEST"

const discoveryXML = `<?xml version="1.0" encoding="utf-8"?>
<app:service xmlns:app="http://www.w3.org/2007/app" xmlns:atom="http://www.w3.org/2005/Atom">
  <app:workspace><atom:title>Core</atom:title></app:workspace>
</app:service>`

// routes under test: one huma GET and one gin POST.
var clientGoneRoutes = []struct {
	name, method, path, body string
}{
	{"huma adt-discovery", http.MethodGet, "/api/adt-discovery", ""},
	{"gin adt-checkrun", http.MethodPost, "/api/adt-checkrun", `{"object_uri":"/sap/bc/adt/oo/classes/cl_abap_syntax"}`},
}

func serveGone(t *testing.T, caller scriptedCaller, method, path, body string,
	ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(claimsMW, caller, caller, testDestination, stubReady{}, logger)
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// A client that hangs up while the handler waits for SAP is not an
// upstream failure: exactly one INFO line, no ERROR, status 499.
func Test_ClientGone_CancelledBeforeUpstreamReturns(t *testing.T) {
	for _, rt := range clientGoneRoutes {
		t.Run(rt.name, func(t *testing.T) {
			logs := captureLogs(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			caller := scriptedCaller{fn: func() (*http.Response, error) {
				cancel()
				return nil, fmt.Errorf("dial: %w", context.Canceled)
			}}
			w := serveGone(t, caller, rt.method, rt.path, rt.body, ctx)

			then.AssertThat(t, w.Code, is.EqualTo(btpingo.StatusClientClosedRequest))
			out := logs.String()
			then.AssertThat(t, strings.Count(out, "client disconnected"), is.EqualTo(1))
			then.AssertThat(t, strings.Contains(out, "request_id="), is.True())
			then.AssertThat(t, strings.Contains(out, "level=ERROR"), is.False())
			then.AssertThat(t, strings.Contains(out, "api error"), is.False())
		})
	}
}

// The guard must not hide real failures: a Canceled that arrives while
// the client is still connected is an upstream error.
func Test_ClientGone_CancelledUpstreamWithLiveClientIsAnError(t *testing.T) {
	for _, rt := range clientGoneRoutes {
		t.Run(rt.name, func(t *testing.T) {
			logs := captureLogs(t)
			caller := scriptedCaller{fn: func() (*http.Response, error) {
				return nil, fmt.Errorf("shared call: %w", context.Canceled)
			}}
			w := serveGone(t, caller, rt.method, rt.path, rt.body, context.Background())

			then.AssertThat(t, w.Code, is.EqualTo(http.StatusBadGateway))
			out := logs.String()
			then.AssertThat(t, strings.Contains(out, "level=ERROR"), is.True())
			then.AssertThat(t, strings.Contains(out, "client disconnected"), is.False())
		})
	}
}

// An on-prem timeout is 504 upstream_timeout, not 502, so a client can
// tell "SAP is slow" from "SAP is down".
func Test_UpstreamTimeout_Is504(t *testing.T) {
	for _, rt := range clientGoneRoutes {
		t.Run(rt.name, func(t *testing.T) {
			logs := captureLogs(t)
			caller := scriptedCaller{fn: func() (*http.Response, error) {
				return nil, fmt.Errorf("call: %w", context.DeadlineExceeded)
			}}
			w := serveGone(t, caller, rt.method, rt.path, rt.body, context.Background())

			then.AssertThat(t, w.Code, is.EqualTo(http.StatusGatewayTimeout))
			var env btpingo.ErrorEnvelope
			then.AssertThat(t, json.Unmarshal(w.Body.Bytes(), &env), is.Nil())
			then.AssertThat(t, string(env.Error.Code), is.EqualTo("upstream_timeout"))
			then.AssertThat(t, strings.Contains(logs.String(), "client disconnected"), is.False())
		})
	}
}

// brokenWriter fails every body write the way a closed socket does.
type brokenWriter struct {
	*httptest.ResponseRecorder
	writes *int
}

func (b brokenWriter) Write([]byte) (int, error) {
	*b.writes++
	return 0, &fakeOpError{err: syscall.EPIPE}
}

// fakeOpError is a minimal stand-in for the *net.OpError the net/http
// server returns; it unwraps to the errno like the real one.
type fakeOpError struct{ err error }

func (e *fakeOpError) Error() string { return "write tcp: " + e.err.Error() }
func (e *fakeOpError) Unwrap() error { return e.err }

// huma panics when it cannot write a response, and it only recognises a
// vanished client once the request context is cancelled. A write that
// fails first (EPIPE with a live context) therefore panics (reasoned from huma.go; the test shows the write failed and nothing noisy followed). gin's
// recovery (v1.12) treats EPIPE and ECONNRESET as a dead connection:
// it aborts without calling recoverPanic's handler, so no ERROR line, no
// stack trace and no second, equally doomed, envelope. This pins that
// behaviour of the dependency (measured 2026-12-09 with gin v1.12.0 and
// huma v2.41.0); it cannot see a gin upgrade that changes it other than
// by failing here.
func Test_ClientGone_BrokenPipeDuringHumaWrite(t *testing.T) {
	logs := captureLogs(t)
	caller := scriptedCaller{fn: func() (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Body:          io.NopCloser(strings.NewReader(discoveryXML)),
			ContentLength: -1,
		}, nil
	}}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	r := buildRouter(claimsMW, caller, caller, testDestination, stubReady{}, logger)
	writes := 0
	w := brokenWriter{httptest.NewRecorder(), &writes}
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/adt-discovery", nil))

	// huma wrote the body (failed), then tried its "error marshaling
	// response" fallback (failed again): two attempts mean the failing-write
	// branch ran. A single attempt would mean the write succeeded and the
	// assertions below pass vacuously.
	then.AssertThat(t, writes, is.EqualTo(2))
	out := logs.String()
	then.AssertThat(t, strings.Contains(out, "level=ERROR"), is.False())
	then.AssertThat(t, strings.Contains(out, "panic"), is.False())
	then.AssertThat(t, strings.Contains(out, "api error"), is.False())
}
