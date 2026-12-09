# CLAUDE.md — project rules for AI assistants

You are helping a developer work on a Go template for SAP BTP Cloud Foundry services. This file is the rules + pointers an AI assistant needs to stay on-rails. Read it on every prompt before changing code.

The reasons behind each rule live in `README.md` — this file deliberately does not duplicate that prose, except §"How a change lands", which carries its reasons inline. When a rule cites a section, follow the link to confirm the why before deviating.

## Audience reminder

Many fork-authors here are SAP-fluent (ABAP / cockpit / Cloud Connector) but not Go-fluent — they trust your output. That makes drift from these rules invisible to them. Stay strict.

## How a change lands

- **Review with independent context.** Every change, docs and issue text included, gets at least one review by an agent or a human who is given the task, the diff and the relevant spec, never the author's conversation, because a reviewer who watched the reasoning agrees with it. Treat findings as correct until you disprove them in the code or the source, and say why when you do. Your own checks (tests, mutation testing, a manual deploy) show the change does what you intended, not that the intention was right, so they do not replace the review.
- **Measured vs assumed.** A claim about SAP, BTP or performance in a PR, issue or doc says whether it was measured (date, method, release, for example SAP_BASIS 750 or 816) or reasoned from docs or source. Never blur the two: a reader acts on "measured" without re-checking.
- **Exact issue references.** Across repositories, always write `owner/repo#N`; a bare `#N` resolves against the PR's own repository and silently links or closes the wrong thing. Use any form of close, fix or resolve only when the PR finishes the issue, otherwise write `Part of` or `Addresses`. GitHub matches a keyword anywhere, in any case, even in a sentence that negates it (including a negation on the previous line), so never put one next to an issue number you do not mean to close.
- **Performance needs a measurement.** Do not optimise without a measured before and after on a realistic input, because a rewrite justified by reasoning alone risks behaviour for a gain nobody has shown. If you change such code anyway, label the PR "refactor, performance unmeasured".
- **A reminder comment is not a mechanism.** Replace "keep this in sync with X" with a derived value or a CI guard, because nobody reads the comment at the moment the other side changes. Where neither is possible (for example, one value is a library default), add a test that pins the two values together and states what it cannot see.

## When asked to add an HTTP handler

