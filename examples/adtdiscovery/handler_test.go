package adtdiscovery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/corbym/gocrest/is"
	"github.com/corbym/gocrest/then"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humagin"
	"github.com/gin-gonic/gin"

	"github.com/hochfrequenz/btpingo"
	"github.com/hochfrequenz/btpingo/btpingotest"
	"github.com/hochfrequenz/btpingo/ginpingo"
	"github.com/hochfrequenz/btpingo/humapingo"

	"github.com/hochfrequenz/go-sap-btp-cf-template/examples/adtdiscovery"
)

// testDestination is an arbitrary destination name: handlers take it as a
// parameter (SAP_DESTINATION in production), so no test depends on a real one.
const testDestination = "SAPTEST"

// TestMain installs the humapingo error envelope once for this test
// binary, as cmd/server's buildRouter does in production: huma's error
// constructors are process-global and must be set before the first
// huma.Register.
func TestMain(m *testing.M) {
	humapingo.Install()
	os.Exit(m.Run())
}

// fakeCaller mirrors the OnPremCaller pattern used elsewhere in
// examples/: one-method fake, no XSUAA / Destination / CC stubbing.
type fakeCaller struct {
	gotDest, gotMethod, gotPath string
	resp                        *http.Response
	err                         error
}

func (f *fakeCaller) CallOnPremise(_ context.Context, dest, method, path string,
	_ http.Header, _ io.Reader) (*http.Response, error) {
	f.gotDest, f.gotMethod, f.gotPath = dest, method, path
	return f.resp, f.err
}

// newRouter builds a minimal gin engine + huma.API mirroring the
// production wiring (humagin.NewWithGroup on a router group). Tests
// then httptest as before; the path matches whatever the group's
// prefix is. Empty prefix in tests so /adt-discovery is the path.
func newRouter(fake *fakeCaller) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("")
	hapi := humagin.NewWithGroup(r, api,
		huma.DefaultConfig("test", "0.0.0"))
	adtdiscovery.Register(hapi, fake, testDestination)
	return r
}

// Minimal valid ATOM service doc — two workspaces, three collections.
// Namespace prefixes are the real SAP ones but local-name matching
// means the test doesn't need to declare them in every attr.
const sapDiscoveryXML = `<?xml version="1.0" encoding="utf-8"?>
<app:service xmlns:app="http://www.w3.org/2007/app" xmlns:atom="http://www.w3.org/2005/Atom">
  <app:workspace>
    <atom:title>Core</atom:title>
    <app:collection href="/sap/bc/adt/core/unit/runs">
      <atom:title>Unit Test Runs</atom:title>
    </app:collection>
    <app:collection href="/sap/bc/adt/checkruns">
      <atom:title>Check Runs</atom:title>
    </app:collection>
  </app:workspace>
  <app:workspace>
    <atom:title>Repository</atom:title>
    <app:collection href="/sap/bc/adt/repository/informationsystem/search">
      <atom:title>Search</atom:title>
    </app:collection>
  </app:workspace>
</app:service>`

func Test_Handler_ReturnsTypedJSONFromSAPXML(t *testing.T) {
	fake := &fakeCaller{
		resp: &http.Response{
			StatusCode:    http.StatusOK,
			Header:        http.Header{"Content-Type": []string{"application/atomsvc+xml"}},
			Body:          io.NopCloser(strings.NewReader(sapDiscoveryXML)),
			ContentLength: -1,
		},
	}
	r := newRouter(fake)

	req := httptest.NewRequest(http.MethodGet, "/adt-discovery", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusOK))
	// huma serves successful responses as application/json.
	then.AssertThat(t,
		strings.Contains(w.Header().Get("Content-Type"), "application/json"),
		is.True())
	// No XML leak at the boundary.
	then.AssertThat(t, strings.Contains(w.Body.String(), "<?xml"), is.False())
	then.AssertThat(t, strings.Contains(w.Body.String(), "<app:"), is.False())

	var resp adtdiscovery.DiscoveryResponse
	then.AssertThat(t, json.Unmarshal(w.Body.Bytes(), &resp), is.Nil())
	then.AssertThat(t, len(resp.Workspaces), is.EqualTo(2))

	// Workspace 0: Core with two collections.
	then.AssertThat(t, resp.Workspaces[0].Title, is.EqualTo("Core"))
	then.AssertThat(t, len(resp.Workspaces[0].Collections), is.EqualTo(2))
	then.AssertThat(t, resp.Workspaces[0].Collections[0].Title, is.EqualTo("Unit Test Runs"))
	then.AssertThat(t, resp.Workspaces[0].Collections[0].Href,
		is.EqualTo("/sap/bc/adt/core/unit/runs"))
	then.AssertThat(t, resp.Workspaces[0].Collections[1].Href,
		is.EqualTo("/sap/bc/adt/checkruns"))

	// Workspace 1: Repository with one collection.
	then.AssertThat(t, resp.Workspaces[1].Title, is.EqualTo("Repository"))
	then.AssertThat(t, len(resp.Workspaces[1].Collections), is.EqualTo(1))
}

