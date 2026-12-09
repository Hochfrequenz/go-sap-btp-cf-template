# go-sap-btp-cf-template

Go starter template for building webservices on **SAP BTP Cloud Foundry** that talk to on-premise SAP systems.
Fork it, fill in one `config.yml`, `cf push` and you get a production-grade Go backend with **XSUAA authentication**, **Destination + Connectivity + Cloud Connector** wiring, and a **transparent CSRF handshake** on writes, all behind a single `svc.CallOnPremise(…)` call in your handler code.

### What's in the box

| Layer                | What you get                                                                                                                                                                                                                |
| -------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Runtime**          | [Gin](https://github.com/gin-gonic/gin) HTTP server with graceful shutdown and structured (`slog`) logging                                                                                                                  |
| **Authentication**   | XSUAA JWT validation (RS256 signature, audience, expiry) via JWKS — see [`btpingo`'s `auth.go`](https://github.com/hochfrequenz/btpingo/blob/v0.1.0/auth.go)                                                                |
| **SAP connectivity** | Three-leg dance (XSUAA → Destination service → Connectivity proxy → Cloud Connector) with pluggable `DestinationAuthenticator` (ships `NoAuthentication` + `BasicAuthentication`; Principal Propagation plugs in)           |
| **CSRF on writes**   | Automatic fetch → attach → retry; one `svc.CallOnPremiseMutating(…)` call                                                                                                                                                   |
| **Typed handlers**   | Two demo endpoints (`GET /api/adt-discovery`, `POST /api/adt-checkrun`) with request validation, typed responses, and one-method-fake tests                                                                                 |
| **Error envelope**   | `ginpingo.AbortError` (gin) and `humapingo.Error` (huma) + one stable JSON error shape with request IDs                                                                                                                     |
| **SAP logon safety** | Logon breaker that stops calls after SAP rejected the technical user's password, before SAP locks the user; `/readyz` probe of the whole on-prem chain                                                                      |
| **Compression**      | Responses gzip- or zstd-compressed per `Accept-Encoding` (zstd preferred when both are offered) via [`btpingo.CompressHandler`](https://github.com/hochfrequenz/btpingo/blob/v0.2.0/compress.go) at the `http.Server` level |
| **CI / CD**          | GitHub Actions pipeline: lint, test, template + product guards, `cf push` to Cloud Foundry                                                                                                                                  |
| **Fork tooling**     | `go run ./cmd/apply-config` rewrites module path, app name, CF coordinates, and destination names from `config.yml` — one command, whole tree                                                                               |

### Architecture at a glance

```mermaid
flowchart LR
    Browser([Browser]) --> AR[SAP Approuter<br/><small>JWT login</small>]
    AR -->|/api/*| Go[Go backend · Gin<br/><small>JWT validation · typed handlers</small>]
    Go -->|svc.CallOnPremise| DST[Destination Service]
    DST --> CC[Cloud Connector]
    CC -->|HTTPS + Basic Auth| SAP[On-premise SAP<br/><small>RFC / OData / ADT</small>]

    subgraph SAP BTP Cloud Foundry
        AR
        Go
        DST
    end

    style Go fill:#d1e7dd,stroke:#0f5132,stroke-width:2px,color:#0f5132
    style SAP fill:#fff3cd,stroke:#664d03,stroke-width:2px,color:#664d03
    style CC fill:#e9ecef,stroke:#6c757d,stroke-dasharray:5 5,color:#495057
```

The approuter (`AR`) ships and deploys by default, but it is not required — see
["Do you need the approuter?"](#do-you-need-the-approuter) below.

> 🪧 First time here?
>
> - Just forked and need to configure → [Using this repo as a template](#using-this-repo-as-a-template)
> - Building a new endpoint on an existing fork → [Adding your service](#adding-your-service--the-80--case)
> - Deploying for the first time → [Deployment](#deployment)
> - Curious how the three-leg dance works on the wire → [How it works under the hood](#how-it-works-under-the-hood)

## Table of contents

1. [Do you need the approuter?](#do-you-need-the-approuter)
2. [Repository layout](#repository-layout)
3. [Using this repo as a template](#using-this-repo-as-a-template)
4. [Adding your service — the 80 % case](#adding-your-service--the-80--case)
5. [Deployment](#deployment)
6. [Continuous deployment](#continuous-deployment)
7. [One binary, several SAP systems](#one-binary-several-sap-systems)
8. [Local development](#local-development)
9. [Extension points](#extension-points)
10. [What this MWE deliberately does _not_ do](#what-this-mwe-deliberately-does-not-do)
11. [How it works under the hood](#how-it-works-under-the-hood)
12. [References](#references)

## Do you need the approuter?

The template ships two CF apps: the Go backend (`((backend-host))`) and the approuter
(`((backend-host))-web`, `web/`). The approuter is on by default and there is no config switch to
turn it off — but nothing about the backend requires it, and a fork is free to drop it.

**What the approuter gives you**, if your consumers are browsers:

- The XSUAA OAuth auth-code login flow and a session cookie (`JSESSIONID`), so a signed-in browser
  user does not have to handle tokens itself.
- CSRF protection (`X-CSRF-Token`) for session-cookie requests — the approuter's per-route default.
  `web/xs-app.json` leaves it at that default on `/api/*` (see [JSON-only writes](#json-only-writes)).
  (The handshake in ["Calling SAP with a POST / CSRF"](#calling-sap-with-a-post--csrf) is the
  backend's _outbound_ call to SAP and is unrelated to this setting.)
- Forwarding of the resulting JWT to the Go backend as `Authorization: Bearer <jwt>`, via the
  `forwardAuthToken: true` destination in `manifest.yml`.

**Without it**, for an API-only fork whose consumers are machine clients:

- Callers get a `client_credentials` token from this app's XSUAA instance (a service key:
  `cf create-service-key <services.xsuaa> <key>`, then `cf service-key <services.xsuaa> <key>`) and call
  `https://((backend-host)).((domain))/api/...` with `Authorization: Bearer <token>`. The backend
  checks signature, audience and expiry (`btpingo`'s `auth.go`) the same way either way.
- btpingo accepts a token only if its `aud` contains **this app's own XSUAA client ID** (`sb-<xsappname>!t…`; `jwt.WithAudience(xsuaa.ClientID)` in [`auth.go`](https://github.com/hochfrequenz/btpingo/blob/v0.5.0/auth.go), v0.5.0). SAP's Java library also accepts the xsappname. A token issued to **another** XSUAA client that was granted this app's scope via `grant-as-authority-to-apps` is expected to carry `aud = ["sb-<consumer>", "<xsappname>!t…"]` (the consumer's client ID plus this app's scope namespace), not this app's client ID, so btpingo would reject it with 401. This has not been measured yet ([btpingo#27](https://github.com/Hochfrequenz/btpingo/issues/27), [#30](https://github.com/Hochfrequenz/btpingo/issues/30)). Until it is confirmed or fixed, have such callers fetch the token with a service key of this app's own XSUAA instance.
- Such a token carries no user: `user_name`/`email` claims are absent, Principal Propagation has no
  user JWT to forward, and `/api/docs` can no longer be opened in a browser.
- Writes that carry a body must still be JSON (`application/json` or `application/*+json`; see [JSON-only writes](#json-only-writes)).

**To remove it:**

1. `manifest.yml`: delete the `((backend-host))-web` app block (it carries the `GoBackend`
   destination).
2. Delete `web/`.
3. `.github/workflows/deploy.yml`: delete the approuter `cf push` step; in the smoke-test step set
   `base="https://${BACKEND_HOST}.${DOMAIN}"`.
4. `cmd/apply-config/rewriters.go`: delete the `web/package.json` entry in `singleFileRewriters`
   and the then-unused `transformPackageJson` (golangci-lint's `unused` fails otherwise);
   delete `Test_transformPackageJson_RewritesTopLevelNameOnly` in `rewriters_test.go`.
5. Skip §5a; leave `xs-security.json`'s `redirect-uris` as `[]` (a product-guards check requires
   it).
6. Already deployed with the approuter? Also remove it from the space: `cf delete <approuter-app> -r`
   (`-r` deletes its route), and clear the redirect URI that §5a registered in XSUAA by pushing the
   unchanged file: `cf update-service <services.xsuaa> -c xs-security.json`.

**Not an isolation boundary as shipped.** The backend app has its own public `cfapps` route (no
`routes:`/`no-route`/`apps.internal` restriction in `manifest.yml`), and the approuter reaches it
over that same public URL via the `GoBackend` destination — so the backend is reachable directly
regardless of whether the approuter is kept. Making the approuter the only way in would need
`apps.internal` routing, which this template does not set up.

**Cost of keeping it:** one more CF app, one more route (see the route-quota check under
["Pre-flight gotchas"](#pre-flight-gotchas)), plus the approuter app's own `memory:` quota from
`manifest.yml`. The interactive OpenAPI docs at `/api/docs` are JWT-gated either way, approuter or
not.

## Repository layout

```
cmd/server/main.go          Gin entry point; graceful shutdown; structured logs
web/                        SAP approuter — on by default, optional (web/README.md)
  package.json              pulls @sap/approuter
  xs-app.json               routes /api/* to the Go backend destination
manifest.yml                two CF apps + service bindings (uses manifest vars)
xs-security.json            XSUAA app config
Procfile, .cfignore
vars.example.yml            template for cf push --vars-file vars.yml
```

The BTP plumbing (XSUAA validation, Destination/Connectivity/Cloud Connector calls, the
typed error envelope, CSRF handshake) used to live in `internal/btp/` here; since the
`github.com/hochfrequenz/btpingo` extraction it is an external dependency (`go.mod`), split into
the framework-neutral `btpingo` package and its Gin adapters in `btpingo/ginpingo`. The
library-intent surface is documented at [pkg.go.dev/github.com/hochfrequenz/btpingo](https://pkg.go.dev/github.com/hochfrequenz/btpingo)
(`doc.go`) and [.../ginpingo](https://pkg.go.dev/github.com/hochfrequenz/btpingo/ginpingo).

## Using this repo as a template

All per-deployment string values (app name, Go module path, CF subaccount coordinates, service instance names, **OpenAPI title**) live in a single [`config.yml`](config.yml) at the repo root.
`cmd/apply-config` is a small Go tool that reads that file, type-checks every field, and rewrites the rest of the tree from it - `go.mod`, every Go import, `manifest.yml`, `xs-security.json`, `vars.example.yml`, `web/package.json`, `.github/workflows/deploy.yml`, the `DEFAULT_APP` literal in `scripts/smoke-btp.py`, the `huma.DefaultConfig(...)` title in `cmd/server/main.go`.

> **Using AI assistance to navigate this template?** Start with [`CLAUDE.md`](CLAUDE.md) at the repo root - rules + pointers an AI assistant reads on every prompt to stay on-rails (handler placement, forbidden patterns, where things live). The README stays the human-facing reference; `CLAUDE.md` is its AI-facing companion.

Recommended flow after forking:

```sh
gh repo create my-org/my-app --template Hochfrequenz/go-sap-btp-cf-template
cd my-app
$EDITOR config.yml                            # adjust app.name, app.module, cf.* etc.

go run ./cmd/apply-config --dry-run           # preview every planned change
go run ./cmd/apply-config                     # apply to the tree
go test ./...                                 # sanity check
git add -A && git commit -m "chore: configure fork"
```

### The demo routes: dropped by default, `--keep-demos` keeps them

The template mounts two demo routes (`GET /api/adt-discovery`, `POST /api/adt-checkrun`) and probes `/readyz` through the first. Nearly every real service removes them first, so **a run of `apply-config` in a fork drops them**, all in one step:

- `examples/adtdiscovery` and `examples/adtcheckrun` are deleted (`examples/invoicesync` is never mounted and stays as a crib-sheet);
- `cmd/server/demos.go`, the one file that registers the routes and defines the readiness probe, becomes an empty `registerRoutes` plus a probe of SAP's standard `/sap/bc/ping` (reasoned from SAP's documentation, not measured: replace it with the cheapest read-only GET of your own backend, see [Readiness](#readiness-readyz));
- `cmd/server/demos_test.go` loses the two allow-list entries, and `cmd/server/demo_*_test.go`, the tests that need a demo route behind them, are deleted. The generic router tests (JSON 404/405, no redirects, HEAD on probes, auth gating, the JSON-body rule, the published error schema) stay: they run against test-local routes in `cmd/server/testroutes_test.go`, mounted through `buildRouter`'s test seam. What goes with the demos is the demo handlers' own tests, including the client-gone and timeout tests through the router.

The rest of this README, `CLAUDE.md` and `docs/` keep pointing at the demo handlers as examples (`examples/adtdiscovery/handler.go` and so on); in a fork after this step those paths are gone, so read them as references into the upstream template.

`--dry-run` lists every file it would delete or replace, `--check` exits 1 while the tree still differs, and a second run changes nothing. `smoke-btp.py --with-sap` and the post-deploy `/readyz` check work with or without the demos. A rerun leaves a stubbed `demos.go` or `demos_test.go` alone once you have put your own content into it. To keep the demos, for example to explore the template, pass `--keep-demos` on every run. The template repository itself keeps its demos: only a fork's run drops them, so run it here with `--keep-demos`. CI runs both variants against a scratch copy (`template-guards.yml`).

### Not rewritten - manual fork chores

The documentation was written using the Hochfrequenz subscription on SAP BTP.
You'll find the Hochfrequenz company and account name a few times in the docs.

`apply-config` does not touch company-specific values that are upstream attribution, per-fork ownership, or Hochfreqenz-flavoured prose - those are intentional and a fork-author should review (and likely replace) them deliberately.
The list below is what survives `apply-config` on a freshly-forked tree, with the `rg` command to locate each:

| Item                                     | Where                               | How to find                                              | Why not rewritten                                                                                                                                                                                                                                                                                                                                                                       |
| ---------------------------------------- | ----------------------------------- | -------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| README prose                             | `README.md`                         | reading                                                  | HF-flavoured by intent; documents the running deploy. Strip or replace as your fork sees fit.                                                                                                                                                                                                                                                                                           |
| Walkthrough                              | `docs/btp-deploy-walkthrough.de.md` | reading                                                  | German + chronological deploy diary; Hochfrequenz-specific by design.                                                                                                                                                                                                                                                                                                                   |
| `LICENSE` copyright line                 | `LICENSE`                           | `rg Hochfrequenz LICENSE`                                | Upstream attribution; usually keep + add your own copyright above.                                                                                                                                                                                                                                                                                                                      |
| `SAP_DESTINATION` in the deploy workflow | `.github/workflows/deploy.yml`      | `rg '^  SAP_DESTINATION: ' .github/workflows/deploy.yml` | Runtime configuration, not a rewritten literal: the workflow's `env:` block carries the repo's own destination (`HF_S4`) and an empty `SAP_CLIENT`. Set both for your landscape; the deploy fails before `cf auth` on an empty destination or a malformed client.                                                                                                                       |
| XSUAA instance name and xsappname        | `config.yml`, `xs-security.json`    | `rg '^  xsuaa: ' config.yml`                             | Per-fork choice. Pick your own `services.xsuaa` (or blank it); the template's `go-xsuaa` belongs to its own deployment. An existing instance keeps the `xsappname` it was created with (reported downstream, not re-measured), so after `apply-config` renames `xsappname` create a NEW XSUAA instance. Whether `cf update-service` can change an instance's `xsappname` is unverified. |

`.github/workflows/template-guards.yml` runs each documented `rg` pattern against the upstream tree on every PR - if a row's pattern stops matching anything on this repo, the gate fails. That surfaces bit-rot (item removed without doc update) before the list quietly goes stale; forks that strip an item legitimately can drop the row from the table or relax the gate.

CI guards come in two files. `template-guards.yml` holds the fork-time checks: the `apply-config` smoke run, the module-path and `./cmd/server` gates, and this table. `product-guards.yml` holds the checks that protect the running service: `GOMEMLIMIT`, no WARN logging, no `*btpingo.Service` in handlers, no hand-rolled error bodies or `err.Error()` in responses, every `manifest.yml` variable present in `vars.example.yml` and `deploy.yml`, one golangci-lint version, empty `redirect-uris`, and `CLAUDE.md`. A fork that deletes `cmd/apply-config` once it is configured deletes only `template-guards.yml`; keep `product-guards.yml`.

## Adding your service: the 80% case

Building a new value-adding service on top of on-prem SAP is **two anchors**:

1. an ABAP endpoint on the SAP side
2. and a Gin handler on the Go side.

The BTP plumbing between them (XSUAA login, Destination lookup, Cloud Connector tunnel, Basic Auth forwarding) is already wired up and you do not need to touch it.

```mermaid
flowchart LR
    User([BTP user]) --> AR[Approuter]
    AR --> Go["<b>Anchor 2: Go</b><br/>your Gin handler in<br/><code>cmd/server/main.go</code>"]
    Go -->|svc.CallOnPremise| BTP["BTP plumbing<br/><i>already wired</i><br/>XSUAA · Destination · CC"]
    BTP -->|HTTPS + Basic Auth| SAP["<b>Anchor 1: SAP</b><br/>your ABAP endpoint<br/><code>/sap/bc/rest/zmy_service</code>"]

    style Go fill:#d1e7dd,stroke:#0f5132,stroke-width:2px,color:#0f5132
    style SAP fill:#fff3cd,stroke:#664d03,stroke-width:2px,color:#664d03
    style BTP fill:#e9ecef,stroke:#6c757d,stroke-dasharray:5 5,color:#495057
```

Green and yellow boxes are where you work; the dashed grey box is plumbing that comes with the template.
This diagram assumes the approuter is kept (browser user); an API-only fork calls the Go backend
directly with a bearer token instead — see ["Do you need the approuter?"](#do-you-need-the-approuter).

---

### Anchor 1: in the SAP system: the ABAP endpoint

Your ABAP developer (or you, with a pair of hands on SE80 / ADT) builds the endpoint.
Anything reachable by an ICF service node works.

| ABAP framework | URL prefix                | Good for                                          |
| -------------- | ------------------------- | ------------------------------------------------- |
| RESTful BSP    | `/sap/bc/rest/...`        | quick custom JSON/XML endpoints                   |
| ADT            | `/sap/bc/adt/...`         | metadata, source, and development-tool operations |
| RAP service    | `/sap/opu/odata4/sap/...` | new-style OData with transactional behaviour      |
| Legacy SOAP    | `/sap/bc/soap/...`        | existing SOAP web services                        |

Three things to pin down in SAP terms before you write Go code:

| What                      | Example                                     | Where it's used                                   |
| ------------------------- | ------------------------------------------- | ------------------------------------------------- |
| URL path                  | `/sap/bc/rest/zmy_invoice_sync`             | goes into `svc.CallOnPremise`'s `path` arg        |
| Authentication            | Basic Auth (default)                        | stored on the BTP Destination, not in the Go code |
| SAP authorization objects | `S_DEVELOP`, `S_ICF`, domain-specific roles | granted to the technical user, not the BTP user   |

> **One-time cockpit chore** (covered in section 5c of "Post-deploy manual steps" below): create a **Destination** in the BTP subaccount pointing at that SAP system's virtual host on the Cloud Connector, with the technical user's credentials. From then on, every Go handler reaches the SAP side through that Destination by name.

---

### Anchor 2: in this repo: the handler

A handler is four mechanical steps:

1. **Register the route** in `cmd/server/main.go`'s `buildRouter`. Anything on the `api` group is already behind XSUAA JWT validation.
2. **(optional) Read the authenticated user** from the request context: `callerContext` in `cmd/server` copies the validated JWT claims there, and `caller.UserName(ctx)` / `caller.Claims(ctx)` (package `internal/caller`) read them in a huma handler.
3. **Call on-prem** via `svc.CallOnPremise` — one function call runs the whole three-leg dance.
4. **Shape the response** back to the caller (stream, transform, wrap, whatever your product wants).

#### Step 1: register the route.

**Every `/api` route is a huma route**, so the OpenAPI document at `/api/openapi.json` is complete by construction and generated clients see every field. Register yours in `registerRoutes` (`cmd/server/demos.go`):

```go
adtcheckrun.Register(hapi, mutator, destination) // POST /api/adt-checkrun: typed JSON in and out, claims through the context
```

A gin handler is the justified exception, for a response huma cannot model (for example a stream, or `invoicesync` below, which relays SAP's bytes verbatim). Register it on the `api` group and add it **with its reason** to `ginOnlyAPIRoutes` in `cmd/server/openapi_coverage_test.go`; `Test_EveryAPIRouteIsInTheOpenAPIDocument` fails for any `/api` route that is neither a huma operation nor listed there. Note that huma names a schema after its Go type, so two huma handler packages must not both export a type with the same name, `Request` and `Response` being the likeliest (huma panics at registration on the duplicate); give yours distinct names, as `adtcheckrun.CheckRunRequest` / `CheckRunResponse` and `adtdiscovery.DiscoveryResponse` do.

Writes on api already go through requireJSONBody (see [JSON-only writes](#json-only-writes)), so a write handler's body is declared as JSON; it still needs the binding/validation below.

#### Steps 2–4: the handler.

The default huma handler is [**`examples/adtcheckrun/handler.go`**](examples/adtcheckrun/handler.go) (typed request with schema tags, claims from the context, errors through `humapingo.Error`). The sketch below is the **gin exception**: [**`examples/invoicesync/handler.go`**](examples/invoicesync/handler.go) - read that file for the complete pattern (request type with validation tags, `svc.CallOnPremise` call, response streaming).

Here's a mental model-size sketch of what the file contains:

```go
type Request struct {
    CompanyCode string    `json:"company_code" binding:"required,len=4,uppercase"`
    AmountCents int64     `json:"amount_cents" binding:"required,min=1"`
    // ... more fields with validation tags
}

func Handler(svc btpingo.OnPremCaller, destination string) gin.HandlerFunc { // destination: SAP_DESTINATION
    return func(c *gin.Context) {
        var req Request
        if err := c.ShouldBindJSON(&req); err != nil {            // step 2: validate
            ginpingo.AbortError(c, http.StatusBadRequest, btpingo.CodeInvalidRequest,
                err.Error(), nil)                                  //   validator messages are safe to surface
            return
        }
        claims := c.MustGet(ginpingo.ClaimsContextKey).(jwt.MapClaims) // step 3: know the caller
        _ = claims["user_name"]

        body, _ := json.Marshal(toABAPPayload(req))
        resp, err := svc.CallOnPremise(                            // step 4: one call, full chain
            c.Request.Context(), destination, http.MethodPost,
            "/sap/bc/rest/zmy_invoice_sync",
            http.Header{"Content-Type": {"application/json"}},
            bytes.NewReader(body),
        )
        if err != nil {
            ginpingo.AbortError(c, http.StatusBadGateway, btpingo.CodeUpstreamUnreachable,
                "on-premise call failed", err)                     //   err goes to the log, not the response body
            return
        }
        defer resp.Body.Close()

        c.DataFromReader(resp.StatusCode, resp.ContentLength,      // step 5: shape response
            resp.Header.Get("Content-Type"), resp.Body, nil)
    }
}
```

The template does **not** ship a transparent-proxy route by default - strict typing at the Gin boundary needs a fixed endpoint set, and the security story is much better when every path is explicit.
If a fork genuinely wants a catch-all pass-through, `ginpingo.ProxyHandler(svc)` (taking `*btpingo.Service`) still exists; wire it yourself, gate it with `ginpingo.RequireScope("...User")`, and be deliberate about which users can reach it.
On the api group, requireJSONBody rejects non-JSON writes; register such a route on a sibling group (see [JSON-only writes](#json-only-writes)).
**For anything that writes state on the SAP side, read the next sub-section first** - validation-before-SAP is how you keep on-prem Short Dumps out of your life.

Unit-test the handler with a one-method fake of `btpingo.OnPremCaller` / `btpingo.OnPremMutator` in its own `handler_test.go` (pattern: [`examples/invoicesync/handler_test.go`](examples/invoicesync/handler_test.go)). When the handler's behaviour depends on what the real `Service` does (CSRF handshake, the one 401 retry, the response size limit, the same-origin redirect policy), use `btpingotest.HandlerCaller` instead: it serves a fake SAP (an `http.Handler`) over loopback and shares those code paths, no SAP needed (see `Test_Handler_ViaHandlerCaller` in [`examples/adtdiscovery/handler_test.go`](examples/adtdiscovery/handler_test.go)). `btpingotest.NewXSUAA` is a mock XSUAA that issues tokens the real `ginpingo.JWT` validates, for router-level tests (`Test_Router_WithMockXSUAA` in the same file). Both are test-only; never import `btpingotest` from production code.

---

### Validate and sanitise at the Gin layer, not in SAP

This section shows gin's `binding:` tags. huma handlers use different tags; see [the table below](#gin-and-huma-validate-with-different-tags) before you copy a tag.

Sanitising a bad payload in ABAP is painful - data-type shaping is verbose, exception handling is heavy, and you cannot easily test an error path without a full transport-request round-trip.
The same sanitising in Go is a struct tag and one line. Put the discipline as far to the left as possible.

> [!TIP]
> **Rule of thumb.** Every byte that reaches `svc.CallOnPremise` has already passed type checks, required-field checks, format and range checks, and enum-value checks in the Gin handler.
> If a request can fail validation, it fails here — with a `400` and a clear message - not on the SAP side with a Short Dump.
> Make use of [Gins integrated validation with validator tags](https://gin-gonic.com/en/docs/binding/binding-and-validation/) on the model structs.

The request type in [`examples/invoicesync/handler.go`](examples/invoicesync/handler.go) is what a validated body looks like in practice; struct tags do the heavy lifting:

```go
type Request struct {
    CompanyCode string    `json:"company_code" binding:"required,len=4,uppercase"`
    PostingDate time.Time `json:"posting_date" binding:"required"`
    AmountCents int64     `json:"amount_cents" binding:"required,min=1"`
    Currency    string    `json:"currency"     binding:"required,oneof=EUR USD GBP"`
    Reference   string    `json:"reference"    binding:"max=16"`
}
```

Gin's binding uses [`go-playground/validator`](https://github.com/go-playground/validator); the tag vocabulary covers required / length / regex / enum / cross-field rules (`required_with`, `gtfield`, etc.).
For shape-checks beyond the tag language, add a `Validate()` method on the request type and call it right after `ShouldBindJSON`.

#### gin and huma validate with different tags

**The above is the gin path only.** The two frameworks validate with different tags, and they are not interchangeable:

| Router   | Tags                                                                                                                         | Answers |
| -------- | ---------------------------------------------------------------------------------------------------------------------------- | ------- |
| **gin**  | `binding:"required,len=3,oneof=EUR USD GBP"` (go-playground/validator, via `c.ShouldBindJSON`)                               | 400     |
| **huma** | `required:"true"`, `enum:"EUR,USD,GBP"`, `pattern:"^[A-Z]{3}$"`, `minLength`, `maxLength`, `minimum`, `maximum`, `format`, … | 422     |

huma never calls go-playground/validator, so a `binding:` or `validate:` tag on a huma input struct is silently inert. Prefer a huma tag over a hand-written check in the handler: the tag lands in the published OpenAPI document, so the rule a generated client sees and the rule the server enforces cannot drift apart.

**An OpenAPI `pattern` is an ECMA-262 regular expression**, while huma checks it on the server with Go's `regexp`. Anchor with `^…$`, never `\A…\z`: Go accepts `\A` and `\z`, so every Go test passes, but in a generated JavaScript client they are the letters `A` and `z` (the pattern is unanchored there), and Python's `jsonschema` refuses to load the schema. Stay within the syntax both dialects share.

**Test the rule, not the tag.** Assert that a near-miss input (one character too long, a lowercase letter, a trailing newline) is rejected with 400/422 **and** that the fake `OnPremCaller` received no call. A test that compares the tag string passes for an inert `binding:` tag on a huma struct.

> [!TIP]
> **Do not fool around with raw byte slices.**
> The raw-forward pattern - reading `c.Request.Body` and piping it straight into `svc.CallOnPremise` - is what `ginpingo.ProxyHandler` does and why the template does not wire that route by default (see previous sub-section).
> For every endpoint you write: unmarshal into a typed struct (huma does it from its schema tags; a gin exception uses the [model binding which Gin provides you](https://gin-gonic.com/en/docs/binding/binding-and-validation/)), validate via struct tags (or an explicit `Validate()`), marshal the ABAP-side shape yourself, and - if SAP returns XML - parse it back into Go structs and emit JSON, the way `examples/adtcheckrun/` and `examples/adtdiscovery/` do. `[]byte` and `json.RawMessage` that travel to `svc.CallOnPremise` unchecked are how SAP ends up with Short Dumps and how you end up debugging across three layers at 23:00.

Two things to apply the same discipline to, that are easy to forget:

- **Query and path parameters.** `c.ShouldBindQuery(&req)` and `c.ShouldBindUri(&req)` take the same struct-tag rules. Do not read raw `c.Query("amount")` and pass it on.
- **`interface{}` or `json.RawMessage` in a payload.** If the shape genuinely varies, wrap with a typed envelope that selects the variant, validate the envelope, then parse the raw field once the variant is known. An `interface{}` that travels to `svc.CallOnPremise` is a gift to SAP's Short-Dump generator.

#### Body-size cap

`cmd/server/main.go` installs `ginpingo.MaxBodySize(ginpingo.DefaultMaxBodyBytes)` (1 MiB) globally.
Any request whose `Content-Length` announces more, or that streams more under chunked / lying-Content-Length, is rejected with a typed `413` envelope (`code: "request_too_large"`) before reaching the Gin binder.
The cap protects the backend app's `memory:` quota in `manifest.yml` from a single oversized POST.

Relatedly, the backend app's `GOMEMLIMIT` in `manifest.yml` is kept at roughly 80% of the backend's `memory:` quota so the Go runtime feels the container's memory pressure instead of relying solely on the kernel's OOM killer. **If your fork raises `memory:` for a data-heavy API, raise `GOMEMLIMIT` together with it**, at roughly the same ~80% ratio — `.github/workflows/product-guards.yml` fails the build if `GOMEMLIMIT` is missing, malformed, `off`, below 16MiB, or not below `memory:`.

For a route that legitimately needs more (large-file import, batch upload), install a per-route override before the handler:

```go
api.POST("/large-import",
    ginpingo.MaxBodySize(50<<20), // 50 MiB just for this route
    importHandler)
```

The per-route middleware stacks before the handler.
If the global cap is in force, it still rejects on the fast path because it ran first — so a per-route override is meaningful only when its limit is **smaller** than the global.
To genuinely lift the cap on one route, structure that route under its own router group that does **not** include the global `MaxBodySize`, or raise the global value to the highest legitimate body any route in the app needs.

#### JSON-only writes

`cmd/server/main.go`'s `requireJSONBody` middleware sits on the `api` group, after `authMW`. A `POST`, and any `PUT`/`PATCH`/`DELETE` that carries a body, is rejected with a typed `415` (`code: "invalid_request"`) unless its media type is `application/json` or `application/*+json`; parameters such as `charset` are ignored, and a missing `Content-Type` is rejected. `GET`/`HEAD`/`OPTIONS` and bodyless `PUT`/`PATCH`/`DELETE` pass through. A route that must accept another format (for example a fork's `ginpingo.ProxyHandler` forwarding XML) goes on a sibling group without the middleware: `raw := r.Group("/api", authChain(authMW, requiredScope)...)`. A sibling group inherits **nothing** from the `api` group, so build its chain from `authChain` (authentication plus the scope check, [below](#guard-routes-with-scopes-and-correlate-logs-with-a-request-id)), never from `authMW` alone: with `XSUAA_REQUIRED_SCOPE` set, a route on `r.Group("/api", authMW)` would be reachable without the scope. On the approuter side (see ["Do you need the approuter?"](#do-you-need-the-approuter)), `web/xs-app.json`'s `^/api/(.*)$` route leaves CSRF protection at its default (on): a browser session writing through the approuter first fetches a token with `GET /api/me` and `X-CSRF-Token: Fetch`, then sends it as `X-CSRF-Token`. Requests carrying `x-approuter-authorization`, and callers of the backend's own route, are not subject to that check.

#### Router defaults: JSON 404/405, no redirects, HEAD on probes

`buildRouter` sets four gin router options explicitly, because gin's behaviour suits a browser app, not a JSON API:

- **`HandleMethodNotAllowed = true`**: a wrong verb on an existing path answers **405** with an `Allow` header, not a 404. `NoMethod` is engine-wide, so a wrong verb on `/api/...` answers 405 before authentication; that reveals only which verbs a path has.
- **`NoRoute` / `NoMethod` go through `ginpingo.AbortError`**: 404 `not_found` and 405 `method_not_allowed` carry the error envelope with `request_id`, the security headers and an access-log line, instead of gin's `text/plain` "404 page not found".
- **`RedirectTrailingSlash = false`, `RedirectFixedPath = false`** (the second is already off in `gin.New()`; it is set so it stays off): gin answers those redirects during route matching, before any middleware, so they carry no `request_id`, no `Cache-Control` and no access-log line, and the `Location` is rebuilt from the _decoded_ path (a percent-encoded parameter can land on another resource). `GET /api/adt-discovery/` is a JSON 404 now. For a fork that already has clients, this changes the status for an existing input; say so in the release notes.
- **`HEAD`** next to `GET` on `/healthz`, `/version` and `/readyz`: uptime monitors often send `HEAD`, and RFC 9110 expects it wherever `GET` works.

#### Path parameters that contain `/` (SAP namespaces)

gin matches routes on the decoded `URL.Path`, so a parameter such as a namespaced SAP name (`/NS/TABLE`, sent as `%2FNS%2FTABLE`) splits into segments and answers 404.
The template ships no such route. If your fork needs one, the recipe is:

1. `r.UseRawPath = true` and `r.UnescapePathValues = false`, so gin matches on the escaped path and hands parameters over still escaped.
2. **One** decode, in one engine-level middleware (or one helper every handler calls). Decoding twice re-admits double-encoded input (`%252F` → `%2F` → `/`).
3. Refuse every escape except the one you need (here `%2F`, upper or lower case) with a 400 or 404. Otherwise one value gets several spellings: `KNA%31` and `%4BNA1` both decode to `KNA1`; a downstream service's router test caught both arriving at its fake SAP as `KNA1`. One value, one spelling.
4. Test it on the router, asserting on what reaches the fake `OnPremCaller`, not on the handler alone.

#### A `:` inside a path segment is a gin wildcard

humagin rewrites huma's `{param}` to gin's `:param` by text. A Google-AIP-style path such as `/tables/{table}/rows:query` becomes the literal `rows` plus a parameter named `query`, so `…/rowsZZZ` routes to that operation as well. Comparing the OpenAPI paths with gin's route table cannot detect this, because both went through the same rewrite.
Avoid `:verb` paths (`/tables/{table}/query-rows` works). If you must have one, add a check that rejects every near-miss of the literal **before** any path decoding (otherwise `%3Aquery` becomes an alias), and note that two siblings with the same prefix (`rows:query` and `rows:count`) collide in gin at startup. gin v1.12 also accepts an escaped colon (`\:`) in a route; whether that works through humagin without putting the backslash into the published path has not been tested.

---

### Return errors with a stable envelope

Raw `c.JSON(..., gin.H{"error": err.Error()})` is tempting and probably wrong because it leaks jwt/keyfunc internals, SAP response bodies, and stack-flavoured Go error text into the response the client reads.
The template ships one helper (`ginpingo.AbortError`) and one envelope shape, and every handler in the repo uses them:

```go
ginpingo.AbortError(c, http.StatusBadGateway, btpingo.CodeUpstreamUnreachable,
    "on-premise call failed", err)
// Response body is always:
// { "error": { "code": "upstream_unreachable", "message": "on-premise call failed", "request_id": "…" } }
```

The split: the **user-facing message** is what the client sees.
Keep it stable and generic, clients switch on `code`, not on `message`.
The **underlying `err`** goes to `slog.ErrorContext` server-side with the status, code, and request ID so an operator can grep by request ID and see the real cause.

> **Two helpers turn the user-facing message into something diagnostic without leaking err details.**
> Use them instead of a hand-written constant string when calling `svc.CallOnPremise` / `svc.CallOnPremiseMutating`:
>
> - **err path** — `kind, detail := btpingo.ClassifyOnPremError(err)` returns a typed `OnPremFailureKind` (`destination_not_found`, `response_too_large`, `timeout`, `canceled`, `transport_error`, `sap_client_conflict`, `logon_rejected`) plus a stable, client-safe detail string. `btpingo.RecommendedStatus(kind)` returns the HTTP status btpingo recommends for each kind; the examples answer `logon_rejected` with 503 `sap_logon_rejected` and everything else with 502. Pass `detail` as the user message; log `kind` server-side so operators can filter / aggregate. See `examples/adtdiscovery/handler.go` for the canonical pattern.
> - **non-2xx-from-SAP path** — `btpingo.OnPremNon2xxDetail(resp.StatusCode)` returns `"on-premise system returned HTTP <status>"`. Surfaces the SAP status to the client without leaking the response body. Used by both `examples/adtdiscovery/handler.go` (huma) and `examples/adtcheckrun/handler.go` (gin/`AbortError`).
>
> The wire format of both helpers is part of `btpingo`'s public API surface (see [`doc.go`](https://pkg.go.dev/github.com/hochfrequenz/btpingo)); changes are called out in `btpingo`'s generated release notes (`gh release create --generate-notes`), not a hand-written CHANGELOG. Forks pinning the old constant strings in alert rules need to update when they bump the dependency.

One exception where it's safe (and useful) to pass `err.Error()` as the user message: `go-playground/validator` errors from `c.ShouldBindJSON`. Those messages describe struct-tag violations that the client caused and needs to fix. End such a line with `// product-guards: validator-message`: `.github/workflows/product-guards.yml` fails CI on any other `.Error()` that reaches a response writer, on a hand-rolled `gin.H{"error": ...}`, `http.Error` or `c.AbortWithStatusJSON`, and on a huma error constructor given an error value besides its message (literal `&huma.ErrorDetail{...}` without `Value` is allowed).

Canonical codes live in [`btpingo`'s `httperr.go`](https://github.com/hochfrequenz/btpingo/blob/v0.1.0/httperr.go) (`CodeInvalidRequest`, `CodeUnauthorized`, `CodeForbidden`, `CodeNotFound`, `CodeMethodNotAllowed`, `CodeRequestTooLarge`, `CodeUpstreamUnreachable`, `CodeInternal`, `CodeSAPLogonRejected`); declare your own `ErrorCode` constants if you need more (lowercase snake_case, stable once released, never a built-in name with a different meaning).

**huma handlers use the same envelope.** `buildRouter` calls `humapingo.Install()` before the first `huma.Register`, so every huma error, huma's own 422 validation errors included, answers as the envelope above with `request_id`. In a huma handler, return

```go
return nil, humapingo.Error(ctx, http.StatusBadGateway, btpingo.CodeUpstreamUnreachable, detail)
```

and never `huma.Error502BadGateway(...)` and friends: those have no context, so their envelope carries an empty `request_id`, the one field a support ticket needs. Failure-classification helpers live in [`btpingo`'s `classifier.go`](https://github.com/hochfrequenz/btpingo/blob/v0.1.0/classifier.go) and [`non2xx_detail.go`](https://github.com/hochfrequenz/btpingo/blob/v0.1.0/non2xx_detail.go).

---

### Guard routes with scopes and correlate logs with a request ID

The JWT middleware checks signature, audience and the time claims: `exp` (required), `nbf`, and `iat` (a token issued in the future, beyond the 30 s leeway, is rejected).
It does **not** enforce scopes by itself. **The scope check is OFF by default**: with `XSUAA_REQUIRED_SCOPE` unset (the shipped state, including the template's own deployment), every valid token of the bound XSUAA instance reaches every `/api` route, with the destination's technical-user authority toward SAP, whether or not its user holds the role collection. Assigning or withholding the role collection in the BTP cockpit changes nothing until you switch the check on.

**Switch it on** by setting `XSUAA_REQUIRED_SCOPE` to the qualified scope, for example `go-btp-mwe!t1234.User` (copy it from the `scope` claim of a token; a bare `User` 403s every request). In `manifest.yml` it is `((xsuaa-required-scope))`, from `vars.yml` or the `env:` block of `deploy.yml`; empty means off. `cmd/server`'s `apiGuard` then puts `ginpingo.RequireScope` **right after the JWT middleware** on the `/api` group: before `requireJSONBody` (a caller without the scope gets 403, not a 415 that discloses the payload rule) and before every route, the OpenAPI document and the docs page included. Placement is the control: gin applies `Use()` only to routes registered after it, so a `RequireScope` appended at the end of `buildRouter` compiles, passes handler tests and enforces nothing. `Test_buildRouter_ScopeGateCoversEveryAPIRoute` walks the real route table and expects 403 on every `/api` route for a token without the scope.

`xs-security.json` lists `"authorities": ["$XSAPPNAME.User"]`, so the app's own `client_credentials` token (from a service key, used by smoke tests and machine clients) carries the scope. An existing instance needs the update (`cf update-service <services.xsuaa> -c xs-security.json`; for an MTA deployment a redeploy with the extension descriptor). What the downstream products measured on BTP, not re-measured here: after such an update the `client_credentials` token of an **existing** service key carried the scope (2026-12-05, observed once); all service keys of one instance share one OAuth client and therefore the same scopes, so the check refuses only tokens of an instance that was not updated and cannot tell consumers apart; a second token from the same client with `scope=uaa.resource` lacks the scope and is answered **403, not 401** (2026-12-06, two deployments), which proves the refusal on a live deployment. A token from **another** XSUAA instance, granted this scope through `grant-as-authority-to-apps`, is expected to be refused with 401 by the current `btpingo` validator, which requires this app's client ID in `aud` (a measurement from 2026-12-06, tracked in Hochfrequenz/btpingo#27); do not rely on that path until it is settled.

For a scope beyond that baseline (an `Admin` scope on one route), or if you prefer to gate per route, use `ginpingo.RequireScope(...)` rather than reading the `scope` claim by hand: the helper does exact-match (no `strings.Contains` trap where `Unauthorized-User` would match `User`) and produces the same 403 envelope as every other error in the repo.

```go
api := r.Group("/api")
api.Use(ginpingo.JWT(validator))                                // authn: valid JWT
api.GET("/admin",
    ginpingo.RequireScope("go-btp-mwe!t1234.Admin"),           // authz: exact-match qualified scope
    adminHandler)
```

> **XSUAA qualified-scope gotcha.** Real XSUAA tokens emit scopes as `<xsappname>!t<tenant>.<ScopeName>` (e.g. `go-btp-mwe!t1234.Admin`), NOT as a bare `"Admin"`. Pass the exact string you see in the token's `scope` claim — hit `/api/me` once after login and copy the shape from there. A bare scope name will 403 every request.

`ginpingo.RequestID()` sits higher on the middleware chain (it's already wired in `cmd/server/main.go`) and serves two purposes at once:

- The `X-Request-Id` on the response echoes the inbound header or a generated ID, so a client retrying a flaky call can quote "my call with request-id `abc123` failed" and oncall greps straight to the right log line.
- The ID lands in the Gin context under `ginpingo.RequestIDContextKey`. `ginpingo.AbortError` picks it up automatically and the access log in `requestLog` emits it as a structured field, so every line related to one request shares one ID without any per-handler plumbing.

Two log layers, one rule each:

| Layer                                                                                        | Fields                                                           | What it is NOT                                                                      |
| -------------------------------------------------------------------------------------------- | ---------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| Access log in `cmd/server/main.go` — one line per request                                    | method, path (no query), status, duration, client IP, request_id | Never user identity, never claim values, never query string.                        |
| Handler-level `slog.InfoContext` (e.g. `invoicesync` emits the authenticated user for audit) | whatever the business event needs                                | Never a per-stage trace; keep to one line per _business event_, not per middleware. |

The split exists because putting `user_name` into the access log looks convenient until you put that user's email into a `?owner=…` query string and leak PII through the side channel. Keep access logs claim-free; put audit-worthy fields where the handler knows the context.

---

### Calling SAP with a POST / CSRF

> [!IMPORTANT]
> **A read is a read whatever verb carries it.** A `POST` used only because the input does not fit in a URL (a filter tree, a long key list) goes through `CallOnPremise` and `btpingo.OnPremCaller`, not `CallOnPremiseMutating`. `CallOnPremiseMutating` always fetches a CSRF token first, from `WithCSRFFetchPath` (default `/sap/bc/adt/discovery`). If that path issues no token, for example your own ICF node with CSRF protection off, the call fails before your request is sent and surfaces as a 502 "on-premise transport error", which looks like a network problem. `OnPremMutator` is for calls that change SAP state, and it needs a fetch path that issues a token.

SAP ICF nodes enforce an [X-CSRF-Token handshake](https://help.sap.com/docs/btp/sap-business-technology-platform/cross-site-request-forgery-protection-3ae1ed51.html) on every write (POST / PUT / DELETE / PATCH): you fetch a token with a GET first, attach it plus the session cookies SAP sets alongside it on the mutating call, and re-fetch once on `403 X-CSRF-Token: Required`.
Getting that dance wrong will lead to a HTTP 403 response from you SAP.

The Service runs it for you via a second method:

```go
resp, err := svc.CallOnPremiseMutating(                   // not CallOnPremise
    c.Request.Context(), destination, http.MethodPost,
    "/sap/bc/adt/checkruns",
    http.Header{
        "Content-Type": {"application/vnd.sap.adt.checkobjects+xml"},
        "Accept":       {"application/vnd.sap.adt.checkmessages+xml"},
    },
    bytes.NewReader(body),
)
```

What `CallOnPremiseMutating` does behind the scenes:

1. **First call per destination** — GET the configured fetch path (default `/sap/bc/adt/discovery`; override with `btpingo.WithCSRFFetchPath` for non-ADT destinations) with `X-CSRF-Token: Fetch`. The returned token and any SAP session cookies (`SAP_SESSIONID_*`, `sap-usercontext`) are cached on the Service.
2. **This call and every subsequent mutating call** — reuse the cache, attach the token as `X-CSRF-Token` header and the cookies as a combined `Cookie` header.
3. **On 403 with `X-CSRF-Token: Required`** — the server-side session was recycled. Invalidate the cache, re-fetch once, retry the mutating call a single time. A 403 WITHOUT that header is a real authorization failure and surfaces to the caller unchanged — retrying wouldn't help.

The request body is buffered up-front so the retry can re-read it. For bodies too large to buffer, write your own handshake on top of `CallOnPremise`.

For handler tests, depend on the narrow `btpingo.OnPremMutator` interface (same shape as `OnPremCaller`, single method `CallOnPremiseMutating`) and substitute a one-method fake.
The CSRF logic is the service's concern, already tested in [`btpingo`'s `service_csrf_test.go`](https://github.com/hochfrequenz/btpingo/blob/v0.1.0/service_csrf_test.go).
Handlers that mix reads and writes declare a composite interface at the usage site:

```go
type MyClient interface {
    btpingo.OnPremCaller
    btpingo.OnPremMutator
}
```

A complete example with a handler test lives in [`examples/adtcheckrun/`](examples/adtcheckrun/): ADT syntax-check POST as a huma operation, typed request body with huma schema tags, the caller read from the context, and a `fakeMutator` test double.

---

### Protect the SAP technical user: the logon breaker

With a `BasicAuthentication` destination, every on-premise call logs on to SAP with the destination's technical user.
SAP locks that user after `login/fails_to_user_lock` failed logons in a row.
The parameter is set per system (RZ11, or the user's security policy); SAP's default is **5**.
Only a successful logon resets the count, waiting does not.
So once the destination password is wrong or has been rotated in SAP, every further call brings the user closer to the lock, and a locked technical user is an incident in the SAP system, not only in your app.

The template therefore installs btpingo's logon breaker in `cmd/server/main.go`:

```go
breaker := btpingo.NewLogonBreaker()
svc, err := btpingo.NewService(env,
    btpingo.WithUserAgent(buildUserAgent()),
    btpingo.WithLogonBreaker(breaker),
)
```

What it does, per destination:

- Until SAP first answers with a 2xx or a 401, only one call at a time reaches SAP, so a burst right after startup cannot lock the user. The other calls wait, at most for the call timeout. Other statuses (403, 404, 500) do not end this phase.
- A rejected logon (a 401 with a `WWW-Authenticate` challenge) **opens** the breaker. Calls then fail at once, without reaching SAP, with `btpingo.ErrLogonRejected`. The examples answer them with **503** and code `sap_logon_rejected`, not 502, because retrying does not help.
- One probe call is let through every 15 minutes (`btpingo.WithBreakerInterval`). An accepted probe closes the breaker.
- A rejected probe **latches** the breaker (`btpingo.WithBreakerLatchAfter`, default 1): no more calls until the app restarts.
- It covers every attempt of the Service, the CSRF token fetch of `CallOnPremiseMutating` included, and it switches off the one replay after a 401 (`WithRetry401(false)`), because a replay would cost a second failed logon.
- It logs at ERROR when it opens, when a probe is rejected and when it latches, and at INFO when it closes again. It never logs credentials.

**How many failed logons one wrong password costs**, with the default latch of 1.
The breaker's state is in memory, so every app instance and every restart has its own budget.

| Situation                                                   | Failed logons per instance and start              |
| ----------------------------------------------------------- | ------------------------------------------------- |
| Wrong password at startup                                   | 2                                                 |
| The same, if something strips the `WWW-Authenticate` header | 4                                                 |
| Password goes bad while N calls are in flight               | N + 1 (3N + 1 with stripped challenges)           |
| Each further restart or instance                            | adds its own budget: a third start locks the user |

Both startup cases stay below SAP's default of 5. Two consequences:

- **Fix the destination before you restart the app.** Two starts with a wrong password cost 4 failed logons; a third locks the user. Scaling to several instances multiplies the budget the same way.
- **Check the parameter in your system.** A latch of L needs `1 + L < login/fails_to_user_lock`, and `3 + L <` it if a proxy may strip the challenge. With a stricter system value than 5, or failed logons from someone else on the same user since its last good logon, the margin is smaller. Raising the latch trades this protection for availability; do not raise it above 1 against the default of 5.

Recovery: fix the password in the destination (or unlock the user in SU01), then wait for the next probe, or restart the app if the breaker has latched.

**When not to use it.** The breaker is for destinations that log on with one technical user (`BasicAuthentication`). With principal propagation, a 401 is one end user's problem, and a breaker would pause every caller; remove `WithLogonBreaker` (and the `WithReadinessGate` below) there.

### Readiness: `/readyz`

`/healthz` says the process serves. `/readyz` says whether the app can reach SAP: Destination service, Connectivity proxy, Cloud Connector, and the technical user's logon.
It is `btpingo.NewReadiness`, mounted on the root router for `GET` and `HEAD`, outside the JWT middleware like the other probes:

- The body is one of two constants: `{"status":"ok","upstream":"ok"}` with 200, or `{"status":"degraded","upstream":"unreachable"}` with 503. No error text, host or system ID reaches an anonymous caller; the cause is in the app log.
- The result is cached for 30 seconds, failures too, and concurrent requests share one probe, so an anonymous caller cannot cause more than one SAP call per 30 seconds.
- The probe (`readinessProbe` in `cmd/server/demos.go`: the template's `adtdiscovery.Probe`, `GET /sap/bc/adt/discovery`; in a fork after `apply-config` a probe of `/sap/bc/ping`) goes through the same Service as the handlers, so the logon breaker counts it. `WithReadinessGate(breaker.Gate)` answers "not ready" without probing while the breaker refuses calls, and drops a cached "ready" when it opens.
- Replace the probe with the cheapest read-only GET of your own backend, for example a `/system` endpoint (see `docs/abap-backend-playbook.md`).

Keep Cloud Foundry's health check off `/readyz` (the manifest leaves it on the default port check). A health check that depends on SAP turns a Cloud Connector outage into app restarts, and with a wrong password each restart costs failed logons.

### Runtime configuration: `SAP_DESTINATION`, `SAP_CLIENT` and `XSUAA_REQUIRED_SCOPE`

Three environment variables are the per-deployment configuration: the first two decide which SAP system a deployment talks to, the third whether it checks a scope. `cmd/server`'s `LoadConfig(getenv)` validates them at startup and reports every problem in one message (the app refuses to start, so a wrong value is a crash at `cf push`, not a wrong answer later).

| Variable               | Required | Meaning                                                                                                                                                       |
| ---------------------- | -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `SAP_DESTINATION`      | yes      | the BTP Destination's name (case-sensitive, no surrounding whitespace); handed to every handler, so no handler carries a destination literal                  |
| `SAP_CLIENT`           | no       | exactly three digits, quoted so `010` keeps its zero; sent as `sap-client` on every on-prem call. Empty or unset: nothing is sent                             |
| `XSUAA_REQUIRED_SCOPE` | no       | the qualified XSUAA scope every `/api` route requires (`<xsappname>!t<tenant>.User`, no whitespace). Empty or unset: the scope check is **off** (the default) |

All three are set per app: `manifest.yml` reads them from `((sap-destination))`, `((sap-client))` and `((xsuaa-required-scope))` (the last two may be empty; the destination and scope values may not contain whitespace, quotes, backslash or `$` when set through the deploy workflow, which writes them quoted into `vars.yml`), and the values come from `vars.yml` (copy `vars.example.yml`) or, in CI, from the `env:` block of `.github/workflows/deploy.yml`. They are plain values, not secrets. `apply-config` does not write them: they are runtime configuration, not part of the fork's identity.

**When to set `SAP_CLIENT`.** Leave it empty when the destination's user lives in the client the SAP system uses by default; the behaviour is then exactly what it was before the variable existed. Set it when one system hosts several clients and the technical user does not live in the default one, or when the system has no default client. Without it the ICF node's own logon data or the system's `login/system_client` decides, which differs from system to system. A wrong client either answers 401 (the user does not exist there, indistinguishable from a wrong password) or 200 with data from the wrong client, which is why a deployment that depends on a specific client should set it and have the backend report the client it ran in.

### Pin the SAP client: `WithSAPClient`

`cmd/server` applies `SAP_CLIENT` with `btpingo.WithSAPClient` when it is set (see `serviceOptions` in `cmd/server/main.go`), once per destination, never in path constants:

```go
svc, err := btpingo.NewService(env,
    btpingo.WithSAPClient(cfg.Destination, cfg.SAPClient), // sent on every call to that destination, CSRF fetch included
    // …
)
```

With `WithSAPClient`, a path or `WithCSRFFetchPath` that already carries `sap-client` is an error (`btpingo.ErrSAPClientConflict`), so there is only one place the client comes from. The Destination service's own `sap-client` property is not read by `btpingo`.

---

### Logging in two levels

The whole codebase runs on Dave Cheney's [two-levels discipline](https://dave.cheney.net/2015/11/05/lets-talk-about-logging).
If you're coming from Java or ABAP, the rules are probably tighter than you're used to.

1. **Only two levels matter.** `INFO` is useful operational output. `DEBUG` is useful to a developer chasing a specific problem and is off by default in production. `ERROR` exists only as an output-filter knob (`LOG_LEVEL=error` for low-noise deployments), not as a level you ever _write_ to - errors are returned, not logged (see rule 2).
2. **Errors are not a log level.** An error is a return value. Handlers return it; only the boundary that cannot return any further (the HTTP response, or `main`) logs it. `ginpingo.AbortError` is that boundary for HTTP responses — it writes the envelope and logs the underlying Go error once, server-side, with the request ID.
3. **`WARN` doesn't exist in this repo.** If it's serious, handle it as an error. If it isn't, log `INFO`. "Something odd happened but I'm going to continue" is where warnings accumulate that nobody ever acts on - don't write those.
4. **One access-log line per request.** Already wired in `cmd/server/main.go`'s `requestLog`; don't add "entering handler" / "leaving handler" lines on top. If a handler needs business-event context (e.g. `invoicesync` logs `user + company_code`), emit exactly one line per business event, not per middleware stage.

5. **A client that hangs up is not an upstream failure.** When the caller closes the connection while a handler waits for SAP, the request context is cancelled and `CallOnPremise` returns an error wrapping `context.Canceled`. Check it with `btpingo.IsClientGone(ctx, err)`, which needs **both** a `Canceled` error and the request's own cancelled context, so a `Canceled` from SAP or the Cloud Connector with the caller still connected stays an upstream error. A gone client produces exactly one `INFO` line `client disconnected` with the request ID and the status `499` (`btpingo.StatusClientClosedRequest`) for the access log; it is never an `ERROR` and never a `502`, because alerting on those would fire although SAP and the service are healthy. gin handlers get this for free from `ginpingo.AbortError` (btpingo v0.8.0). A huma handler does it itself, as `examples/adtdiscovery` shows: log the `INFO` line, return `humapingo.Error(ctx, btpingo.StatusClientClosedRequest, ...)`. A deadline is different: `context.DeadlineExceeded` is a timeout and answers `504 upstream_timeout` (a code the examples declare themselves, see "Return errors with a stable envelope"), so a client can tell "SAP is slow" from "SAP is down".

   A broken pipe while huma writes a response needs no handler code: huma panics when a write fails while the request context is still alive (reasoned from `huma.go`; with an already cancelled context it returns quietly with status 499), and gin's recovery treats `EPIPE` and `ECONNRESET` as a dead connection (aborts, no envelope, no stack trace), so it never reaches `recoverPanic`'s 500. This was checked with gin v1.12.0 and huma v2.41.0 and is pinned by `Test_ClientGone_BrokenPipeDuringHumaWrite`; it leaves no log line of its own.

Enforcement: `.github/workflows/product-guards.yml` greps every `*.go` file for `.Warn(`, `.WarnContext(` and `LevelWarn` (and the `Warnf`/`Warning` spellings of other loggers) and fails CI on any hit. A new PR that reintroduces warnings is blocked at merge; the error message points back to this section.

Local debugging: set `LOG_LEVEL=debug` before running the server to see `DEBUG`-level lines (e.g. client-disconnect details from `ginpingo.ProxyHandler`). `INFO` is the production default; `ERROR` is available for low-noise deployments.

---

### OpenAPI 3.1 + interactive docs via huma

The router mounts a [huma v2](https://huma.rocks/) API on top of the same `api` group, so every handler registered through huma appears in an auto-generated OpenAPI 3.1 spec - and Stoplight Elements rendered from it - with **no comments, no annotations, no manual spec to maintain**.
This means no frickling with neither easy-to-get-wrong endpoint annotations nor badly auto-generated code from mediocre API first / code generation tools.

| Path                    | Served                                             |
| ----------------------- | -------------------------------------------------- |
| `/api/openapi.json`     | OpenAPI 3.1 (JSON)                                 |
| `/api/openapi.yaml`     | Same, YAML                                         |
| `/api/openapi-3.0.json` | OpenAPI 3.0.3 (for tools that don't speak 3.1 yet) |
| `/api/docs`             | Stoplight Elements                                 |
| `/api/schemas/*`        | Referenced JSON Schemas                            |

These sit under `/api`, so the JWT middleware applies — the spec describes a JWT-gated API; reading it requires the same auth.
Moving the huma mount to the engine root in `cmd/server/main.go`'s `buildRouter` makes **every huma operation public**, not only the docs: `adtdiscovery` and anything else registered on `hapi` would leave the `api` group's JWT middleware, SAP-backed calls included. Do it only if all huma operations are meant to be public. If you do, also drop `cfg.Security` and `cfg.Servers` from `openAPIConfig()`: `bearerAuth` would claim a JWT nothing enforces any more, and the `/api` server entry would point generated clients, "Try it" and the docs page's own spec URL (huma prefixes it with the server path) at `/api/...`, which no longer exists.

The spec's `components.securitySchemes` declares a global `bearerAuth` scheme (`type: http`, `scheme: bearer`, `bearerFormat: JWT`), set in `openAPIConfig()` (`cmd/server/main.go`) — it documents the JWT the `api` group's middleware already enforces, so a generated client knows to send `Authorization: Bearer <token>` and the Stoplight Elements page offers a place to paste one.
The title shown at `/api/docs` and in the spec comes from `app.title` in `config.yml` (falls back to `app.name` when left blank), rewritten into `cmd/server/main.go`'s `huma.DefaultConfig(...)` call by `apply-config` — see [Using this repo as a template](#using-this-repo-as-a-template).
The version (`info.version`) is not configured anywhere: it is `openAPIVersion()`, the release tag the build injects via `-ldflags` (the value `/version` reports) without the leading `v`; `make build` injects `git describe` output, and a build without `-ldflags` (`go run`, `go test`) reports `dev`. A literal that humans are asked to bump goes stale; a test (`Test_OpenAPIVersion_NoLiteralInSource`) fails if one comes back.
`openAPIConfig()` also clears huma's default `CreateHooks`: they add a `$schema` URL to every response body and a `Link` header, both built from the request's `Host` or `X-Forwarded-Host`, so bodies would differ per hostname and be partly caller-controlled. The schemas stay published under `/api/schemas/*`. Side effect: the same hook also declared an optional `$schema` property on every huma **request** body schema; without it, and with huma's `additionalProperties: false`, a request body that carries `$schema` (for example an object a client fetched and sends back) is rejected with 422.

A huma-style handler looks like this.
`examples/adtdiscovery/handler.go` is the canonical example in this repo:

```go
type DiscoveryInput struct{}                      // GET, no input
type DiscoveryOutput struct{ Body Response }      // huma reads `Body` for the JSON payload

func Register(api huma.API, svc btpingo.OnPremCaller, destination string) {
    huma.Register(api, huma.Operation{
        OperationID: "adt-discovery",
        Method:      http.MethodGet,
        Path:        "/adt-discovery",
        Summary:     "List ADT workspaces and collections",
    }, Handler(svc, destination))
}

func Handler(svc btpingo.OnPremCaller, destination string) func(context.Context, *DiscoveryInput) (*DiscoveryOutput, error) {
    return func(ctx context.Context, _ *DiscoveryInput) (*DiscoveryOutput, error) {
        // … call svc.CallOnPremise, parse, translate …
        return &DiscoveryOutput{Body: toResponse(svcDoc)}, nil
    }
}
```

The OpenAPI operation, request/response schemas, and validation rules are derived from the function signature and the embedded structs' tags.
Add a field with `required:"true" enum:"EUR,USD,GBP"` and the spec carries that constraint, and huma enforces it, answering **422** before your handler runs.
huma validates with **its own JSON Schema tags** (`required`, `enum`, `pattern`, `minLength`, `maxLength`, `minimum`, `maximum`, `format`, `minItems`, `uniqueItems`, …), never with go-playground/validator: a `binding:` or `validate:` tag on a huma input struct compiles, reads well and **checks nothing**. See [Validate and sanitise](#validate-and-sanitise-at-the-gin-layer-not-in-sap) for both frameworks.

**huma is the default for every `/api` route, mutating ones included.** `adtdiscovery` (GET) and `adtcheckrun` (POST, reads the caller's user name from the context) are huma handlers; so is `GET /api/me`. A fork that wants a gin route for a stream registers it on the group and lists it in `ginOnlyAPIRoutes` with the reason. Never mix the two styles in a single endpoint.

| Need                                                                                                | Pick                | Why                                                                                                                                                                   |
| --------------------------------------------------------------------------------------------------- | ------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Any route with a typed JSON request and response (GET, POST, PUT, DELETE, PATCH)                    | **huma** (default)  | The route is in `/api/openapi.json`; schema tags validate (422); claims come from `caller.UserName(ctx)` / `caller.Claims(ctx)`; errors go through `humapingo.Error`. |
| A response huma cannot model: a stream (NDJSON, `DataFromReader`), or SAP bytes relayed as they are | **gin** (exception) | `c.DataFromReader` streams without buffering. Describe it by hand in the document if clients need it, and list it in `ginOnlyAPIRoutes` with the reason.              |

> **Error envelope.** huma routes and gin routes answer errors in one shape, `btpingo.ErrorEnvelope` (`{"error":{"code":"upstream_unreachable","message":"…","request_id":"…"}}`), because `buildRouter` calls `humapingo.Install()` before the first `huma.Register`. Install is process-global and must run before registration: huma derives the error schema it publishes in the OpenAPI document at that point. huma handlers return `humapingo.Error(ctx, status, code, message)`; see [Return errors with a stable envelope](#return-errors-with-a-stable-envelope). Response bodies carry no `$schema` key (see `CreateHooks` above).

### Test your handler without touching SAP

> **Coming from ABAP?** Unit-testing in Go is nothing like testing in the SAP stack, and this is good news. A Go test compiles and runs in well under a second — no transport request round-trip, no test user to maintain, no colleague's session to lock, no data to clean up in table `BKPF` afterwards.
> The red-green-refactor loop that never really worked in ABAP works here because the feedback is cheap. If that sounds unfamiliar, the three tests in this sub-section are a good first encounter: copy them, break something in the handler, watch the test fail in 0.3 s, fix it, watch it pass.

Integration-testing against a real on-prem SAP is a pain: transport requests, user lockouts, Short Dumps on edge cases, an ABAP stack that boots in minutes.
The template is designed so you almost never have to. Every handler depends on the narrow `btpingo.OnPremCaller` interface rather than the concrete `*btpingo.Service`:

```go
// btpingo's service.go — the contract handlers should depend on:
type OnPremCaller interface {
    CallOnPremise(ctx context.Context, destName, method, pathSuffix string,
        headers http.Header, body io.Reader) (*http.Response, error)
}
```

The concrete `Service` type satisfies it in production.
Tests substitute a one-method fake that records the request the handler produced and returns a canned response — no XSUAA, no Destination lookup, no Cloud Connector tunnel, no ABAP.

> **Library-intent surface.** The set of identifiers handlers are allowed to lean on lives at [`btpingo`'s `doc.go`](https://pkg.go.dev/github.com/hochfrequenz/btpingo) (and [`ginpingo`'s](https://pkg.go.dev/github.com/hochfrequenz/btpingo/ginpingo) for the Gin adapters).
> Anything else in the package is template-internal and may move without notice.
> A CI gate blocks PRs that add a dependency on the concrete `Service` type from outside `cmd/server/main.go`.

The canonical test lives next to the example handler: [`examples/invoicesync/handler_test.go`](examples/invoicesync/handler_test.go). Its shape:

```go
type fakeOnPrem struct {
    gotDest, gotMethod, gotPath string
    gotBody                     []byte
    resp                        *http.Response
    err                         error
}

func (f *fakeOnPrem) CallOnPremise(_ context.Context, dest, method, path string,
    _ http.Header, body io.Reader) (*http.Response, error) {
    f.gotDest, f.gotMethod, f.gotPath = dest, method, path
    if body != nil { f.gotBody, _ = io.ReadAll(body) }
    return f.resp, f.err
}

func Test_Handler_MarshalsRequestIntoABAPShape(t *testing.T) {
    fake := &fakeOnPrem{resp: &http.Response{
        StatusCode: http.StatusOK,
        Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
    }}
    r := newRouter(fake) // see the test file for the gin setup helper

    req := httptest.NewRequest(http.MethodPost, "/invoice-sync",
        strings.NewReader(`{"company_code":"1000", ...}`))
    req.Header.Set("Content-Type", "application/json")
    w := httptest.NewRecorder()
    r.ServeHTTP(w, req)

    // Assert what the handler did with SAP.
    then.AssertThat(t, fake.gotDest,   is.EqualTo(testDestination))
    then.AssertThat(t, fake.gotPath,   is.EqualTo("/sap/bc/rest/zmy_invoice_sync"))
    // Decode fake.gotBody into your expected ABAP-side struct and assert field by field.
}
```

> **Stay typed all the way through.** The test decodes `fake.gotBody` into a **named struct** that describes the ABAP-side shape (BUKRS / WAERS / …) - not into `map[string]any`.
> Every place where JSON crosses a boundary in this template - caller → handler, handler → SAP, SAP response → caller - is asserted through typed Go.
> A failed field name or a wrong type fails at compile time or at a typed unmarshal, never silently as "oh, that key was missing from the map".

The full test file shows three cases worth copying into your own handler tests:

1. **Happy path** — valid payload, fake returns 200, handler translates to the expected typed ABAP shape and forwards.
2. **Validation fails before SAP** — an invalid payload must 400 (gin) or 422 (huma) **without ever calling `CallOnPremise`** (the test asserts the fake was not invoked). Use near-misses of the rule, not only empty input, and never assert on the tag string itself.
3. **On-prem error surfaces as 502** — when the fake returns an error, the handler responds 502, not 500.

One-method fakes are for handler unit tests. When you want the real `Service` behaviour (CSRF, 401 retry, size limit, redirect policy) without SAP, wrap a fake SAP `http.Handler` in `btpingotest.HandlerCaller` (example: `Test_Handler_ViaHandlerCaller` in [`examples/adtdiscovery/handler_test.go`](examples/adtdiscovery/handler_test.go)); `btpingotest.NewXSUAA` adds a mock XSUAA for router-level tests.
The three-leg token dance itself (destination lookup + XSUAA client_credentials + Connectivity token + Cloud Connector proxy) is covered by `btpingo`'s own tests, not yours.
For everyday handler work the interface-plus-fake pattern above is faster and more targeted.

---

### What you do NOT need to understand

The middleware and service code hide most of the BTP specifics.
For the 80 % case you can assume each of the following without looking:

| Concern                                               | Handled by                            | Assume that                                                                                  |
| ----------------------------------------------------- | ------------------------------------- | -------------------------------------------------------------------------------------------- |
| XSUAA `aud` / `iss` claim shapes                      | `btpingo`'s `auth.go`                 | the caller is authenticated if your handler runs                                             |
| The three-leg token dance (XSUAA → Dest → XSUAA → CC) | `btpingo`'s `service.go`              | `svc.CallOnPremise` just works; one call, full round-trip                                    |
| Which headers get forwarded                           | `skipForwardedHeader` in `service.go` | hop-by-hop + `Authorization` + `Cookie` + `Host` are stripped; everything else flows through |
| Path-traversal defence                                | `Service.CallOnPremise`               | `..` in the `path` suffix is rejected before anything leaves the process                     |
| XSUAA token expiry mid-request                        | `tokens.go` + retry in `service.go`   | a stale connectivity token on a body-less call self-heals once without a 500                 |

If you do hit a wall, [How it works under the hood](#how-it-works-under-the-hood) near the bottom of this README has the full diagram and the per-layer invariants.

---

### When you need to look deeper

- **Your Destination uses Principal Propagation, not Basic Auth.** The approuter-forwarded user JWT is stashed in the request context under `btpingo.ForwardedUserTokenKey{}`; implement a `DestinationAuthenticator` that reads it and sets `SAP-Connectivity-Authentication`. See "Extension points" below.
- **Your on-prem endpoint needs CSRF tokens for writes** (most ADT writes do). Use `svc.CallOnPremiseMutating` — it runs the `X-CSRF-Token: Fetch` → attach-token-and-cookies → retry-once-on-403 dance transparently. See [Calling SAP with a POST — the CSRF case](#calling-sap-with-a-post--csrf) below.
- **One of the demo endpoints (`/api/adt-discovery`, `/api/adt-checkrun`) returns 502 or an unexpected 401.** See the failure-mode ladder under "Smoke tests" below.

## Deployment

For streaming RPCs, also read [HTTP/2, gRPC and connect-style routes](#http2-grpc-and-connect-style-routes).

### Prerequisites

Before any `cf push` there are **three things a human has to do** in addition to having a Cloud Foundry CLI session:

#### 1. A Cloud Connector exposing the on-prem endpoint

A SAP Cloud Connector must be installed on the on-prem network, paired with your BTP subaccount, and must expose the internal SAP virtual host/port you want to reach. See [Install the Cloud Connector](https://help.sap.com/docs/connectivity/sap-btp-connectivity-cf/installation) and [Configure Access Control](https://help.sap.com/docs/connectivity/sap-btp-connectivity-cf/configure-access-control-http).
Without this, the three-leg dance succeeds up to the final hop and then times out against a host that cannot be reached.

Note the **Location ID** the connector you will use was registered with (Cloud Connector UI, subaccount connection). The rule for the Destination's `CloudConnectorLocationId` depends on that one connector, not on how many connectors the subaccount has: set it to exactly that value if it is non-empty, leave it out if it is empty (the default). See section 5c.

#### 2. Three service instances

Create the XSUAA, Destination, and Connectivity instances under the names `manifest.yml` binds, which are the `services:` values of `config.yml` (`<services.xsuaa>`, `<services.destination>`, `<services.connectivity>`). This template's own deployment uses `go-xsuaa`, `go-dest` and `go-cc`; a fork sets its own XSUAA name there (or blanks it to get `<app.name>-xsuaa`) and runs `apply-config`.

```sh
cf create-service xsuaa application <services.xsuaa> -c xs-security.json
cf create-service destination lite    <services.destination>
cf create-service connectivity lite   <services.connectivity>
```

Binding another app's XSUAA instance shares its OAuth client and scope namespace (reasoned from scopes being qualified by `xsappname`, not measured). That destination and connectivity instances carry no app-specific configuration and may be shared is what one downstream service does; not measured here.

`cf push` (step 4 below) binds them to the app automatically via `manifest.yml`'s `services:` section.

#### 3. (First deploy only) Why this repo ships with `binary_buildpack`

This template deploys via the CF **`binary_buildpack`**: you cross-compile a static Linux/amd64 binary locally (or in CI), push it with the rest of the app, and the CF stager runs it as-is.
That means the stager never invokes the Go toolchain, never fetches deps, never runs `go build`.

Why not `go_buildpack`? On `eu10` as of April 2026 the classic `go_buildpack` (cflinuxfs4 v1.10.44) ships **Go 1.23.12**; this repo's `go.mod` declares `go 1.27`, so Go's auto-toolchain kicks in on the stager, tries to fetch Go 1.27 plus the full dep tree, and the stager OOMs under the org-level memory quota.
`binary_buildpack` sidesteps all of that.

If your landscape doesn't have this problem (bigger stager memory, `paketo-buildpacks/go` pre-installed, an egress-restricted build container), you can switch back to classic Go staging. Replace the `buildpacks:` block in `manifest.yml` with one of:

```yaml
# Classic CF go_buildpack (if you've confirmed it stages cleanly)
buildpacks:
  - go_buildpack
env:
  GIN_MODE: release
  GOMEMLIMIT: <~80% of memory>
  GO_INSTALL_PACKAGE_SPEC: ./cmd/server
```

```yaml
# Paketo (auto-discovers main via BP_GO_TARGETS)
buildpacks:
  - paketo-buildpacks/go
env:
  GIN_MODE: release
  GOMEMLIMIT: <~80% of memory>
  BP_GO_TARGETS: ./cmd/server
```

Confirmed working on eu10 (AWS Frankfurt) via `binary_buildpack` + cross-compile; `go_buildpack` cflinuxfs4 v1.10.44 OOMs there. [See the walkthrough](docs/btp-deploy-walkthrough.de.md) (DE) for the full replay.

### Pre-flight gotchas

Compiled from the first real deploy on SAP's `eu10` landscape in April 2026.
Two conventions to keep in mind while reading this section:

- `<angle-brackets>` mark values you substitute for your own deploy — they are reusable patterns.
- `` `backticks on specific strings` `` mark the concrete values I used on Hochfrequenz's subaccount (e.g. `eu10`, `go-btp-mwe`, `go_buildpack cflinuxfs4 v1.10.44`), shown for illustration only — change them for yours.

1. **Org-level route quota, not space-level.**
   `cf routes` only lists the currently-targeted space, but the route quota is an **org-wide** limit.
   Before `cf push`, confirm at least **two** free route slots (one per app — backend + approuter;
   only one if you've dropped the approuter, see ["Do you need the approuter?"](#do-you-need-the-approuter)):

   ```sh
   # Set this to the name shown under "org:" in 'cf target' (HF example: "HF Dev Account_hf-cf"):
   ORG="<your-cf-org-name>"

   ORG_GUID=$(cf org "$ORG" --guid)
   QUOTA_GUID=$(cf curl "/v3/organizations/$ORG_GUID" | jq -r .relationships.quota.data.guid)

   echo "Used:  $(cf curl "/v3/routes?per_page=100&organization_guids=$ORG_GUID" | jq .pagination.total_results)"
   echo "Quota: $(cf curl "/v3/organization_quotas/$QUOTA_GUID"                  | jq .routes.total_routes)"
   ```

   If you're within 2 of the quota, either free slots by removing a stopped app with its routes (`cf delete <app-name> -r -f` — note that `-r` can free _more_ slots than `cf routes` in the current space suggested, because orphan routes from other spaces travel with the app), or ask a global-account admin to raise the quota.
   Symptom when ignored: `Routes quota exceeded for organization '<org>'`, raised before staging begins.

2. **Check that the host is free.**
   `backend-host` (`go-btp-mwe` in `vars.example.yml`) is a route on your CF domain. If another app in the same space already uses that host, `cf push` does not fail: it maps the existing route to the new app as well, and the Gorouter load-balances requests between two different apps. Half of the requests then reach the wrong service, with no error at push time. (If the route belongs to another space, `cf push` fails instead, which is the harmless case.)

   ```sh
   cf curl "/v3/routes?hosts=<backend-host>"   # expect "total_results": 0, or only routes of this app
   ```

   If the host is mapped to another app, pick another `backend-host` in `vars.yml`; never push onto someone else's route. Run the same check for the approuter's host.

3. **You MUST cross-compile `./bin/server` before `cf push`.**
   The default buildpack here is `binary_buildpack` (see section 3 above for why), which expects the binary to exist in the pushed bundle.
   `make build-linux` (POSIX) or `scripts\build.ps1` (Windows PowerShell) produces it.
   A fresh clone without a build-step produces a stager error like `/home/vcap/app/bin/server: not found`.
   The CD workflow in `.github/workflows/deploy.yml` already does this; manual pushes need to remember the step.

4. **The cockpit steps in section 5b + 5c below require subaccount admin rights.**
   Creating a Role Collection and creating a Destination are both blocked for a plain Space Developer.
   A `cf push` will succeed and then stall on permissions when you try to click through the cockpit.
   Check with whoever administers your subaccount before starting.

5. **The cockpit URL pattern you may remember has changed in some regions.**
   The historical `https://cockpit.<region>.hana.ondemand.com/` pattern has been replaced — e.g. EMEA is now at `https://emea.cockpit.btp.cloud.sap/cockpit`.
   The stable portable entry is `https://account.hana.ondemand.com/`, which redirects to whichever regional cockpit your user belongs to.

6. **Windows-only: winget quirks for the CF CLI (skip if not on Windows).**
   The correct winget package ID is `CloudFoundry.CLI.v8` (or `.v7` for the previous major).
   `CloudFoundry.CloudFoundryCLI` — a plausible-looking ID — does **not** exist and `winget install` will refuse it.
   After `winget install`, close and reopen your terminal before running `cf`; already-open shells keep their old `PATH` and will report `cf: command not found` even though the binary is installed.

### 4. cf push

Two steps: build the binary, then push.

```sh
cp vars.example.yml vars.yml    # edit for your subaccount domain

# Build the static Linux binary the binary_buildpack will run:
make build-linux                # POSIX
# or on Windows PowerShell:
.\scripts\build.ps1

cf push -f manifest.yml --vars-file vars.yml
```

`vars.example.yml` contains:

```yaml
backend-host: go-btp-mwe
domain: cfapps.eu10.hana.ondemand.com
```

Both recipes wrap the same one-liner, in case you prefer to run it inline:

```sh
# POSIX:
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/server ./cmd/server
```

```powershell
# Windows PowerShell:
$env:CGO_ENABLED='0'; $env:GOOS='linux'; $env:GOARCH='amd64'
go build -o bin/server ./cmd/server
```

`manifest.yml` declares `binary_buildpack` + `command: ./bin/server` so a bare `cf push` works — no `-b` / `-c` flags needed. The CD workflow in `.github/workflows/deploy.yml` does the same thing, it just builds on the GitHub runner instead of your laptop.

### 5. Post-deploy manual steps (required for the app to work)

Even after a green `cf push`, three things still need to be done by a human in the BTP cockpit before requests succeed.
Each is a one-time chore per deploy.
Expand the step you're on:

<details>
<summary>5a. Update XSUAA redirect URIs — makes OAuth login not bounce with "redirect URI mismatch"</summary>

Only applies if you kept the approuter — see ["Do you need the approuter?"](#do-you-need-the-approuter).
An API-only fork with no browser login has no redirect URI to register and can skip this step.

The shipped `xs-security.json` has an empty `redirect-uris` array — we cannot know the approuter's URL until the first push. After deploy:

1. Find the approuter route: `cf app go-btp-mwe-web` (it prints the `routes:` — note the HTTPS URL).
2. Edit `xs-security.json` and add `"https://<approuter-host>.<domain>/**"` to `oauth2-configuration.redirect-uris`.
3. Push the updated security config: `cf update-service <services.xsuaa> -c xs-security.json` (your own instance; this sends the descriptor to whichever instance you name).
4. **Immediately run `git restore xs-security.json`** so your deploy-specific URL doesn't end up in a commit. `redirect-uris` lives inside XSUAA now; the file in the repo stays empty by convention, one edit per deploy, never committed.

Skipping this yields "redirect URI mismatch" on the first OAuth login.

> **Safety net.** Forgetting the `git restore` is caught by `.github/workflows/product-guards.yml` before merge: the gate fails CI if `xs-security.json` carries a non-empty `redirect-uris`. Without that gate, a single tainted commit would silently propagate a deploy-specific URL into every downstream fork's starting state.

</details>

<details>
<summary>5b. Create a Role Collection and assign it to yourself — matters once <code>XSUAA_REQUIRED_SCOPE</code> is set (or you add a scope-gated route)</summary>

`xs-security.json` defines a `User` role template. XSUAA issues tokens without scopes until a Role Collection containing that role is assigned to your BTP user.

1. BTP cockpit → your subaccount → Security → **Role Collections** → Create.
2. Name it e.g. `go-btp-mwe-users`, add the role template `User` under `go-btp-mwe`.
3. Security → **Users** → your user → add the new Role Collection.
4. If you were already logged in through the approuter, log out (`/logout`) and back in so the new token carries the scope.

By default the `/api/*` routes do **not** enforce the `User` scope: with `XSUAA_REQUIRED_SCOPE` unset the JWT middleware validates signature, audience and the time claims (`exp`, `nbf`, `iat`) but not scopes, so a valid XSUAA user passes regardless of Role Collection, and this step changes nothing. Once you set `XSUAA_REQUIRED_SCOPE` to the qualified `User` scope (see [Guard routes with scopes](#guard-routes-with-scopes-and-correlate-logs-with-a-request-id)), this step is **required**: a user without the Role Collection gets `403 forbidden` on every `/api` route even though login succeeds. Machine clients need no Role Collection: the `authorities` entry in `xs-security.json` gives the instance's own `client_credentials` token the scope.

</details>

<details>
<summary>5c. Create a Destination pointing at your on-prem system — this is what <code>svc.CallOnPremise</code> resolves through</summary>

BTP cockpit → subaccount → Connectivity → **Destinations** → New Destination:

| Field                                | Value                                                                                                      |
| ------------------------------------ | ---------------------------------------------------------------------------------------------------------- |
| **Name**                             | `HfSap` (any name; it must equal `SAP_DESTINATION`, see below)                                             |
| **Type**                             | `HTTP`                                                                                                     |
| **URL**                              | `http://<virtual-host>:<virtual-port>`, no path (e.g. `http://hfsap.cc:8000`); keep `http://`, see below   |
| **Proxy Type**                       | `OnPremise`                                                                                                |
| **Authentication**                   | `BasicAuthentication` (or `NoAuthentication` for a smoke-test endpoint)                                    |
| **User / Password**                  | the SAP account on the on-prem system                                                                      |
| **Additional Properties** (optional) | `CloudConnectorLocationId` = the target connector's location ID, only if it has a non-empty one; see below |

**Keep `http://` in the URL**, even if the Cloud Connector talks HTTPS to the backend. TLS of that last hop is the **Protocol** of the system mapping in the Cloud Connector, not of this URL. Observed downstream: an `https://` URL made the call fail with a TLS or proxy error that did not point at the URL. The exact mechanism (presumably a CONNECT tunnel through the Connectivity proxy) was not confirmed, so treat the rule, not the explanation, as the finding.

**`CloudConnectorLocationId`** depends on the **target** connector, not on how many connectors the subaccount has: set it only if that connector was registered with a non-empty location ID, to exactly that value, and leave it out for a connector with the default (empty) location ID, even if other connectors exist. A wrong value fails with `unknown location` (see `btpingo`'s `service.go`).

**Check Connection** in the cockpit may fail although the destination is correct: downstream it probed `/`, and the Cloud Connector resource exposed only the service's sub-path. Use the smoke test in section 6 instead.

**The destination's name is runtime configuration**: the app reads it from `SAP_DESTINATION` (set in `manifest.yml` via `((sap-destination))`, `vars.yml` and the deploy workflow) and passes it to every handler, so the name here and the variable must be equal, case-sensitive. The repo's own deployment uses `HF_S4`.

Once this exists and `SAP_DESTINATION` names it, calls through the handlers will work. Until the destination exists, the handler returns a typed `upstream_unreachable` 502 envelope.

</details>

### 6. Smoke tests

Layered checks, running in order. If one fails, the earlier ones still isolate where in the chain things broke. Substitute `<approuter-host>` and `<domain>` for your deploy — typically `go-btp-mwe-web` and e.g. `cfapps.eu10.hana.ondemand.com`.
All of them assume the approuter is kept; without it (see ["Do you need the approuter?"](#do-you-need-the-approuter)),
hit `https://<backend-host>.<domain>` directly and use a `client_credentials` bearer token instead of 6b's browser login.

<details>
<summary>6a. <code>/healthz</code> — approuter reaches the Go backend (no auth)</summary>

```sh
curl -i https://<approuter-host>.<domain>/healthz
```

Expected: `HTTP/1.1 200 OK` with body `ok`. `/healthz` is explicitly marked `authenticationType: none` in `web/xs-app.json`, so this proves the approuter is up and forwarding without needing auth. If this fails, the approuter or backend didn't start — check `cf app <backend-host>` and `cf app <approuter-host>`.

</details>

<details>
<summary>6a2. <code>/version</code> — build metadata baked in at compile time (no auth)</summary>

```sh
curl -s https://<approuter-host>.<domain>/version
```

Expected: a JSON body with `version`, `commit`, `branch`, and `build_date` fields set to real values (not `"unknown"` / `"dev"`):

```json
{ "branch": "main", "build_date": "2026-06-01T21:35:09Z", "commit": "60d12f1", "version": "v0.0.1" }
```

The CD pipeline checks this automatically after every deploy — if the fields are still at their defaults it means `-ldflags` injection failed during the build step, and the workflow fails. Like `/healthz`, this endpoint is marked `authenticationType: none` in `web/xs-app.json`.

</details>

<details>
<summary>6a3. <code>/readyz</code> — the backend reaches SAP (no auth, one call)</summary>

```sh
curl -i https://<approuter-host>.<domain>/readyz
```

Expected: `200` with `{"status":"ok","upstream":"ok"}`. A `503` with `{"status":"degraded","upstream":"unreachable"}` means some leg to SAP failed: destination, Cloud Connector, or the technical user's logon. The body never says which; `cf logs <backend-host> --recent` does (the probe failure is logged at ERROR). Call it **once**: the result is cached for 30 seconds anyway, and while the logon breaker is open `/readyz` answers 503 without calling SAP. See [Readiness: `/readyz`](#readiness-readyz).

</details>

<details>
<summary>6b. <code>/api/me</code> — full OAuth + JWT-validation chain (needs a browser)</summary>

Open in a browser — `curl` alone cannot complete the XSUAA SSO dance. Use whatever your OS opens HTTPS URLs with (`open` on macOS, `start` on Windows cmd, `xdg-open` on Linux), or paste the URL:

```
https://<approuter-host>.<domain>/api/me
```

Expected: a JSON body with a `claims` object — your `email`, `given_name`, `family_name`, `scope`, and `xs.system.attributes.xs.rolecollections`. This exercises the approuter's XSUAA auth-code flow, the Go backend's JWKS-pinned signature verification, and the `aud` / exp / leeway checks in `btpingo`'s `auth.go`.

A `401 invalid token: ... invalid audience` here points at section 7 of this deployment's tracking issue — XSUAA emits `aud` in the `sb-<xsappname>!t<tenant>` (`ClientID`) form, not bare `<xsappname>`.

</details>

<details>
<summary>6c. <code>/api/adt-discovery</code> — full three-leg call to on-prem SAP (template demo route; a fork that ran <code>apply-config</code> uses <code>/readyz</code> or its own route instead)</summary>

Simplest: open the URL in the same browser you used for 6b — the approuter session cookie is already set, and the browser will render the JSON response. A compact `{"workspaces":[…]}` payload is the success signal.

If you want `curl` instead, export the approuter session cookie from your browser (DevTools → Application → Cookies → copy `JSESSIONID`, or use a "cookies.txt" browser extension) and pass it via `-b`:

```sh
curl -L -b "JSESSIONID=<value-from-devtools>" \
  https://<approuter-host>.<domain>/api/adt-discovery
```

Expected: `200 application/json` with a body starting `{"workspaces":[…]}`. That one call exercises the destination-service lookup, both XSUAA `client_credentials` fetches, the Cloud Connector proxy tunnel, and Basic Auth against the on-premise SAP system — in the three-leg sequence described in the architecture diagram at the bottom of this README. Internally, the handler fetches `/sap/bc/adt/discovery` from the destination (returned as XML), parses the ATOM service document, and emits the typed JSON view.

Why `/sap/bc/adt/discovery` as the probe: it's a standard ABAP Development Tools endpoint (used by [`Hochfrequenz/adtler`](https://github.com/Hochfrequenz/adtler) as the CSRF-preflight target), available on any ADT-enabled S/4 system, and reachable by any authenticated ADT developer user — so it rarely trips on fine-grained authorization. If your destination points at a non-S/4 system (for example a HANA XS-only host), change the hard-coded path in `examples/adtdiscovery/handler.go` to something your destination user has read access to.

</details>

<details>
<summary>Troubleshooting: symptom, likely cause, check (and the failure-mode ladder in order of "more annoying to diagnose")</summary>

Every non-2xx answer from SAP surfaces as `502` in the Go backend (`btpingo.OnPremNon2xxDetail`); the app log line carries the SAP status and is what tells the causes apart. Four ICF answers below were **measured** on 2026-12-07 with raw HTTP Basic calls to an ICF node, **without** the Cloud Connector, with throwaway users on SAP_BASIS 750 and 816: 401 for a wrong password, a locked user and an unknown client, and 500 for a missing `S_ICF` authorization. Through the Cloud Connector the challenge header may be stripped or the connector may answer itself; that path was not measured. Every other row is reasoned from docs and source, or taken from the [ABAP playbook](docs/abap-backend-playbook.md), and says so where it matters.

| Symptom                                                          | Likely cause                                                                                                                                                                                                                                                                    | Check / fix                                                                                                                                                                                     |
| ---------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `502`, log `status=401` from SAP                                 | wrong password, **locked user** or unknown client (measured: all three answer 401 with the same HTML page and `WWW-Authenticate: Basic`; a lock is **not** a 403)                                                                                                               | **Fix before retrying**: SAP locks the user after `login/fails_to_user_lock` failed logons (documented default 5; check RZ11). Re-enter the password, check the user (SU01) in the right client |
| `502`, log `status=403`, SAP-branded body                        | ICF node **inactive** (an inactive node answers 403 and a missing node 404, per the ABAP playbook; not measured here)                                                                                                                                                           | SICF: activate the node. An abapGit re-pull does not reactivate it (reading the abapGit and ICF source, not measured)                                                                           |
| `502`, log `status=403`, Cloud Connector body                    | the Cloud Connector resource does not allow the method or path                                                                                                                                                                                                                  | Cloud Connector access control: path with sub-paths, required methods                                                                                                                           |
| `502`, log `status=500`, HTML page "no ICF authorization"        | the user lacks `S_ICF` authorization for a node that has an `S_ICF` value (measured: 500, **not** 403). A 500 with an HTML body is therefore not always a short dump                                                                                                            | SU53 / authorization trace for `S_ICF`; ST22 only if the page is a dump                                                                                                                         |
| `502`, log `status=404`, HTML or empty body                      | ICF node missing, or Cloud Connector resource path wrong                                                                                                                                                                                                                        | SICF; resource path with leading and trailing `/`                                                                                                                                               |
| `504` `upstream_timeout` from the Go backend                     | the on-premise call hit its deadline (`DefaultOnPremiseTimeout`, or a shorter one): SAP or the Cloud Connector is slow, not down. Not to be confused with the approuter's own 504 after 30 s (see "Timeouts")                                                                   | check the SAP side for the long runner (SM50, ST05), page or narrow the request; raise the timeout only on a dedicated service instance                                                         |
| `502`, then `503` `sap_logon_rejected` on every further call     | SAP rejected the logon (401) and the logon breaker stopped further calls before SAP locks the user                                                                                                                                                                              | fix the destination user, restart the app if the breaker latched; see [the logon breaker](#protect-the-sap-technical-user-the-logon-breaker)                                                    |
| `200` with data that looks wrong, no error                       | the destination has no `sap-client` and ICF used the system's default client (reasoned, not measured: a 401 if the user does not exist there, a 200 with the wrong client's data if it does; that three BTP destinations checked on 2026-09-17 had no `sap-client` is observed) | set the client explicitly, see [Pin the SAP client](#pin-the-sap-client-withsapclient)                                                                                                          |
| `502`, log says destination not found                            | name differs from the constant in the handler (case-sensitive), or the destination lives in another subaccount                                                                                                                                                                  | compare the names exactly                                                                                                                                                                       |
| `502`, log mentions the Connectivity proxy or `unknown location` | connector not connected, mapping disabled, wrong virtual host or port, or a wrong `CloudConnectorLocationId`                                                                                                                                                                    | Cloud Connector UI: **Check availability**; the location ID rule in 5c                                                                                                                          |
| `502` or timeout, log mentions TLS or CONNECT                    | destination URL uses `https://` (observed downstream, mechanism not confirmed)                                                                                                                                                                                                  | keep `http://`, see 5c                                                                                                                                                                          |
| `401` from the Go backend                                        | token missing, expired, or from another XSUAA instance                                                                                                                                                                                                                          | fetch a new token                                                                                                                                                                               |
| `404` from the approuter                                         | the backend isn't bound to the destination `GoBackend` that `web/xs-app.json` references, or the backend crashed                                                                                                                                                                | `cf logs <backend-host> --recent`                                                                                                                                                               |
| `401 invalid audience` or `... invalid issuer`                   | section 7: the JWT middleware expects a token shape XSUAA does not emit                                                                                                                                                                                                         | the fix is in `btpingo`'s `auth.go`                                                                                                                                                             |
| `cf push` fails before staging                                   | org route quota, or the host is owned by another space                                                                                                                                                                                                                          | pre-flight items 1 and 2                                                                                                                                                                        |
| `502` and nothing else is clear                                  | the destination lookup succeeded but the on-premise call failed: the virtual host is not exposed by the Cloud Connector, or the Cloud Connector is red                                                                                                                          | read the app log line first, then the rows above                                                                                                                                                |

</details>

### HTTP/2, gRPC and connect-style routes

Native gRPC and bidirectional Connect streams need HTTP/2 on **every hop**; Connect unary and server-streaming calls can also use HTTP/1.1. Client-facing HTTPS alone does not enable HTTP/2 between Gorouter and your app. Confirm that your foundation's load balancers and Gorouter support end-to-end HTTP/2 with the platform operator; see the [CF HTTP/2 guide](https://docs.cloudfoundry.org/devguide/http2-protocol.html) and [operator prerequisites](https://docs.cloudfoundry.org/adminguide/supporting-http2.html).

**Map the backend app, not the approuter.** With CF CLI v8, substitute your backend app name, domain and hostname:

```sh
cf map-route <app> <domain> --hostname <host> --app-protocol http2
# If this app is already mapped to that route, change the existing destination:
cf update-destination <app> <domain> --hostname <host> --app-protocol http2
```

The flag is **`--app-protocol`**, not `--destination-protocol` (not a `cf map-route` flag). `map-route` does not update an existing mapping's protocol. See the official CLI references for [map-route](https://cli.cloudfoundry.org/en-US/v8/map-route.html) and [update-destination](https://github.com/cloudfoundry/cli/blob/v8.16.0/command/v7/update_destination_command.go). Keep the HTTP/2 destination configuration in your fork's deployment process and recheck it after deployments.

Verify the **destination's** protocol using the [CF v3 API](https://v3-apidocs.cloudfoundry.org/index.html#list-destinations-for-a-route) (requires `jq`):

```sh
APP_GUID=$(cf app <app> --guid)
cf curl "/v3/apps/$APP_GUID/routes" | jq '.resources[] | {guid, url, protocol}'
# Copy the GUID of the intended hostname/path from the output above.
ROUTE_GUID="<route-guid>"
cf curl "/v3/routes/$ROUTE_GUID/destinations?app_guids=$APP_GUID" |
  jq '.destinations[] | {app_guid: .app.guid, port, protocol}'
```

Expect `"protocol": "http2"` for this app's destination. The route object's top-level `protocol` remains `"http"` (rather than `"tcp"`); it does **not** prove HTTP/2 delivery. Follow pagination links if the route list spans pages. A protocol mismatch can look like a generic `502` or connection reset.

**App-side transport.** Gorouter delivers HTTP/2 **with prior knowledge**, not an HTTP/1.1 Upgrade handshake. Serve cleartext HTTP/2 (h2c) on `$PORT`; the platform terminates public TLS. This standalone transport probe uses only the [Go 1.24+ standard library](https://pkg.go.dev/net/http#Protocols), supported by this repo's Go version:

```go
package main

import (
    "fmt"
    "log"
    "net/http"
    "os"
    "time"
)

func main() {
    port := os.Getenv("PORT")
    if port == "" {
        port = "8080"
    }
    protocols := new(http.Protocols)
    protocols.SetHTTP1(true)
    protocols.SetUnencryptedHTTP2(true)
    mux := http.NewServeMux()
    mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
        fmt.Fprintln(w, r.Proto)
    })
    srv := &http.Server{
        Addr: ":" + port, Handler: mux, Protocols: protocols,
        ReadHeaderTimeout: 10 * time.Second,
        ReadTimeout:       60 * time.Second,
        WriteTimeout:      900 * time.Second,
        IdleTimeout:       120 * time.Second,
    }
    log.Fatal(srv.ListenAndServe())
}
```

Locally, `curl --http2-prior-knowledge http://localhost:8080/healthz` should print `HTTP/2.0`; `curl --http1.1 http://localhost:8080/healthz` should print `HTTP/1.1` (use a curl build with HTTP/2 support). After mapping, `curl --http2 https://<host>.<domain>/healthz` should print `HTTP/2.0` from this probe. That body reports the **app-side** protocol; curl's negotiated public protocol alone is not sufficient.

This is a health probe, **not an RPC implementation or a replacement for the template's authenticated router**. A fork can add `Protocols` to `newHTTPServer` in `cmd/server/main.go`, then mount its generated RPC handlers with these caveats:

- **Approuter:** streaming through the optional SAP approuter is **untested here**; do not assume it preserves HTTP/2, trailers or bidirectional streaming. Start with clients calling the backend's HTTPS route directly and sending a bearer token. See [Do you need the approuter?](#do-you-need-the-approuter). The approuter destination's 900000 ms timeout is not a guarantee of streaming support.
- **Timeouts:** `newHTTPServer`'s `WriteTimeout` is **900 s**, cutting off longer-lived streams even if data keeps flowing. Its **60 s `ReadTimeout`** also matters for streaming request bodies. Use explicit stream deadlines/cancellation and a streaming-specific timeout policy rather than removing protections globally; see [Timeouts](#timeouts--four-layers-three-of-them-ours). Gorouter's [HTTP/2 request timeout](https://github.com/cloudfoundry/routing-release/blob/develop/jobs/gorouter/spec) and upstream load-balancer limits still apply and require operator confirmation.
- **JWT and framing:** keep RPCs authenticated and scope-authorized, including on the directly reachable backend route. The template's `ginpingo.JWT(validator)` authenticates at request entry, **not on each stream message**; an open stream does not automatically close when its JWT expires. Define a maximum stream lifetime/token-expiry policy and reconnect with a fresh token. Native grpc-go handlers need equivalent unary/stream authentication interceptors with gRPC status errors, not Gin's JSON error responses. Connect handlers likewise need protocol-appropriate authentication errors. Do not mount RPC handlers on the JSON-only `api` group: binary RPC media types would get `415`. Use an authenticated sibling group or a separate authenticated RPC mux; review body-size limits and bypass generic response compression in favour of the RPC library's own framing/compression.

**Verification (2026-10-27):** command names, flags, prior-knowledge delivery and API fields were checked against official CF documentation/source, including the [CLI v8 command definition](https://github.com/cloudfoundry/cli/blob/v8.16.0/command/v7/map_route_command.go) and [route destination schema](https://v3-apidocs.cloudfoundry.org/index.html#the-destination-object). The Go probe was compiled and exercised locally over HTTP/1.1 and cleartext HTTP/2. No live CF/SAP BTP deployment, generated gRPC/Connect service, long-lived/bidirectional stream, or approuter streaming path was tested; the template's default REST server is unchanged.

## Continuous deployment

`.github/workflows/deploy.yml` deploys both apps on every **published GitHub Release** (not on push-to-main, not on plain tag pushes — only the explicit "Publish release" click).
That is the only trigger: the workflow has no `workflow_dispatch`, because a manual run would execute the identical deploy job, so "check the pipeline" and "push this ref over the live app" would be the same click, from any branch. The PR workflows and the `gate` job prove the pipeline; rollback is described in [Release and rollback](#release-and-rollback). "Both apps" assumes the approuter is kept — see ["Do you need the approuter?"](#do-you-need-the-approuter). The workflow has three jobs:

1. **`gate`** — `go vet`, `go test ./... -race`, `golangci-lint`, `gofmt --diff`. All four must pass green.
2. **`plan`** — decides which deployments this release pushes and validates them before any `cf auth`: the **default leg** is the workflow's own `env:` block (`BACKEND_HOST`, `SAP_DESTINATION`, `SAP_CLIENT`, `XSUAA_REQUIRED_SCOPE`, this repository's deployment), and further legs come from the repository variable `EXTRA_DEPLOYMENTS`, a JSON array of objects with exactly the keys `name`, `backend_host`, `sap_destination`, `sap_client`, `xsuaa_required_scope`. Plain values, not secrets. `.github/scripts/plan-deployments.sh` refuses the whole release, naming every problem, on a malformed value or on a collision **across legs**: two legs with the same app name (they would overwrite one app, with no error anywhere else), the same destination (a system compared with itself), the same leg name, or an app name that is another leg's approuter (`<backend_host>-web`). `product-guards.yml` runs `.github/scripts/plan-deployments.test.sh`, which plants each of these and expects a refusal. Each leg is then deployed by its own job (`fail-fast: false`: a broken push to one system does not abort the others). Two limits, stated plainly: every leg binds the service instances named in `manifest.yml`, so legs share one XSUAA instance unless you give them different manifests; and what is measured is the planning script and its self-test (bash and jq, locally), while the `fromJSON` matrix and the job-level env overrides are reasoned from GitHub's documentation and run for the first time on the next release.
3. **`deploy`** — one job per leg from `plan`; only runs if `gate` and `plan` were green. Cross-compiles a static Linux binary on the runner (same `make build-linux` a laptop would run), injects build metadata via `-ldflags` (`version`, `commit`, `branch`, `build_date`, all from `.github/scripts/build-info.sh`: version is the release tag, branch is the repository's default branch for a release cut from it and never `HEAD` or a SHA), installs a pinned, checksum-verified `cf` CLI, pushes backend and approuter per `manifest.yml` (backend is already `binary_buildpack` with `command: ./bin/server`, approuter keeps `nodejs_buildpack`), then smoke-tests `/healthz` (app is up) and `/version` (ldflags were actually injected — `commit` must not equal `"unknown"`), and fails the workflow if either check doesn't pass. Last, it calls [`/readyz`](#readiness-readyz) **once** and reports the result as a notice (200) or a warning (anything else) **without failing the run**. `/healthz` and `/version` say nothing about the destination, the Cloud Connector or SAP, and a deploy can stay green for weeks while every SAP call fails. The call is not retried and must never become a loop: with a wrong destination password, every call that reaches SAP is a failed logon towards the technical user's lock. It reports rather than fails because the app is deployed either way, and a red run invites a re-run, which is one more call.

**Pinned third-party code.** The deploy job holds the CF password, so it is where a moved tag or a swapped download matters:

- Every `uses:` in `.github/workflows/` is pinned to a full commit SHA with the version as a trailing comment (`actions/checkout@<sha> # v7.0.1`). Dependabot updates the SHA and the comment together.
- The `cf` CLI is an exact version (`CF_CLI_VERSION` in `deploy.yml`), downloaded from the CLI's GitHub release and checked with `sha256sum -c .github/cf-cli.sha256` before it is installed. **Bump the version and the checksum together**, in one commit; the comment above that step in `deploy.yml` shows how. The checksum file names the archive by version, and `.github/workflows/cf-cli-pin.yml` fails a PR that bumps one without the other. Dependabot does not track `CF_CLI_VERSION`: CLI updates are manual.

**Dependabot PRs merge themselves, majors included.** `.github/workflows/dependabot_automerge.yml` approves every Dependabot PR and enables auto-merge. That is a deliberate choice: the tests protect us. A dependency update that changes behaviour, a major of gin, huma, the JWT library or an action included, has to get through `go test -race`, the linters and the template guards before it lands, and the deploy `gate` runs them again on the release commit. This only holds if `main` requires those checks: with no required status checks, `gh pr merge --auto` merges at once. A fork that wants a human on majors filters on `dependabot/fetch-metadata`'s `update-type` in that workflow.

A fork that is a public module can warm `proxy.golang.org` after a release with `GOPROXY=proxy.golang.org go list -m <module>@<tag>`; a private fork can't (the proxy cannot fetch it).

### Release assets: `cf push` without a Go toolchain

`.github/workflows/release-assets.yml` fires on every published release (next to `deploy.yml`) and attaches five files to it: `server` (the static linux/amd64 binary, built by the same `.github/scripts/build-binary.sh` that `deploy.yml` runs), the tag's `manifest.yml`, `xs-security.json` and `vars.example.yml`, and `SHA256SUMS` over those four. Whoever deploys needs `cf`, `gh` or a browser, and nothing else: no Go, no checkout, no fork of this pipeline.

```sh
gh release download vX.Y.Z --repo <owner>/<repo>      # the five files
sha256sum -c SHA256SUMS                               # integrity check, see below
mkdir bin && mv server bin/server && chmod +x bin/server
cp vars.example.yml vars.yml                          # edit: backend-host, domain, sap-destination, sap-client, xsuaa-required-scope
cf create-service xsuaa application <services.xsuaa> -c xs-security.json   # first deploy only: the three
cf create-service destination lite <services.destination>               # service instances the manifest binds
cf create-service connectivity lite <services.connectivity>             # (see Deployment, step 2)
cf push <backend-host> -f manifest.yml --vars-file vars.yml
```

`cf push <backend-host>` pushes the backend only; the approuter app in the same manifest lives in the repository's `web/` directory, which is not part of the assets (see ["Do you need the approuter?"](#do-you-need-the-approuter)). The manifest's `path: .` then means the directory the files were downloaded into.

**`SHA256SUMS` detects corruption, not tampering.** It is a file in the same release as the files it covers: whoever can replace `server` can replace the checksum file too. It is an integrity check for a download, not a signature.

What is tested: `template-guards.yml` builds the binary and assembles the five assets on every pull request (the scripts), and `deploy.yml` and the assets workflow share one build recipe. Not tested before the first release that carries it: the upload step itself (`gh release upload` with the workflow token), and a `cf push` from the downloaded files without a checkout.

### Required repository secrets

| Secret        | What it is                                                                                           |
| ------------- | ---------------------------------------------------------------------------------------------------- |
| `CF_USER`     | Email address of a SAP ID Service account with the `SpaceDeveloper` role on the deploy target space. |
| `CF_PASSWORD` | That account's SAP ID Service password.                                                              |

Set both at **Settings → Secrets and variables → Actions → New repository secret**, with the technical user from the next section.
If either is missing, the deploy job fails loudly at `cf auth` instead of silently pushing with empty credentials.

### One-time fork chores (repository settings)

A template cannot carry repository settings. After forking, set them once:

1. **Create the technical deploy user** and store it as `CF_USER` / `CF_PASSWORD` (see [Which CF identity to use](#which-cf-identity-to-use)).
2. **Protect `main` with a ruleset that requires the CI checks** (Settings → Rules → Rulesets): the checks `test`, `coverage`, `lint`, `prettier`, `apply-config smoke (fixture rewrite + build + test)` and `magic-string gate (module path + ./cmd/server)`, plus pull requests and no force pushes. This repository's own `main` ruleset is set up that way. Dependabot automerge relies on it; without required checks it merges unchecked.
3. **Let the automerge workflow work**: Settings → General → Pull Requests → **Allow auto-merge**, and Settings → Actions → General → Workflow permissions → **Allow GitHub Actions to create and approve pull requests**. Both are off in a new repository; without them `dependabot_automerge.yml` fails at its approve or merge step and nothing merges.
4. **On a GitHub fork, enable Dependabot version updates** (Settings → Code security); they are off on forks. A repository created from the template picks up `.github/dependabot.yml` (Go modules and GitHub Actions) automatically.

### Which CF identity to use

`cf auth` authenticates non-interactively with a username and password.
This works only for accounts that have a **local password in the SAP ID Service** — it does not work for accounts that authenticate exclusively via corporate SSO (SAML federation), because those accounts have no usable password outside of a browser redirect.

**Step 1 of the CD setup: a dedicated technical SAP ID user.** Do this before the first release, not "once the pipeline is stable": a personal account that goes in first tends to stay. With a person's account in `CF_USER`, every release breaks when that person leaves or changes the password, and every deploy is attributed to that person.
Create a new SAP ID Service account at [accounts.sap.com](https://accounts.sap.com) with a CI-specific email (e.g. `ci-deploy@your-org.com`).
A Subaccount Administrator then creates the corresponding shadow user in BTP cockpit (Security → Users → Create, Identity Provider: SAP ID Service) and grants the `SpaceDeveloper` role via Cloud Foundry → Spaces → your-space → Space Members → Add Members, or:

```sh
cf set-space-role ci-deploy@your-org.com "<your-cf-org>" "<your-cf-space>" SpaceDeveloper
```

A dedicated account is revocable without affecting a real person, has a password that does not expire alongside any corporate identity lifecycle, and produces an audit trail that attributes deploys to a service identity rather than an individual.

**Your own account (a P-user from accounts.sap.com, which has a local SAP ID password) is only for a local, one-off proof**: `cf login` on your laptop and a manual `cf push` to a space of your own, to see that the app starts. Never store it in the repository secrets.

The alternative — `cf login --sso` with a temporary passcode — is interactive-only and not suitable for CI.

### What the manifest does vs. what CI does

The committed `manifest.yml` declares `buildpacks: [binary_buildpack]` with `command: ./bin/server`, so a manual laptop-side `cf push` and the GitHub runner's push do the same thing. Both paths build `./bin/server` first — the CD workflow on the runner, a developer via `make build-linux` / `scripts\build.ps1`. No `-b` / `-c` override flags, no code divergence between manual and automated deploys.

### Release and rollback

**Cut a release** (as a user, not from a workflow: a release created with the `GITHUB_TOKEN` triggers no workflows, so the deploy would never run):

```sh
gh release create vX.Y.Z --target main --generate-notes
```

**Watch** the `Deploy to BTP on release` run (`gh run watch`): `gate` first, then `deploy`, which smoke-tests `/healthz` and `/version` (it fails the run if `/version` does not report the release tag) and then calls `/readyz` once. Read that step's notice or warning: a warning means the app is deployed but does not reach SAP. Look at `cf logs <backend-host> --recent` before anything calls SAP again.

**Check afterwards:**

```sh
curl -fsS https://<approuter-host>.<domain>/healthz            # ok
curl -fsS https://<approuter-host>.<domain>/version            # "version" is the tag you just released
cf login && python3 scripts/smoke-btp.py --expect-version vX.Y.Z
```

> **Run `scripts/smoke-btp.py` once per deploy, never in a loop.** It reads the XSUAA credentials from `cf env` in memory only (never printed or stored), fetches one `client_credentials` token and calls `/healthz`, `/version` and `GET /api/me` once each, stopping at the first failure. `--with-sap` adds `GET /readyz`, whose probe is the one call that **reaches SAP** and logs on with the destination's technical user (it answers from a 30 s cache, and works the same in a fork that dropped the demo routes). With a wrong or expired destination password, one `--with-sap` call costs one failed SAP logon, and after that the [logon breaker](#protect-the-sap-technical-user-the-logon-breaker) refuses calls without reaching SAP. A fork that removed the breaker pays **two** per call: btpingo then re-reads the destination and retries once on a 401. SAP locks the user after a few failed logons (**SAP user lockout**), so run it once, never in a loop, and if a call fails, fix the cause before running it again. On Windows use `py scripts/smoke-btp.py ...` if `python3` is not on PATH. `--app` defaults to the app name from `config.yml` (`apply-config` rewrites the `DEFAULT_APP` literal).

**Roll back** in one of two ways. Both deploy a commit that went through a release and its `gate`:

1. **Re-run the previous release's workflow run**, within 30 days of that run (GitHub keeps re-runs available for 30 days). A re-run uses the old run's commit, workflow file and release event, so the build, the gate and `/version` all refer to the old tag:

   ```sh
   gh run list --workflow deploy.yml --event release   # find the run of vPREVIOUS
   gh run rerun <run-id>
   gh run watch <run-id>
   ```

   It uses the old commit's `deploy.yml` env (the default leg) and `manifest.yml`: if the CF org, space or host changed since then, the re-run pushes to the old coordinates. Further legs come from the repository variable `EXTRA_DEPLOYMENTS`, which is read when the `plan` job runs, not from the old commit (reasoned from GitHub's documentation, not tested): a re-run deploys the legs the variable lists now. Secrets are read when the job starts, so the re-run uses the current `CF_USER` / `CF_PASSWORD`.

2. **Once that run is older than 30 days, GitHub refuses the re-run; cut a new patch release instead**: revert the faulty change on `main` and release `vX.Y.Z+1` as above.

There is no manual deploy of an arbitrary ref. That is the price of having no `workflow_dispatch`, accepted so that a deploy always means a published release.
The workflow has `concurrency: {group: deploy, cancel-in-progress: false}`, so a re-run started while a release deploy is running queues instead of interleaving two `cf push` runs. Neither path touches service instances: XSUAA, destination and `xs-security.json` changes made since are not rolled back. After a re-run, **fix forward**: merge the fix and cut a patch release. Do not leave the rollback as the long-term state.

### Adapting the CI gates

Two gates are deliberately strict, and they stay that way: the **90 % coverage gate** (`.github/workflows/coverage.yml`) and golangci-lint's default **`unused`** linter. Both pass on the untouched template (CI is green on `main`). Expect them to fire on the first feature PR after you replace the demo handlers (reasoned, not measured). Do not lower the threshold or delete a gate; make a deliberate, narrow exception instead. **Every exception needs a reason and a follow-up issue** that removes it (write the issue's `owner/repo#N` next to the exception).

**Coverage.** The gate measures the whole `go test ./...` profile and excludes only `**/cmd/**` (the composition root `cmd/server`, and `cmd/apply-config` too). `examples/` counts toward it until you delete it, so removing well-tested demo code while the replacement is still thin lowers the percentage. Typical causes (reasoned) are test-support packages (fakes, fixtures) that no test exercises, and stacked PRs where the code that uses a new package only arrives in the next PR. The `exclude:` input takes globs separated by a space ([`very_good_coverage`](https://github.com/VeryGoodOpenSource/very_good_coverage) matches them against the file paths in the lcov report; checked once with `minimatch`: both patterns below match module-prefixed and relative paths):

```yaml
# coverage.yml, "Enforce Min Coverage"
exclude: "**/cmd/** **/internal/testsupport/**"
```

Exclude only code that is test support, never production code to get over the line. For stacked PRs, prefer landing the consumer in the same PR as the helper, or merge the stack before the gate matters. If neither is possible, exclude the new package for the one PR, and remove the entry in the follow-up PR that adds its tests.

**`unused`.** There is no `.golangci.yml`, so the default `unused` linter applies, and a helper that lands one PR before its first caller fails lint. The first choice is to add the first caller in the same PR. If the PR style needs the helper earlier, use a targeted directive with a reason, on the declaration only, and delete it in the follow-up:

```go
// pageCursor is used by the paging handler in the next PR.
//
//nolint:unused // used by the paging PR, tracked in <owner>/<repo>#<N>
func pageCursor(last string) string { return last }
```

This was run once with golangci-lint 2.13.2 on 2026-12-09 (CI pins another 2.x version): the annotated function passed, and an identical unannotated one was reported as `unused`. A bare `//nolint:unused` without a reason, or a file-wide or package-wide exception, is not the pattern.

## One binary, several SAP systems

One build of this service can serve several SAP systems and clients. The unit is a **deployment**: one CF app (plus its approuter, if you keep it) per SAP system and client, all running the same binary, differing only in configuration.

- **What differs per deployment** is exactly the runtime configuration in [Runtime configuration](#runtime-configuration-sap_destination-sap_client-and-xsuaa_required_scope): the BTP Destination (`SAP_DESTINATION`), the SAP client (`SAP_CLIENT`), and optionally the scope the API requires (`XSUAA_REQUIRED_SCOPE`), plus the app's own name (`backend-host`). Nothing in the code names a system: no handler carries a destination literal, and `sap-client` is sent from one place.
- **Service instances** (for a fork's own instance names see Deployment step 2 and the manual fork chores table). A destination and a connectivity instance can be shared by deployments: the Destination service holds the destinations of a subaccount, one per SAP system. A second **client** of the same system needs its **own destination** (same host, a technical user that lives in that client), because the planning script refuses two legs with the same destination. XSUAA is different: each app should have its **own** XSUAA instance, otherwise every deployment accepts every other deployment's tokens (reasoned from `btpingo` v0.8.0, which checks the token's signature against the bound instance's keys and its audience against the bound instance's client ID, so two apps bound to one instance cannot tell their tokens apart, and `XSUAA_REQUIRED_SCOPE` cannot either, because the scope is qualified by the shared `xsappname`; not run with two apps). `manifest.yml` binds the instances it names (`go-xsuaa`, `go-dest`, `go-cc`) for every app it pushes, so out of the box the deployments of a matrix share one XSUAA instance. To separate them, give each deployment its own manifest or bind its own instance after the push, and note that `xsappname` is unique per subaccount: a second instance needs its own `xs-security.json` with a different `xsappname`, and `XSUAA_REQUIRED_SCOPE` must then carry that instance's qualified scope. This repository does not automate any of this.
- **Several deployments from one release.** `deploy.yml` can push more than one deployment per release: the **default leg** is the workflow's own `env:` block, and further legs come from the repository variable `EXTRA_DEPLOYMENTS`, one JSON object per leg:

  ```json
  [
    {
      "name": "prod",
      "backend_host": "my-service-prod",
      "sap_destination": "SAP_PROD",
      "sap_client": "100",
      "xsuaa_required_scope": ""
    }
  ]
  ```

  Before any `cf auth`, `.github/scripts/plan-deployments.sh` refuses the whole release if a value is malformed (naming every shape problem) or if legs collide (checked once the shapes are valid): the same app name (two legs would overwrite one app, silently), the same destination (a system compared with itself, silently), the same leg name, or an app name that is another leg's approuter (`<backend_host>-web`). A leg's failure does not abort the others (`fail-fast: false`). The values are plain, not secrets. The details, and what is measured and what is only reasoned, are under [Continuous deployment](#continuous-deployment).

- **Deploying without a checkout.** Every release carries the binary, the manifest, `xs-security.json`, `vars.example.yml` and `SHA256SUMS` as assets: see [Release assets](#release-assets-cf-push-without-a-go-toolchain).
- **Why one process does not serve several systems.** A product built from this template ran one binary against two SAP systems and chose one deployment per system rather than one process holding several destinations. Its stated reasons are that a single process would pool three things that should stay apart: the SAP technical user's **lock risk**, the **concurrency budget** and the **trust domain**. That is the downstream product's reasoning, not something measured here. Reading this template, one thing in each is concrete: the on-prem concurrency and memory bound of one Go process would be shared by callers of different systems (see [`docs/data-heavy-apis.md`](docs/data-heavy-apis.md)), and a token accepted for one system would reach every other system the process can call. The logon breaker, by contrast, works per destination, so it would not itself be pooled.
- **Checking which system answered.** A wrong or missing client does not always fail: without `sap-client` the system's default client answers. Either the user does not exist there (a 401, indistinguishable from a wrong password) or the call returns **200 with data from another client** (SAP behaviour, not observed as an incident; the destinations of one deployment carried no `sap-client` property when checked on 2026-09-17). Have your ABAP backend report the client it ran in (see `docs/abap-backend-playbook.md`) so a consumer can verify the deployment.

## Local development

**The server refuses to start without `VCAP_APPLICATION`, `VCAP_SERVICES` and `SAP_DESTINATION`.**
That is deliberate: there is no meaningful "just run it" mode for a BTP-integrated app, and the alternative (stubbing each service) leads to code paths that only ever run on a developer laptop.

The recommended feedback loop is the unit test suite:

```sh
CGO_ENABLED=1 go test ./... -race
go test ./... -covermode=count -coverprofile=coverage.out
```

Races are checked on every push and pull request in CI (`.github/workflows/test.yml`), and the coverage job also runs the race detector (`.github/workflows/coverage.yml`). CI enforces 90% line coverage.

If you need to exercise Gin handlers against real (stub) BTP services locally, set the env explicitly — the required shape matches `btpingo`'s `env.go` struct tags.

<details>
<summary>VCAP env stub — expand to copy</summary>

```sh
export VCAP_APPLICATION='{"application_id":"x","application_name":"go-btp-mwe","space_name":"dev","uris":["localhost"]}'
export VCAP_SERVICES='{
  "xsuaa":[{"label":"xsuaa","name":"go-xsuaa","credentials":{
    "url":"https://your-stub","clientid":"cid","clientsecret":"csec",
    "xsappname":"go-btp-mwe","uaadomain":"your-stub","identityzone":"dev"}}],
  "destination":[{"label":"destination","name":"go-dest","credentials":{
    "uri":"https://your-dest-stub","clientid":"d","clientsecret":"ds","url":"https://your-stub"}}],
  "connectivity":[{"label":"connectivity","name":"go-cc","credentials":{
    "clientid":"c","clientsecret":"cs","url":"https://your-stub",
    "onpremise_proxy_host":"127.0.0.1","onpremise_proxy_port":"20003"}}]
}'
export SAP_DESTINATION='my-sap-destination'   # required; SAP_CLIENT is optional
go run ./cmd/server
```

</details>

A broken `VCAP_SERVICES` payload produces a single error listing **all** problems at once.
No more "fix one field, redeploy, find the next missing field."

## Extension points

The primary extension surface is `btpingo.DestinationAuthenticator`:

```go
type DestinationAuthenticator interface {
    AuthType() AuthType
    Apply(ctx context.Context, req *http.Request, dest *Destination) error
}
```

Register more at startup without touching the call site:

```go
svc, _ := btpingo.NewService(env)
svc.Authenticators().Register(myAuth0Authenticator{})
svc.Authenticators().Register(myOAuth2ClientCredsAuthenticator{})
```

Shipped out of the box: `AuthNone` and `AuthBasic`, plus a rejecting fallback so unknown auth types fail loudly rather than travelling unauthenticated.
The authenticator registry is where Auth0/SSO/`OAuth2ClientCredentials`/`PrincipalPropagation` plug in.

For Principal Propagation specifically: the approuter-forwarded user JWT is stashed in the request context under `btpingo.ForwardedUserTokenKey{}` — a PP authenticator reads it from there and sets `SAP-Connectivity-Authentication`.

### Timeouts — four layers, three of them ours

A request that fans out to a legacy on-prem SAP system can sit on the wire for minutes.
Four different timeouts gate it; three are set by this template, the fourth is deployment-managed. The approuter layer applies only to requests that go through the approuter; clients calling the backend's own route skip it.

**Approuter destination (`manifest.yml`):**

| Setting                             | Default | Why                                                                                                                                                                                                                                                                                                                                                                                                               |
| ----------------------------------- | ------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `timeout` (`GoBackend` destination) | 900 s   | `@sap/approuter`'s own default is a 30 s inactivity timeout per destination, answering `504` if the backend socket goes quiet that long — far too short for a request that's waiting on the on-prem call below. Set to `900000` ms to match `WriteTimeout`: the Go server can't answer after 900 s anyway, so a larger value gains nothing and a smaller one would cut requests the Go server would still answer. |

**HTTP server (`cmd/server/main.go`):**

| Setting             | Default | Why                                                                                                                                                                                                                                                                                          |
| ------------------- | ------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ReadHeaderTimeout` | 10 s    | Slowloris on request headers.                                                                                                                                                                                                                                                                |
| `ReadTimeout`       | 60 s    | Slow-body POSTs (client → server). Request bodies are small JSON.                                                                                                                                                                                                                            |
| `WriteTimeout`      | 900 s   | Bounds _total_ handler runtime — `WriteTimeout` starts at header-read, not at first write, and covers the CSRF handshake + main on-prem call + response write as one budget. Deliberately 5 min larger than `DefaultOnPremiseTimeout` so the on-prem layer reliably fires first on slow SAP. |
| `IdleTimeout`       | 120 s   | Keep-alive sockets parked indefinitely.                                                                                                                                                                                                                                                      |

**On-prem HTTP client (`btpingo.DefaultOnPremiseTimeout`):**

| Setting                   | Default | Why                                                                                                                                                                                                                                                                                      |
| ------------------------- | ------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DefaultOnPremiseTimeout` | 600 s   | Per-call timeout on `*btpingo.Service`'s on-prem `*http.Client`. ADT-through-CC calls regularly take minutes; observed worst case ~5 minutes. 10 minutes is the per-call ceiling. Override per-instance with `btpingo.WithOnPremiseTimeout(...)` when the fork's SAP is reliably faster. |

The two values are intentionally **asymmetric**: `WriteTimeout` (one budget for the whole handler) sits 5 min above `DefaultOnPremiseTimeout` (one budget per on-prem call).
On a CSRF mutating route — a `GET` with `X-CSRF-Token: Fetch` (only when no token is cached), then the `POST` — each on-prem call gets its own 10-min budget, while the 15-min `WriteTimeout` is one budget for the whole handler.
A call that hangs outright still surfaces as `upstream_unreachable`: a hung token fetch times out at 10 min and the `POST` never runs; a hung `POST` after a cached or quick fetch times out well inside the 15 min.
Only if the earlier calls in the request have already used more than 5 minutes (a slow fetch that succeeds, or a re-fetch after SAP's `403` with `X-CSRF-Token: Required`) and the last call then hangs does `WriteTimeout` expire first: Go can no longer write the envelope, so the approuter answers its own `504` at 900 s, and a direct caller gets the Gorouter's timeout or a connection closed without a response.
Result: a hung SAP surfaces as a clean `upstream_unreachable` envelope from the on-prem layer, except in that slow-call-then-hang case.

**CF Gorouter (deployment-managed):** The CF route layer has its own per-request timeout (typically ~900 s, varies by foundation/landscape).
It bounds _all three_ of the above — the 900 s `WriteTimeout` (and the approuter's matching `timeout`) is intentionally aligned with that ceiling. If a fork legitimately needs longer than the route allows, raising the values here is moot — the platform owner has to extend the route timeout.

If a single handler legitimately needs longer than 900 s — large-file streaming, long-poll, exceptionally slow batch — override per-request with `http.NewResponseController(w).SetWriteDeadline(...)` (server side) **and** wrap the on-prem client (or pass a different `WithOnPremiseTimeout` to a dedicated `*btpingo.Service` instance for that route). Loosening the global defaults re-opens the slow-client surface for every other route.

### Response compression

Every response over ~1 KiB — root routes and `/api/*` alike — is compressed when the client asks: zstd if `Accept-Encoding` offers it (current browsers do), otherwise gzip. `cmd/server/main.go`'s `newHTTPServer` wraps the whole `*gin.Engine` with [`btpingo.CompressHandler`](https://github.com/hochfrequenz/btpingo/blob/v0.2.0/compress.go) (`github.com/hochfrequenz/btpingo`, built on [`gzhttp`](https://github.com/klauspost/compress/tree/master/gzhttp)) at the `http.Server.Handler` level, **outside** Gin, not as Gin middleware — an earlier design that wrapped Gin's own response writer had late-write and partial-response bugs that this net/http-level wrapping avoids entirely. `buildRouter` keeps returning a plain `*gin.Engine`; only `newHTTPServer`'s `Handler: btpingo.CompressHandler(r)` line changes.

gzhttp's defaults are kept as-is, including its zstd support — negotiation is per-request via `Accept-Encoding`, gzhttp already skips a response a handler already compressed itself (e.g. a proxied upstream body), and it leaves small bodies (under ~1 KiB) alone. A fork that wants compression off entirely can drop the `btpingo.CompressHandler(...)` call and pass `r` straight to `http.Server.Handler`.

Compression alone would otherwise open a length-mismatch gap in both directions: if a handler announces a `Content-Length` and then writes fewer bytes than that — e.g. a proxied on-prem connection dropping mid-copy — or, since `gzhttp` removes the `Content-Length` header once it starts compressing, _more_ bytes than that, `gzhttp` would still frame a syntactically complete, cleanly-closed compressed stream around the wrong number of bytes, so the client would see a clean `200` instead of the broken connection an uncompressed response would have produced. `btpingo.CompressHandler`'s internal `contentLengthGuard` sits between compression and Gin specifically to close that gap: its writer clamps output at the declared length (so excess bytes are never forwarded) and the guard aborts the connection (`http.ErrAbortHandler`) whenever the length actually written differs from what was declared, so a truncated _or_ overlong response fails the same way with or without compression. The guard also treats an implicit header (a handler that sets `Content-Length` and never writes, or only flushes) like `WriteHeader(200)`, and stands down once a handler hijacks the connection.

### Data-heavy APIs

An endpoint that returns a lot of data — a time series, a bulk export — has its own set of concerns: raising `btpingo`'s on-premise response cap, buffering vs. streaming, how the timeouts above interact with a large or slow payload, paging, and payload shape (NDJSON/CSV, timestamps, decimals). [`docs/data-heavy-apis.md`](docs/data-heavy-apis.md) collects all of it in one place, cross-linked with [the ABAP-side considerations in the backend playbook](docs/abap-backend-playbook.md#4-data-heavy-endpoints-considerations).

## How it works under the hood

You do not need this section to write a handler. It is here for when a deploy misbehaves, a token doesn't validate, or you want to understand what `svc.CallOnPremise` actually does on the wire.

Two CF applications share one XSUAA instance. The approuter is the browser-facing front door; the Go backend is the thing that actually talks to the on-premise SAP system. The Destination and Connectivity services are bound only to the backend.
The sequence below assumes the approuter is kept (see ["Do you need the approuter?"](#do-you-need-the-approuter)); without it, steps 1–4 collapse to the caller fetching a `client_credentials` token from XSUAA and calling the backend directly with it.

```mermaid
sequenceDiagram
    autonumber
    participant Browser
    participant AR as web<br/>(SAP approuter)
    participant Go as go-btp-mwe<br/>(Gin)
    participant XSUAA
    participant Dest as Destination<br/>service
    participant Conn as Connectivity<br/>service
    participant CC as Cloud<br/>Connector
    participant SAP as On-premise<br/>SAP system

    Browser->>AR: GET /api/adt-discovery (or other typed route)
    AR->>XSUAA: OAuth auth-code flow (first time only)
    XSUAA-->>AR: session + JWT
    AR->>Go: forward request with Authorization: Bearer <jwt>
    Go->>XSUAA: fetch JWKS (cached by keyfunc, refreshed in background)
    XSUAA-->>Go: signing keys
    Note over Go: verify RS256 signature,<br/>audience, expiry (issuer<br/>intentionally not checked)

    Go->>XSUAA: client_credentials<br/>(destination service creds)
    XSUAA-->>Go: destination token
    Go->>Dest: GET /destination-configuration/v1/destinations/<destination>
    Dest-->>Go: {URL, Authentication, User, Password, CloudConnectorLocationId, …}

    Go->>XSUAA: client_credentials<br/>(connectivity service creds)
    XSUAA-->>Go: connectivity token

    Go->>CC: request via HTTP proxy<br/>Proxy-Authorization: Bearer <conn-token><br/>Authorization: <destination-auth><br/>SAP-Connectivity-SCC-Location_ID: <loc-id?>
    CC->>SAP: forward on the on-prem network
    SAP-->>CC: response
    CC-->>Go: response
    Go-->>AR: response
    AR-->>Browser: response
```

XSUAA client-credentials tokens are cached with a 30 s refresh leeway and collapsed via singleflight so a burst of concurrent requests does not hammer XSUAA. A `401` from the on-prem system on a GET-style (body-less) call invalidates the cached connectivity token and destination. Without a logon breaker, btpingo then retries once, so mid-flight token expiry self-heals instead of bubbling up. The template installs the [logon breaker](#protect-the-sap-technical-user-the-logon-breaker), which switches that replay off (a replay with a wrong password is a second failed logon): the first 401 reaches the client as a 502, and the next call runs with fresh tokens. A `403` is **not** retried (that means "authenticated but not authorized", which a fresh token cannot fix).

## References

- [ABAP backend playbook](docs/abap-backend-playbook.md) — if the on-premise side is your own ABAP HTTP API: the conventions both halves share, SAP pitfalls, and copyable ABAP code
- [Data-heavy APIs](docs/data-heavy-apis.md) — response-size cap, streaming vs. buffering, timeouts, compression, and paging for endpoints that return a lot of data (e.g. time series)
- [SAP BTP Connectivity & Destination (Help Portal)](https://help.sap.com/docs/connectivity/sap-btp-connectivity-cf)
- [SAP Cloud Connector install guide](https://help.sap.com/docs/connectivity/sap-btp-connectivity-cf/installation)
- [Destination service REST API](https://help.sap.com/docs/connectivity/sap-btp-connectivity-cf/destinations-destination-service-rest-api) — `/destination-configuration/v1/destinations/{name}` is the generic lookup this MWE uses
- [SAP Cloud SDK (JS) — on-premise connectivity headers](https://sap.github.io/cloud-sdk/docs/js/features/connectivity/on-premise)
- [BTP-Python-Template](https://github.com/Hochfrequenz/BTP-Python-Template) — the Python analogue

## License

MIT, see [LICENSE](LICENSE).