1. **Pick the style.** huma (typed, OpenAPI-generated) vs gin (direct claim access, `ginpingo.AbortError`). Decision table at README §"OpenAPI 3.1 + interactive docs via huma" (right after the huma example): GET + want OpenAPI → huma; POST/PUT/DELETE/PATCH + need `user_name` for audit → gin; everything else → gin (default). Never mix the two styles in one handler.
2. **Place files.** New handlers live at `examples/<your-name>/handler.go` + `handler_test.go`. Tests sit next to the handler.
3. **Register the route** from `buildRouter` in `cmd/server/main.go` (`func buildRouter`). New routes hang off the JWT-guarded `api` group. Writes on api must be JSON (requireJSONBody, 415 otherwise); a non-JSON route goes on a sibling `r.Group("/api", authMW)`.
4. **Depend on interfaces, not Service.** Handler signatures take `btpingo.OnPremCaller` (reads) or `btpingo.OnPremMutator` (CSRF writes). Never `*btpingo.Service`. **A read is a read whatever verb carries it**: a `POST` used only because the input does not fit in a URL goes through `OnPremCaller`. `OnPremMutator` always fetches a CSRF token first (from `WithCSRFFetchPath`); against a node that issues none, such as your own ICF node with CSRF off, the call fails before it is sent and looks like a 502 transport error. See README §"Calling SAP with a POST / CSRF". The full library-intent surface lives at `btpingo`'s `doc.go` (https://pkg.go.dev/github.com/hochfrequenz/btpingo) and `ginpingo`'s `doc.go` (https://pkg.go.dev/github.com/hochfrequenz/btpingo/ginpingo).
5. **Validate at the boundary, with the RIGHT framework's tags — they are not interchangeable.** Never raw `c.Request.Body` or `json.RawMessage` to `CallOnPremise`. See README §"Validate and sanitise at the Gin layer, not in SAP".
   - gin: `binding:"required,..."` (go-playground/validator via `c.ShouldBindJSON`); failures answer 400.
   - huma: its own JSON Schema tags (`required`, `enum`, `pattern`, `minLength`, `maxLength`, `minimum`, `maximum`, `format`, …); failures answer 422. A `binding:` or `validate:` tag on a huma input struct compiles and **checks nothing**. Prefer a huma tag over a hand-written check: it lands in the published OpenAPI document, so the published and the enforced rule cannot drift.
   - An OpenAPI `pattern` is ECMA-262 in every client. Anchor with `^…$`, never `\A`/`\z` (Go accepts them, so Go tests pass, but a JS client reads them as the letters `A`/`z` and Python's `jsonschema` refuses the schema).
6. **Errors via the blessed envelope.**
   - gin handlers: `ginpingo.AbortError(c, status, code, userMessage, underlyingErr)`. Codes live in `btpingo`'s `httperr.go`.
   - huma handlers: `return nil, humapingo.Error(ctx, status, code, "user-safe message")`. Never `huma.Error4xx*` / `huma.Error5xx*`: they have no context, so the envelope carries an empty `request_id`. `buildRouter` calls `humapingo.Install()` before the first `huma.Register`; it is process-global, so never call it again elsewhere, and a handler test package calls it once in `TestMain`.
   - A client that hung up is not an upstream failure: a huma handler checks `btpingo.IsClientGone(ctx, err)` before logging (INFO `client disconnected`, answer `btpingo.StatusClientClosedRequest`); `ginpingo.AbortError` does it for gin. `OnPremFailureTimeout` answers 504 `upstream_timeout`, not 502. See README §"Logging in two levels".
   - The classifier `btpingo.ClassifyOnPremError(err)` returns the right kind+detail for the err path; `btpingo.OnPremNon2xxDetail(status)` for the non-2xx-from-SAP path. Kind `logon_rejected` (the logon breaker refused the call) answers 503 with `btpingo.CodeSAPLogonRejected`, not 502; see the examples.
7. **Destination name comes from config**, not a fresh literal. The constant `destinationName = "..."` in your handler is rewritten by `apply-config` from `examples.destination_name` in `config.yml`. Don't hardcode a different literal — `apply-config` won't catch it.
8. **Tests use a one-method fake** (handler unit tests). Test the rule, not the tag: assert that a near-miss input is rejected (400 gin / 422 huma) **and** that the fake received no call; never assert on the tag string.
   - gin: copy `examples/invoicesync/handler_test.go`'s `fakeOnPrem`.
   - huma: copy `examples/adtdiscovery/handler_test.go`'s `fakeCaller`.
   - mutating: copy `examples/adtcheckrun/handler_test.go`'s `fakeMutator`.
     The CSRF dance is the Service's concern, fully tested in `btpingo`'s `service_csrf_test.go`. Handler tests do not stub it.
   - When you want the real Service behaviour (CSRF, 401 retry, size limit, redirect policy) without SAP, use `btpingotest.HandlerCaller` around a fake SAP `http.Handler` (example: `Test_Handler_ViaHandlerCaller` in `examples/adtdiscovery/handler_test.go`; `btpingotest.NewXSUAA` mocks XSUAA for router tests). Test-only, never import `btpingotest` in production code.
9. **Add a `// FORK:` comment** at the destination-name constant (mirroring the `destinationName` constant in `examples/adtdiscovery/handler.go`) if your handler is intended as a fork crib-sheet.

## Forbidden patterns (CI gates these where marked)

- `c.JSON(..., gin.H{"error": ...})`, `http.Error`, `c.AbortWithStatusJSON`, `err.Error()` passed to any response writer (gin writers, `ginpingo.AbortError`'s message, a huma error constructor), or an error value as an extra argument to a huma error constructor (huma serialises it into the body; literal `&huma.ErrorDetail{...}` values are allowed) — **gated** by `product-guards.yml`'s "Error bodies must not be hand-rolled" step. Use `ginpingo.AbortError` with a user-safe message. The one exception, a go-playground/validator message, needs `// product-guards: validator-message` on its line. See README §"Return errors with a stable envelope".
- `*btpingo.Service` outside `cmd/server/main.go`, in any `*.go` file — **gated** by `product-guards.yml`'s "Handlers must depend on btpingo interfaces" step.
- `slog.Warn(...)`, `slog.WarnContext(...)`, `slog.LevelWarn`, or any other WARN-level log call — **gated** by `product-guards.yml`'s "No WARN-level log calls" step. Either return an error (then the boundary logs it once) or log INFO/DEBUG. See README §"Logging in two levels".
- Raw `c.Request.Body` to `CallOnPremise` — turns the handler into a transparent proxy with the technical-user authority. `ginpingo.ProxyHandler` is the one place this exists, gated behind `ginpingo.RequireScope`.
- A new destination-name string literal in `examples/**/*.go` outside the rewriter's scope — `apply-config` will not catch it on the fork's run, every endpoint will 502.
- `redirect-uris` non-empty in `xs-security.json` — **gated** by `product-guards.yml`'s "xs-security.json redirect-uris must stay empty" step. Edit-update-restore is per-deploy only; never commit. See README §5a.
- A token-checking middleware that enforces `iss` against `xsuaa.URL` — XSUAA emits a SAP-internal `iss` literal (`http://<zone>.localhost:8080/uaa/oauth/token`), not a public URL. Issuer is intentionally not enforced; signature + audience + expiry are. See `btpingo`'s `auth.go`.

## Project structure (where to put things)

| Path                                | Role                                                | Notes                                                                                                                                                                                                                                  |
| ----------------------------------- | --------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `cmd/server/main.go`                | wiring, route registration, JWT validator setup     | Construction site for `*btpingo.Service`. The only place `*btpingo.Service` is allowed.                                                                                                                                                |
| `cmd/apply-config/`                 | fork-time string rewriter                           | Only rewrites this repo's own module path; does not touch `btpingo`. Adds new walkers when a new template-coupled literal lands.                                                                                                       |
| `github.com/hochfrequenz/btpingo`   | library-intent surface (external module)            | What handlers may depend on is listed at [pkg.go.dev/.../btpingo](https://pkg.go.dev/github.com/hochfrequenz/btpingo) (`doc.go`) and [.../ginpingo](https://pkg.go.dev/github.com/hochfrequenz/btpingo/ginpingo) for the Gin adapters. |
| `examples/`                         | handler crib-sheets                                 | Each example is self-contained: `handler.go` + `handler_test.go`. Tests use one-method fakes (or `btpingotest.HandlerCaller`).                                                                                                         |
| `web/`                              | SAP approuter (Node.js)                             | Only `xs-app.json` and `package.json` typically need editing. On by default but optional — see `web/README.md` / README §"Do you need the approuter?" before assuming a fork needs it.                                                 |
| `docs/btp-deploy-walkthrough.de.md` | chronological deploy diary                          | German + HF-flavoured. Has a "Since-section" at the bottom; new substantive PRs land an entry there.                                                                                                                                   |
| `docs/abap-backend-playbook.md`     | building your own ABAP HTTP API for the Go app      | Read before writing the ABAP half: conventions both halves share, SAP pitfalls, copyable ABAP code.                                                                                                                                    |
| `config.yml`                        | single source of truth for fork-customisable values | Adding a new value → also add a rewriter in `cmd/apply-config/` and a config field.                                                                                                                                                    |

## When stuck

- **Handler authoring** → README §"Adding your service — the 80 % case".
- **Deploy** → README §Deployment, then `docs/btp-deploy-walkthrough.de.md` §"Seit dem ersten Deploy gelandete Follow-ups" for what's changed since the chronological diary was written.
- **Your own ABAP HTTP API behind the Go app** → `docs/abap-backend-playbook.md` (conventions, SAP pitfalls symptom-first, reference ABAP code).
- **Library surface** → `btpingo`'s `doc.go` / [pkg.go.dev/github.com/hochfrequenz/btpingo](https://pkg.go.dev/github.com/hochfrequenz/btpingo) (and `ginpingo`'s for the Gin adapters). If your fix needs an unexported identifier there, propose adding it upstream in `btpingo`, not by re-forking `internal/btp`.
- **CI gate fired** → read the gate's error message in `product-guards.yml` (product rules) or `template-guards.yml` (fork-time `apply-config` checks). The gate names the exact fix.
- **Test patterns** → the fakes in `examples/*/handler_test.go` are the canonical references.
