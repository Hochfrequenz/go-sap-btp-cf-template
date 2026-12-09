package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/hochfrequenz/btpingo"
	"github.com/hochfrequenz/btpingo/btpingotest"
)

// anyDestCaller serves every destination name through one
// btpingotest.HandlerCaller. The example handlers' destination name is a
// literal apply-config rewrites in examples/ only, so a test here must
// not depend on it.
type anyDestCaller struct{ hc *btpingotest.HandlerCaller }

func (a anyDestCaller) CallOnPremise(ctx context.Context, _, method, path string,
	h http.Header, body io.Reader) (*http.Response, error) {
	return a.hc.CallOnPremise(ctx, btpingotest.DefaultDestinationName, method, path, h, body)
}

func newAnyDestCaller(t *testing.T, sap http.Handler, breaker *btpingo.LogonBreaker) anyDestCaller {
	t.Helper()
	hc, err := btpingotest.NewHandlerCaller(sap, btpingotest.WithLogonBreaker(breaker))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hc.Close)
	return anyDestCaller{hc: hc}
}

// Test_Readyz_WiringWithLogonBreaker drives /readyz through the production
// wiring (newReadiness + buildRouter) against a fake SAP behind the real
// logon breaker. It pins the properties the wiring exists for:
//
//   - /readyz is unauthenticated and reports the on-prem chain, with the
//     fixed {"status","upstream"} bodies;
//   - once SAP has rejected the logon, further /readyz calls do not reach
//     SAP, so an anonymous caller cannot add failed logons towards the SAP
//     user lock (the probe goes through the breaker; this subtest would
//     pass without the gate too, the third one is the gate's own test);
//   - the gate drops a cached "ready" as soon as the breaker opens, so
//     /readyz does not report ready for up to a TTL while every API call
//     is refused.
func Test_Readyz_WiringWithLogonBreaker(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	rejectAuth := func(c *gin.Context) { c.AbortWithStatus(http.StatusUnauthorized) }

	t.Run("ready when SAP answers 2xx, without a token", func(t *testing.T) {
		var hits atomic.Int32
		sap := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		})
		breaker := btpingo.NewLogonBreaker()
		caller := newAnyDestCaller(t, sap, breaker)
		r := buildRouter(rejectAuth, "", caller, fakeRouteMutator{}, testDestination, newReadiness(caller, testDestination, breaker), logger)

		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != `{"status":"ok","upstream":"ok"}` {
			t.Fatalf("GET /readyz: got %d %s, want 200 ok", rec.Code, rec.Body.String())
		}
		if hits.Load() != 1 {
			t.Fatalf("SAP hits: got %d, want 1", hits.Load())
		}
	})

	t.Run("a rejected logon is probed once, then the gate holds", func(t *testing.T) {
		var hits atomic.Int32
		sap := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="SAP"`)
			w.WriteHeader(http.StatusUnauthorized)
		})
		breaker := btpingo.NewLogonBreaker()
		caller := newAnyDestCaller(t, sap, breaker)
		ready := newReadiness(caller, testDestination, breaker)
		r := buildRouter(rejectAuth, "", caller, fakeRouteMutator{}, testDestination, ready, logger)

		for i := range 5 {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if rec.Code != http.StatusServiceUnavailable ||
				rec.Body.String() != `{"status":"degraded","upstream":"unreachable"}` {
				t.Fatalf("call %d: got %d %s, want 503 degraded", i, rec.Code, rec.Body.String())
			}
			// Invalidate drops the cache, so a cached result is not
			// what keeps later calls away from SAP.
			ready.Invalidate()
		}
		if hits.Load() != 1 {
			t.Fatalf("SAP hits: got %d, want 1 (each further hit is a failed logon)", hits.Load())
		}
	})

	t.Run("the gate drops a cached ready when the breaker opens", func(t *testing.T) {
		var reject atomic.Bool
		sap := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if reject.Load() {
				w.Header().Set("WWW-Authenticate", `Basic realm="SAP"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
		breaker := btpingo.NewLogonBreaker()
		caller := newAnyDestCaller(t, sap, breaker)
		r := buildRouter(func(c *gin.Context) { c.Next() }, "", caller, fakeRouteMutator{}, testDestination,
			newReadiness(caller, testDestination, breaker), logger)

		get := func(path string) *httptest.ResponseRecorder {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			return rec
		}
		if rec := get("/readyz"); rec.Code != http.StatusOK {
			t.Fatalf("first /readyz: got %d, want 200", rec.Code)
		}
		// The password goes bad; the next API call is rejected by SAP
		// and opens the breaker.
		reject.Store(true)
		_, _ = caller.CallOnPremise(context.Background(), testDestination, http.MethodGet, "/probe", nil, nil)
		// "ready" is still cached (TTL 30 s); only the gate can turn
		// it into "not ready" now.
		if rec := get("/readyz"); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("/readyz after the breaker opened: got %d, want 503", rec.Code)
		}
	})
}
