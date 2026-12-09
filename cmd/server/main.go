// Command server is the HTTP entry point for the BTP MWE.
// It boots a Gin router with XSUAA JWT middleware and exposes one demo
// endpoint that proxies calls through the Cloud Connector to a named
// destination.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humagin"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	"github.com/hochfrequenz/btpingo"
	"github.com/hochfrequenz/btpingo/ginpingo"
	"github.com/hochfrequenz/btpingo/humapingo"

	callerctx "github.com/hochfrequenz/go-sap-btp-cf-template/internal/caller"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevelFromEnv()}))
	slog.SetDefault(logger)

	// Deployment configuration first, so a missing variable is reported
	// before anything else can fail, and every problem at once.
	cfg, err := LoadConfig(os.Getenv)
	if err != nil {
		logger.Error("invalid configuration; refusing to start", "err", err)
		os.Exit(1)
	}

	env, err := btpingo.LoadEnv()
	if err != nil {
		logger.Error("cloud foundry environment not available; refusing to start", "err", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	validator, err := btpingo.NewJWTValidator(ctx, env.XSUAA)
	if err != nil {
		logger.Error("xsuaa jwt validator init failed", "err", err)
		os.Exit(1)
	}

	// The logon breaker stops on-prem calls after SAP rejected the
	// destination user's logon, so a wrong or rotated password cannot
	// lock the SAP technical user (SAP locks it after
	// login/fails_to_user_lock failed logons, default 5, and only a
	// successful logon resets the count). It is for BasicAuthentication
	// destinations: with principal propagation a 401 is one end user's
	// problem and must not pause every caller, so drop it there. It
	// implies WithRetry401(false). Bounds and states: README §"Protect
	// the SAP technical user: the logon breaker".
	breaker := btpingo.NewLogonBreaker()

	svc, err := btpingo.NewService(env, serviceOptions(cfg, breaker)...)
	if err != nil {
		logger.Error("btp service init failed", "err", err)
		os.Exit(1)
	}

	// /readyz probes the whole on-prem chain through svc, so the probe
	// is counted and paused by the breaker like any other call. The
	// gate answers "not ready" without probing while the breaker
	// refuses calls: an anonymous caller hammering /readyz cannot add
	// failed logons. Probe results are cached (30 s) and shared.
	ready := newReadiness(svc, cfg.Destination, breaker)

	r := buildRouter(ginpingo.JWT(validator), cfg.RequiredScope, svc, svc, cfg.Destination, ready, logger)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := newHTTPServer(port, r)

	// Runtime server failures land on serverErr; signal shutdowns land
	// on ctx.Done(). Select over both so we have ONE exit path with one
	// log line — not two (goroutine-local + main) that could produce
	// different log shapes for the same class of event.
	serverErr := make(chan error, 1)
	go func() {
		logger.Info("server listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		logger.Error("server terminated unexpectedly", "err", err)
	case <-ctx.Done():
		logger.Info("shutdown signal received; draining")
	}
	// CF sends SIGTERM and waits ~10s before SIGKILL. Give handlers
	// most of that budget to drain in-flight work. Reached from both
	// the signal path AND the server-error path, so a crash and a
	// clean shutdown go through the same drain logic.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "err", err)
	}
}

// serviceOptions is the one place the *btpingo.Service is configured from
// the deployment configuration. The sap-client goes on every call to the
// destination, the CSRF fetch included (README §"Pin the SAP client").
// Unset: nothing is sent and the system's default client applies.
func serviceOptions(cfg Config, breaker *btpingo.LogonBreaker) []btpingo.ServiceOption {
	opts := []btpingo.ServiceOption{
		btpingo.WithUserAgent(buildUserAgent()),
		btpingo.WithLogonBreaker(breaker),
	}
	if cfg.SAPClient != "" {
		opts = append(opts, btpingo.WithSAPClient(cfg.Destination, cfg.SAPClient))
	}
	return opts
}

// logLevelFromEnv reads LOG_LEVEL and maps it to slog.Level. INFO by
// default; DEBUG in local dev via `LOG_LEVEL=debug go run ./cmd/server`.
// Deliberately the only knob — no YAML, no flags, no framework config.
// ERROR is supported for forks that want to suppress INFO in low-noise
// deployments, but WARN is intentionally NOT mapped: this template does
// not use that level (see README §"Logging — two levels, no warnings").
func logLevelFromEnv() slog.Level {
	raw := os.Getenv("LOG_LEVEL")
	switch strings.ToLower(raw) {
	case "":
		return slog.LevelInfo
	case "debug":
		return slog.LevelDebug
	case "info":
		return slog.LevelInfo
	case "error":
		return slog.LevelError
	default:
		// Unknown value (including "warn", which is intentionally not
		// mapped per README §"Logging"). Fall back to INFO and tell
		// the operator on stderr so a typo or a misremembered setting
		// does not silently pick a level the operator did not intend.
		fmt.Fprintf(os.Stderr,
			"LOG_LEVEL=%q ignored; use debug|info|error. See README §Logging.\n",
			raw)
		return slog.LevelInfo
	}
}

// newHTTPServer builds the *http.Server production wiring: the given
// *gin.Engine wrapped with btpingo.CompressHandler — response
// compression plus the Content-Length truncation/overflow guard that
// sits between compression and the handler (see btpingo's compress.go
// for that guard's design) — plus the four slow-client timeouts
// below. It is a function (not inlined in main) so
// cmd/server/server_test.go can exercise the exact production wiring —
// compression, the guard, and the timeout values — through one real
// *http.Server via httptest, rather than only through btpingo's own
// unit tests for CompressHandler.
//
// The four timeouts cover four distinct slow-client failure modes; any
// one missing leaves a goroutine leak vector against a backend that is
// directly internet-reachable on its .cfapps.* route (not only behind
// the approuter, which is optional — see README "Do you need the
// approuter?"):
//
//   - ReadHeaderTimeout (10s):  Slowloris on request headers.
//   - ReadTimeout       (60s):  Slow-body POSTs (client → server).
//   - WriteTimeout     (900s):  Bounds total handler runtime, since
//     Go starts WriteTimeout at header-read,
//     not at first write.
//   - IdleTimeout      (120s):  Keep-alive sockets parked indefinitely.
//
// WriteTimeout is sized for an on-prem SAP system that is usually
// slow under load. An ADT call routed through the Cloud Connector +
// CSRF handshake regularly takes minutes, and observed worst case is
// ~5 minutes per leg.
//
// 900s (15 minutes) is intentionally HIGHER than the 10-minute
// btpingo.DefaultOnPremiseTimeout. WriteTimeout is one budget covering
// the *whole* handler run (CSRF handshake leg + main on-prem POST +
// response write); the on-prem client timeout is a budget per call.
// Setting WriteTimeout = on-prem-timeout would let WriteTimeout race
// the on-prem timeout under CSRF — sometimes producing a clean
// upstream-unreachable envelope, sometimes a server-side timeout.
// 900s gives 5 minutes of headroom over a single full-budget on-prem
// call so the on-prem timeout reliably fires first and the client
// sees one stable failure mode. The 900s also lines up with most CF
// Gorouter request-timeout defaults, so values above this are moot
// without platform-side changes.
//
// WriteTimeout is the only inner cap; if it's reached, that means
// the handler genuinely stalled or made multiple consecutive
// long-running on-prem calls — both pathological enough that
// timing out is the right answer.
//
// ReadTimeout stays at 60s because it bounds *client → server* body
// transfer; the request bodies the template ships are small JSON, and
// 60s on a slow body upload is already deep into Slowloris territory.
//
// A handler that legitimately needs an even longer write window
// (large-file streaming, long-poll) should override per-request via
// http.NewResponseController(w).SetWriteDeadline(...) rather than
// raising this default — looser global timeouts re-open the
// slow-client surface for every other route.
func newHTTPServer(port string, r *gin.Engine) *http.Server {
	return &http.Server{
		Addr:              ":" + port,
		Handler:           btpingo.CompressHandler(r),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      900 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}

// newReadiness builds the /readyz handler: readinessProbe (demos.go) through
// caller, gated by breaker. A fork replaces the probe with the cheapest
// read-only GET of its own backend. A nil breaker disables the gate.
func newReadiness(caller btpingo.OnPremCaller, destination string, breaker *btpingo.LogonBreaker) *btpingo.Readiness {
	return btpingo.NewReadiness(readinessProbe(caller, destination),
		btpingo.WithReadinessGate(breaker.Gate))
}

// routeRegistrar mounts routes on the huma API and the /api group of a
// router. It is a seam for tests, which add test-local routes to exercise
// the middleware and defaults buildRouter installs, so those tests do not
// depend on the demo routes (apply-config deletes them in a fork).
type routeRegistrar func(hapi huma.API, api *gin.RouterGroup)

// buildRouter wires the Gin router from its abstract dependencies —
// NOT from *btpingo.Service directly. Handlers added here are testable
// with a one-method fake (see examples/*_test.go) and decoupled from
// any internal btp refactor.
//
// The set of routes below is the *constrained-proxy* pattern: every
// endpoint has a fixed method, the deployment's destination (SAP_DESTINATION), and a fixed
// SAP path baked in at the registration site. That is deliberate —
// strict typing at the Gin boundary requires a finite endpoint set.
// A transparent `api.Any("/sap/:destination/*path", …)` route is
// convenient but untyped by definition, and it turns the service
// into a tunnel that carries the destination's technical-user
// authority to any authenticated BTP caller. The template ships
// without such a route; forks that genuinely need one should wire
// `ginpingo.ProxyHandler(svc)` themselves, gated behind `ginpingo.RequireScope`.
//
// ready is the /readyz handler (btpingo.NewReadiness in main). It is a
// parameter rather than built here so router tests can pass a stub and
// never probe anything.
func buildRouter(authMW gin.HandlerFunc, requiredScope string, caller btpingo.OnPremCaller, mutator btpingo.OnPremMutator, destination string, ready http.Handler, logger *slog.Logger, extra ...routeRegistrar) *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	// The backend app is directly reachable on its .cfapps.* route, not
	// only via the (optional) approuter. Trusting every upstream for
	// X-Forwarded-For would let a direct caller forge c.ClientIP(). nil
	// trusts nobody; the logged IP is always the real TCP peer.
	_ = r.SetTrustedProxies(nil)
	// gin's defaults suit a browser app, not a JSON API:
	//
	//   - HandleMethodNotAllowed: without it a wrong verb on an existing
	//     path answers like an unknown path (404). With it, gin answers
	//     405 with an Allow header, through NoMethod below. NoMethod is
	//     engine-wide, so a wrong verb on /api/... answers 405 before
	//     authentication runs; that reveals only which verbs a path has.
	//   - RedirectTrailingSlash / RedirectFixedPath (the latter already
	//     off in gin.New(), set so it stays off): gin answers these
	//     redirects during route matching, before any middleware, so the
	//     redirect has no request_id, no Cache-Control and no access-log
	//     line, and its Location is rebuilt from the decoded path (a
	//     percent-encoded parameter can land on another resource). Off:
	//     "/api/adt-discovery/" is a JSON 404 like any other unknown path.
	r.HandleMethodNotAllowed = true
	r.RedirectTrailingSlash = false
	r.RedirectFixedPath = false
	// Middleware order matters. Outermost is recoverPanic — its deferred
	// recover() must wrap every other handler so a panic anywhere in the
	// chain lands in the typed btpingo.ErrorEnvelope path. RequestID next so
	// the access log and any AbortError envelope share the ID. MaxBodySize
	// sits before any handler that reads the body — an oversized payload
	// fails fast with a typed 413 rather than reaching the Gin binder
	// where it would buffer into the backend app's CF memory quota.
	// requestLog stays innermost so its deferred access-log line captures
	// the final response status; securityHeaders sits immediately before
	// it.
	r.Use(
		recoverPanic(),
		ginpingo.RequestID(),
		ginpingo.MaxBodySize(ginpingo.DefaultMaxBodyBytes),
		securityHeaders(),
		requestLog(logger),
	)

	// 404 and 405 carry the error envelope with request_id, like every
	// other error, instead of gin's text/plain "404 page not found".
	// Both run the global middleware above, so they get a request ID, the
	// security headers and an access-log line.
	r.NoRoute(func(c *gin.Context) {
		ginpingo.AbortError(c, http.StatusNotFound, btpingo.CodeNotFound, "no such route", nil)
	})
	r.NoMethod(func(c *gin.Context) {
		ginpingo.AbortError(c, http.StatusMethodNotAllowed, btpingo.CodeMethodNotAllowed,
			"method not allowed on this route; see the Allow header", nil)
	})

	// HEAD next to GET on every probe: uptime monitors often send HEAD,
	// and RFC 9110 expects a server to answer it wherever it answers GET.
	healthz := func(c *gin.Context) { c.String(http.StatusOK, "ok") }
	r.GET("/healthz", healthz)
	r.HEAD("/healthz", healthz)
	r.GET("/version", versionHandler())
	r.HEAD("/version", versionHandler())
	// /readyz checks the on-prem chain (Destination service, Cloud
	// Connector, SAP logon); /healthz checks only that the process
	// serves. Keep CF's health check on /healthz: one that depends on
	// SAP turns a Cloud Connector outage into app restarts. /readyz is
	// unauthenticated like the other two probes; its body is one of two
	// constants ({"status","upstream"}) with no error text or host, and
	// its results are cached, so an anonymous caller learns only
	// "reachable or not" and cannot cause more than one probe per TTL.
	r.GET("/readyz", gin.WrapH(ready))
	r.HEAD("/readyz", gin.WrapH(ready))

	api := r.Group("/api")
	// requireJSONBody comes AFTER authMW, not before: an unauthenticated or
	// invalidly-authenticated caller gets the usual 401 first rather than a
	// 415 that discloses the group's payload requirements before auth has
	// even run. It also keeps GET-only reads (e.g. the huma-generated docs
	// and spec routes registered below) untouched, since the middleware
	// exempts GET/HEAD/OPTIONS outright.
	//
	// callerContext sits right after authMW and copies the validated claims
	// into the request context, where huma handlers read them with
	// internal/caller. That is what lets every /api route be a huma route.
	api.Use(apiGuard(authMW, requiredScope)...)

	// Mount a huma.API on top of the same Gin group. huma generates a
	// real OpenAPI 3.1 spec from the handler signatures and serves it +
	// a docs page for free:
	//
	//   GET /api/openapi.json   — the spec (OpenAPI 3.1)
	//   GET /api/openapi.yaml   — same, YAML
	//   GET /api/docs           — Stoplight Elements rendered from the spec
	//   GET /api/schemas/*      — referenced schemas
	//
	// They sit under /api so the JWT middleware applies — the spec
	// describes a JWT-gated API; reading it requires the same auth.
	// Forks that want public docs can move the huma mount to the
	// engine root and drop validator from the operations directly,
	// but the typical case (HF-internal API) is happier with gated
	// docs.
	//
	// humapingo.Install makes every huma error, huma's own 422s
	// included, answer as btpingo.ErrorEnvelope with request_id, the
	// same shape ginpingo.AbortError writes for gin routes. It must run
	// before the first huma.Register (huma derives the published error
	// schema at registration) and is process-global and once-only
	// (sync.Once), so calling it here, before anything serves, is safe
	// and also gives the router tests the production error shape.
	humapingo.Install()
	hapi := humagin.NewWithGroup(r, api, openAPIConfig())

	// GET /api/me answers from the claims callerContext put on the request
	// context. A huma route like every /api route: it is in the OpenAPI
	// document (Test_EveryAPIRouteIsInTheOpenAPIDocument).
	huma.Register(hapi, huma.Operation{
		OperationID: "me",
		Method:      http.MethodGet,
		Path:        "/me",
		Summary:     "The validated claims of the caller's token",
		Tags:        []string{"auth"},
	}, func(ctx context.Context, _ *struct{}) (*meOutput, error) {
		out := &meOutput{}
		out.Body.Claims = callerctx.Claims(ctx)
		return out, nil
	})

	// The demo routes live in demos.go (apply-config replaces that file
	// unless run with --keep-demos); fork routes go there too.
	registerRoutes(hapi, api, caller, mutator, destination)
	for _, register := range extra {
		register(hapi, api)
	}

	return r
}

// apiGuard is the middleware chain of the /api group, in order: the JWT
// middleware, then (only when requiredScope is set) ginpingo.RequireScope,
// then callerContext, then requireJSONBody. The scope check sits right
// after authentication, before requireJSONBody (a caller without the scope
// must get 403, not a 415 that discloses the payload rule) and before every
// route:
// gin applies Use() only to routes registered after it, so a RequireScope
// appended later in buildRouter would compile, pass handler tests and
// enforce nothing. Test_buildRouter_ScopeGateCoversEveryAPIRoute pins the
// placement.
//
// A sibling group, r.Group("/api", ...), inherits NONE of this: build its
// chain from authChain (authentication plus the scope check) or apiGuard,
// never from authMW alone, so the scope check cannot be dropped silently.
func apiGuard(authMW gin.HandlerFunc, requiredScope string) []gin.HandlerFunc {
	return append(authChain(authMW, requiredScope), callerContext(), requireJSONBody())
}

// authChain is authentication, then (only when requiredScope is set) the
// scope check. A route that takes a non-JSON body on a sibling group uses
// it instead of apiGuard, which ends in requireJSONBody.
func authChain(authMW gin.HandlerFunc, requiredScope string) []gin.HandlerFunc {
	chain := []gin.HandlerFunc{authMW}
	if requiredScope != "" {
		chain = append(chain, ginpingo.RequireScope(requiredScope))
	}
	return chain
}

// meOutput is the body of GET /api/me.
type meOutput struct {
	Body struct {
		Claims map[string]any `json:"claims" doc:"the claims ginpingo.JWT validated (signature, audience, expiry)"`
	}
}

// callerContext copies the validated JWT claims from the gin context into
// the request context (internal/caller), so huma handlers, which only see a
// context.Context, can read who called. It must run after the JWT
// middleware; without claims (a stub auth in a test, a probe) it does
// nothing.
func callerContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		if v, ok := c.Get(ginpingo.ClaimsContextKey); ok {
			var claims map[string]any
			switch m := v.(type) {
			case jwt.MapClaims:
				claims = m
			case map[string]any:
				claims = m
			}
			if claims != nil {
				c.Request = c.Request.WithContext(callerctx.With(c.Request.Context(), claims))
			}
		}
		c.Next()
	}
}