func Test_Handler_CallsCorrectSAPPath(t *testing.T) {
	fake := &fakeCaller{
		resp: &http.Response{
			StatusCode:    http.StatusOK,
			Body:          io.NopCloser(strings.NewReader(sapDiscoveryXML)),
			ContentLength: -1,
		},
	}
	r := newRouter(fake)

	req := httptest.NewRequest(http.MethodGet, "/adt-discovery", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusOK))
	then.AssertThat(t, fake.gotDest, is.EqualTo(testDestination))
	then.AssertThat(t, fake.gotMethod, is.EqualTo(http.MethodGet))
	then.AssertThat(t, fake.gotPath, is.EqualTo("/sap/bc/adt/discovery"))
}

// Test_Handler_SurfacesUpstreamErrorAs502 pins the upstream-failure
// path. With humapingo installed, huma errors carry the same
// btpingo.ErrorEnvelope as the gin-style handlers. Clients switch on
// status and code; the message carries the user-safe detail classified
// by btpingo.ClassifyOnPremError.
func Test_Handler_SurfacesUpstreamErrorAs502(t *testing.T) {
	fake := &fakeCaller{err: errors.New("on-prem system unreachable")}
	r := newRouter(fake)

	req := httptest.NewRequest(http.MethodGet, "/adt-discovery", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusBadGateway))
	var env btpingo.ErrorEnvelope
	then.AssertThat(t, json.Unmarshal(w.Body.Bytes(), &env), is.Nil())
	then.AssertThat(t, env.Error.Code, is.EqualTo(btpingo.CodeUpstreamUnreachable))
	// errors.New(...) has no recognised sentinel → transport-error branch.
	then.AssertThat(t, env.Error.Message, is.EqualTo("on-premise transport error"))
	// No leakage of Go error text — the underlying err is captured
	// for operator side, not surfaced in the envelope.
	then.AssertThat(t,
		strings.Contains(w.Body.String(), "on-prem system unreachable"), is.False())
}

// Test_Handler_ClassifiesDestinationNotFoundAs502 pins that the
// classifier's destination-not-found branch reaches the wire — proves
// the handler delegates to btpingo.ClassifyOnPremError rather than emitting
// a single constant detail for every error.
func Test_Handler_ClassifiesDestinationNotFoundAs502(t *testing.T) {
	fake := &fakeCaller{err: btpingo.ErrDestinationNotFound}
	r := newRouter(fake)

	req := httptest.NewRequest(http.MethodGet, "/adt-discovery", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusBadGateway))
	var env btpingo.ErrorEnvelope
	then.AssertThat(t, json.Unmarshal(w.Body.Bytes(), &env), is.Nil())
	then.AssertThat(t, env.Error.Message, is.EqualTo("destination not found"))
}

func Test_Handler_SurfacesMalformedXMLAs502(t *testing.T) {
	fake := &fakeCaller{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`<html>maintenance</html>`)),
		},
	}
	r := newRouter(fake)

	req := httptest.NewRequest(http.MethodGet, "/adt-discovery", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusBadGateway))
	var env btpingo.ErrorEnvelope
	then.AssertThat(t, json.Unmarshal(w.Body.Bytes(), &env), is.Nil())
	then.AssertThat(t, env.Error.Code, is.EqualTo(btpingo.CodeUpstreamUnreachable))
}

func Test_Handler_SurfacesNon2xxAs502(t *testing.T) {
	fake := &fakeCaller{
		resp: &http.Response{
			StatusCode: http.StatusInternalServerError,
			Body:       io.NopCloser(strings.NewReader("")),
		},
	}
	r := newRouter(fake)

	req := httptest.NewRequest(http.MethodGet, "/adt-discovery", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusBadGateway))
	var env btpingo.ErrorEnvelope
	then.AssertThat(t, json.Unmarshal(w.Body.Bytes(), &env), is.Nil())
	then.AssertThat(t, env.Error.Code, is.EqualTo(btpingo.CodeUpstreamUnreachable))
	// SAP HTTP status surfaces in the detail — the diagnosability
	// fix from issue #68 motivated by PR #67's 400-from-SAP debug pain.
	then.AssertThat(t, env.Error.Message, is.EqualTo("on-premise system returned HTTP 500"))
}

// errReader returns a controlled error from Read so the io.ReadAll
// failure branch in the handler is exercised.
type errReader struct{ err error }

func (e errReader) Read(_ []byte) (int, error) { return 0, e.err }

func Test_Handler_SurfacesBodyReadErrorAs502(t *testing.T) {
	fake := &fakeCaller{
		resp: &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(errReader{err: errors.New("read failed")}),
		},
	}
	r := newRouter(fake)

	req := httptest.NewRequest(http.MethodGet, "/adt-discovery", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusBadGateway))
	var env btpingo.ErrorEnvelope
	then.AssertThat(t, json.Unmarshal(w.Body.Bytes(), &env), is.Nil())
	then.AssertThat(t, env.Error.Code, is.EqualTo(btpingo.CodeUpstreamUnreachable))
}

// Test_Register_AppearsInOpenAPISpec pins that registering the handler
// produces an OpenAPI operation in the auto-generated /openapi.json.
// A future regression that drops huma.Register or breaks the input/
// output type discovery would silently disappear from the spec — this
// test catches that.
func Test_Register_AppearsInOpenAPISpec(t *testing.T) {
	fake := &fakeCaller{}
	r := newRouter(fake)

	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusOK))
	// Crude shape-check: the spec must mention our path AND the
	// derived operation ID. Full schema validation is huma's
	// concern, not ours.
	body := w.Body.String()
	then.AssertThat(t, strings.Contains(body, "/adt-discovery"), is.True())
	then.AssertThat(t, strings.Contains(body, "adt-discovery"), is.True())
}

// newRouterFor is newRouter for any OnPremCaller (here a HandlerCaller).
func newRouterFor(caller btpingo.OnPremCaller) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	adtdiscovery.Register(humagin.NewWithGroup(r, r.Group(""), huma.DefaultConfig("test", "0.0.0")), caller, testDestination)
	return r
}

// sapDiscoveryServer is a fake SAP: it answers 401 on the first request (as
// an ICF does when a session has expired) and serves the discovery document
// from then on. It also records what reached it.
func sapDiscoveryServer(hits *int, gotAccept *string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		*gotAccept = r.Header.Get("Accept")
		if *hits == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/atomsvc+xml")
		_, _ = io.WriteString(w, sapDiscoveryXML)
	})
}

// Test_Handler_ViaHandlerCaller drives the handler through
// btpingotest.HandlerCaller instead of a one-method fake. HandlerCaller
// serves a fake SAP (an http.Handler) over a loopback port and shares
// btpingo's real Service code paths: header filtering, the one 401 retry,
// the response size limit, the redirect policy and the CSRF handshake. Use it
// when the handler's behaviour depends on those; the one-method fakes above
// stay the default for plain handler logic.
func Test_Handler_ViaHandlerCaller(t *testing.T) {
	t.Run("401 is retried once and the typed JSON comes out", func(t *testing.T) {
		var hits int
		var gotAccept string
		caller, err := btpingotest.NewHandlerCaller(sapDiscoveryServer(&hits, &gotAccept),
			btpingotest.WithDestinationName(testDestination))
		then.AssertThat(t, err, is.Nil())
		t.Cleanup(caller.Close)

		rec := httptest.NewRecorder()
		newRouterFor(caller).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/adt-discovery", nil))

		then.AssertThat(t, rec.Code, is.EqualTo(http.StatusOK))
		then.AssertThat(t, hits, is.EqualTo(2))
		then.AssertThat(t, gotAccept, is.EqualTo("application/atomsvc+xml"))
		var got adtdiscovery.DiscoveryResponse
		then.AssertThat(t, json.Unmarshal(rec.Body.Bytes(), &got), is.Nil())
		then.AssertThat(t, len(got.Workspaces), is.EqualTo(2))
	})

	t.Run("a response over the size limit is a 502", func(t *testing.T) {
		hits, gotAccept := 1, "" // start at 1 so the fake SAP answers 200 immediately (no 401 first)
		caller, err := btpingotest.NewHandlerCaller(sapDiscoveryServer(&hits, &gotAccept),
			btpingotest.WithDestinationName(testDestination),
			btpingotest.WithResponseSizeLimit(64))
		then.AssertThat(t, err, is.Nil())
		t.Cleanup(caller.Close)

		rec := httptest.NewRecorder()
		newRouterFor(caller).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/adt-discovery", nil))

		then.AssertThat(t, rec.Code, is.EqualTo(http.StatusBadGateway))
		then.AssertThat(t, hits, is.EqualTo(2))
		then.AssertThat(t, strings.Contains(rec.Body.String(), "reading on-premise response body failed"), is.True())
	})
}