func openAPIConfig() huma.Config {
	// The title is rewritten by apply-config from app.title / app.name.
	// The version is never a literal: it is the release tag injected via
	// -ldflags (the same value /version reports), so the published
	// document cannot go stale. A test fails if a literal comes back.
	cfg := huma.DefaultConfig("go-btp-mwe", openAPIVersion())
	// huma.DefaultConfig's CreateHooks add a SchemaLinkTransformer that
	// writes a "$schema" URL into every struct response body (error
	// bodies included) and a Link header. The URL is built from the
	// request's Host, or from X-Forwarded-Host / Forwarded when present,
	// so bodies differ per hostname and are partly caller-controlled.
	// The schemas stay published at /api/schemas/*. Side effect: the same
	// hook declared an optional "$schema" property on request bodies, so
	// a huma request body carrying "$schema" now gets a 422.
	cfg.CreateHooks = nil
	// huma.NewWithGroup mounts operations at their path relative to the
	// "api" group ("/adt-discovery", not "/api/adt-discovery"), and
	// without an explicit server the spec has no `servers` entry to say
	// otherwise. A generated client, or the docs page's "Try it" button,
	// would then call the un-prefixed path and 404. Declaring the
	// relative server URL "/api" fixes both.
	cfg.Servers = []*huma.Server{{URL: "/api"}}
	cfg.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearerAuth": {Type: "http", Scheme: "bearer", BearerFormat: "JWT"},
	}
	cfg.Security = []map[string][]string{{"bearerAuth": {}}}
	return cfg
}

// openAPIVersion is info.version of the OpenAPI document: the build's
// version (the release tag, injected via -ldflags into version) without
// the leading "v", or "dev" in a local build.
func openAPIVersion() string {
	return strings.TrimPrefix(version, "v")
}

// buildUserAgent derives a traceable User-Agent from the compiled binary's
// module path and version. Passing this through to btpingo.NewService means
// SAP-side access logs and oncall traces see "my-service/v1.2.3" rather
// than the template's literal name — exactly the move each fork should
// make. debug.ReadBuildInfo can fail for unusual build setups (test
// binaries, `go run`); the fallback keeps the service bootable.
func buildUserAgent() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		if p := info.Main.Path; p != "" && p != "command-line-arguments" {
			ver := info.Main.Version
			if ver == "" || ver == "(devel)" {
				ver = "dev"
			}
			return p + "/" + ver
		}
	}
	return btpingo.DefaultUserAgent
}

// recoverPanic replaces gin.Recovery() so panic responses honour the
// typed btpingo.ErrorEnvelope contract. Default gin.Recovery in ReleaseMode
// writes "Internal Server Error" as text/plain — a client that switches
// on `error.code` gets undefined behaviour for panics. This emits the
// same envelope shape every other error path uses.
//
// io.Discard suppresses Gin's built-in stack-to-stderr line: AbortError
// already does its own slog.ErrorContext with the request ID, and the
// panic value + stack are pushed into that line so the operator gets
// one structured record per panic instead of two — one plain-text from
// Gin and one structured from us.
//
// Note: by the time this fires, ginpingo.RequestID() has already run (it is
// installed inside this Recovery's deferred wrap) so the envelope and
// the operator log line share the same request_id. A panic *before*
// RequestID runs would surface with an empty request_id; that case is
// pre-request and acceptable.
func recoverPanic() gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, recovered any) {
		// Build an err that carries the panic value and the stack so
		// AbortError's slog line preserves both. The client never sees
		// it — userMsg below is what reaches the wire.
		err := fmt.Errorf("panic: %v\n%s", recovered, debug.Stack())
		ginpingo.AbortError(c, http.StatusInternalServerError, btpingo.CodeInternal,
			"internal error", err)
	})
}