// Test_Router_WithMockXSUAA shows the mock XSUAA next to HandlerCaller: the
// production auth middleware (ginpingo.JWT with a real btpingo.JWTValidator)
// validates a token the mock issued, in front of the handler.
func Test_Router_WithMockXSUAA(t *testing.T) {
	const clientID = "sb-demo!t1"
	xsuaa, err := btpingotest.NewXSUAA(btpingotest.XSUAAConfig{
		XSAppName:   "demo!t1",
		AppClientID: clientID,
		Clients: []btpingotest.XSUAAClient{
			{ClientID: clientID, Secret: "secret", Scopes: []string{"demo!t1.User"}},
		},
	})
	then.AssertThat(t, err, is.Nil())
	srv := httptest.NewServer(xsuaa)
	t.Cleanup(srv.Close)
	validator, err := btpingo.NewJWTValidator(t.Context(), xsuaa.Credentials(srv.URL))
	then.AssertThat(t, err, is.Nil())

	hits, gotAccept := 1, "" // start at 1 so the fake SAP answers 200 immediately (no 401 first)
	caller, err := btpingotest.NewHandlerCaller(sapDiscoveryServer(&hits, &gotAccept),
		btpingotest.WithDestinationName(testDestination))
	then.AssertThat(t, err, is.Nil())
	t.Cleanup(caller.Close)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(ginpingo.JWT(validator))
	adtdiscovery.Register(humagin.NewWithGroup(r, api, huma.DefaultConfig("test", "0.0.0")), caller, testDestination)

	noToken := httptest.NewRecorder()
	r.ServeHTTP(noToken, httptest.NewRequest(http.MethodGet, "/api/adt-discovery", nil))
	then.AssertThat(t, noToken.Code, is.EqualTo(http.StatusUnauthorized))

	token, err := xsuaa.MintToken(clientID)
	then.AssertThat(t, err, is.Nil())
	req := httptest.NewRequest(http.MethodGet, "/api/adt-discovery", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	withToken := httptest.NewRecorder()
	r.ServeHTTP(withToken, req)
	then.AssertThat(t, withToken.Code, is.EqualTo(http.StatusOK))
}

// Test_Handler_ErrorCarriesRequestID pins the reason for humapingo: the
// envelope carries the request ID that ginpingo.RequestID put on the
// context and on the X-Request-Id header, so a support ticket can quote
// it. huma's own constructors (huma.Error502BadGateway) would leave it
// empty.
func Test_Handler_ErrorCarriesRequestID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(ginpingo.RequestID())
	adtdiscovery.Register(humagin.NewWithGroup(r, r.Group(""), huma.DefaultConfig("test", "0.0.0")),
		&fakeCaller{err: errors.New("boom")}, testDestination)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/adt-discovery", nil))

	then.AssertThat(t, rec.Code, is.EqualTo(http.StatusBadGateway))
	then.AssertThat(t, rec.Header().Get("Content-Type"), is.EqualTo("application/json"))
	var env btpingo.ErrorEnvelope
	then.AssertThat(t, json.Unmarshal(rec.Body.Bytes(), &env), is.Nil())
	then.AssertThat(t, env.Error.RequestID, is.Not(is.EqualTo("")))
	then.AssertThat(t, env.Error.RequestID, is.EqualTo(rec.Header().Get(btpingo.RequestIDHeader)))
}

// Test_Handler_LogonBreakerAnswers503 drives the handler through the
// real logon breaker (btpingotest.HandlerCaller runs btpingo's own
// breaker code) against a fake SAP that rejects every logon. The first
// call reaches SAP and comes back as a 401 (a 502 to the client); from
// then on the breaker refuses calls without sending them, and the
// handler answers 503 sap_logon_rejected. SAP sees exactly one failed
// logon, which is the point: SAP locks the user after
// login/fails_to_user_lock of them.
func Test_Handler_LogonBreakerAnswers503(t *testing.T) {
	var hits atomic.Int32
	rejectAll := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("WWW-Authenticate", `Basic realm="SAP NetWeaver Application Server"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	caller, err := btpingotest.NewHandlerCaller(rejectAll,
		btpingotest.WithDestinationName(testDestination),
		btpingotest.WithLogonBreaker(btpingo.NewLogonBreaker()))
	then.AssertThat(t, err, is.Nil())
	t.Cleanup(caller.Close)
	r := newRouterFor(caller)

	first := httptest.NewRecorder()
	r.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/adt-discovery", nil))
	then.AssertThat(t, first.Code, is.EqualTo(http.StatusBadGateway))

	for range 3 {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/adt-discovery", nil))
		then.AssertThat(t, rec.Code, is.EqualTo(http.StatusServiceUnavailable))
		var env btpingo.ErrorEnvelope
		then.AssertThat(t, json.Unmarshal(rec.Body.Bytes(), &env), is.Nil())
		then.AssertThat(t, env.Error.Code, is.EqualTo(btpingo.CodeSAPLogonRejected))
	}
	then.AssertThat(t, hits.Load(), is.EqualTo(int32(1)))
}

// Test_Probe pins the readiness probe cmd/server wires into /readyz:
// same destination and path as the handler, nil only on a 2xx.
func Test_Probe(t *testing.T) {
	ok := func(status int) *http.Response {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}
	}
	t.Run("2xx is ready", func(t *testing.T) {
		fake := &fakeCaller{resp: ok(http.StatusOK)}
		then.AssertThat(t, adtdiscovery.Probe(fake, testDestination)(t.Context()), is.Nil())
		then.AssertThat(t, fake.gotDest, is.EqualTo(testDestination))
		then.AssertThat(t, fake.gotMethod, is.EqualTo(http.MethodGet))
		then.AssertThat(t, fake.gotPath, is.EqualTo("/sap/bc/adt/discovery"))
	})
	t.Run("non-2xx is not ready", func(t *testing.T) {
		fake := &fakeCaller{resp: ok(http.StatusUnauthorized)}
		then.AssertThat(t, adtdiscovery.Probe(fake, testDestination)(t.Context()), is.Not(is.Nil()))
	})
	t.Run("call error is not ready", func(t *testing.T) {
		fake := &fakeCaller{err: btpingo.ErrDestinationNotFound}
		err := adtdiscovery.Probe(fake, testDestination)(t.Context())
		then.AssertThat(t, errors.Is(err, btpingo.ErrDestinationNotFound), is.True())
	})
}

// Test_Handler_ClientGoneIsNot502 pins that a caller who hung up while
// the handler waited for SAP gets the 499 access-log status and no
// upstream-failure code, while a Canceled with a live caller stays a 502.
func Test_Handler_ClientGoneIsNot502(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := &fakeCaller{err: fmt.Errorf("dial: %w", context.Canceled)}
	r := newRouter(fake)

	cancel() // the client is gone before the handler's SAP call fails
	req := httptest.NewRequest(http.MethodGet, "/adt-discovery", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	then.AssertThat(t, w.Code, is.EqualTo(btpingo.StatusClientClosedRequest))

	// Same error, caller still connected: an upstream failure.
	live := httptest.NewRecorder()
	r.ServeHTTP(live, httptest.NewRequest(http.MethodGet, "/adt-discovery", nil))
	then.AssertThat(t, live.Code, is.EqualTo(http.StatusBadGateway))
}

// Test_Handler_TimeoutIs504 pins the SAP-is-slow answer: 504 with the
// template-local code upstream_timeout, distinct from 502.
func Test_Handler_TimeoutIs504(t *testing.T) {
	fake := &fakeCaller{err: fmt.Errorf("call: %w", context.DeadlineExceeded)}
	r := newRouter(fake)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/adt-discovery", nil))

	then.AssertThat(t, w.Code, is.EqualTo(http.StatusGatewayTimeout))
	var env btpingo.ErrorEnvelope
	then.AssertThat(t, json.Unmarshal(w.Body.Bytes(), &env), is.Nil())
	then.AssertThat(t, string(env.Error.Code), is.EqualTo("upstream_timeout"))
}