// securityHeaders attaches a small, JSON-API-appropriate set of response
// headers on every response. The backend serves JSON (not HTML), so CSP
// and frame-ancestors policies are low-value and intentionally omitted —
// the headers below are the cheap wins that any public-facing service is
// expected to emit, regardless of whether browsers or other services are
// the consumer.
//
//   - Strict-Transport-Security: a year, includeSubDomains. The backend
//     is reachable on its .cfapps.* route directly, not just behind the
//     approuter (which is optional to begin with — see README "Do you
//     need the approuter?"), so every response that crosses the public
//     internet should pin TLS for future requests.
//   - X-Content-Type-Options: nosniff. Suppresses MIME-sniffing on
//     anything we serve, in case a buggy proxy ever rewrites a
//     Content-Type.
//   - Referrer-Policy: no-referrer. We never serve HTML, so a Referer
//     header originating from this service makes no sense; keep clients
//     from leaking their own URLs onward in case of an unintended
//     redirect.
//   - Cache-Control: no-store on /api/*. API responses are user-scoped
//     by definition (everything under /api is JWT-gated) — no browser,
//     intermediate proxy, or CDN should retain a copy that another
//     authenticated user might later receive. no-store is the strictest
//     variant: no-cache would still permit revalidation, no-store
//     forbids retention entirely. /healthz and any future static asset
//     on the root path are unaffected — they're not user-scoped.
func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		c.Next()
	}
}

// requestLog is a minimal structured access logger. gin.Logger() is fine
// in dev but emits plain text that doesn't play nicely with BTP's
// application logging service.
//
// Deliberate omissions:
//   - Query string is NOT logged. Downstream services that put an ID
//     or email in ?owner=… shouldn't have it land in the access log
//     as a side effect. If a route needs that context, it belongs in
//     the handler's slog line (audit trail), not in this generic one.
//   - JWT claims are NOT logged. This is the access log — one line per
//     request, no user identity. Handler-level slog.InfoContext with
//     the claim is the right place.
func requestLog(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		rid, _ := c.Get(ginpingo.RequestIDContextKey)
		ridStr, _ := rid.(string)
		logger.Info("http",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"duration_ms", time.Since(start).Milliseconds(),
			"client_ip", c.ClientIP(),
			"request_id", ridStr,
		)
	}
}
