# Data-heavy APIs

This is for a fork whose endpoints return a lot of data — the shape that motivated it was a time
series exported from an on-premise ABAP backend, one HTTP response per requested window. It
assembles what's already scattered across the README and `btpingo`'s doc comments into one place,
plus new advice on paging, streaming and payload shape. It does not replace those sections — where
something is already documented (timeouts, `GOMEMLIMIT`, compression), this links to it instead of
restating it.

The ABAP-side half of this is [`docs/abap-backend-playbook.md`'s "Data-heavy endpoints"
section](abap-backend-playbook.md#4-data-heavy-endpoints-considerations). Read both if you're
designing the endpoint end to end; they're written for different audiences (this one for the Go
side, that one for whoever writes the ABAP side) and deliberately don't repeat each other.

## The on-premise response cap

`btpingo.DefaultOnPremResponseSizeLimit` caps how much of an on-premise response `*btpingo.Service`
lets a caller read: 10 MiB (`10 << 20` bytes), defined in `btpingo`'s `service.go`. It exists so a
misrouted hostname, a misbehaving SAP backend, or — for a customer-managed Cloud Connector — a MITM
between the connector and SAP can't stream unbounded data into the app's memory quota. A read past
the cap returns `btpingo.ErrOnPremResponseTooLarge`.

**A data-heavy endpoint needs to raise this per service instance**, not disable it. Pass
`btpingo.WithOnPremResponseSizeLimit(bytes)` to `btpingo.NewService(env, ...)` when constructing the
`*btpingo.Service` for that route — a zero or negative value resets to the 10 MiB default, it
doesn't turn the cap off. Give the dedicated instance a limit sized to your largest expected page,
with headroom, not to "however big responses can theoretically get" — pair the limit with paging (see
below) rather than raising it to cover an unbounded response.

**Streaming does not bypass the cap.** The size limit is enforced by a wrapper around
`resp.Body` (`newLimitedOnPremBody` in `service.go`) that both `CallOnPremise` and
`CallOnPremiseMutating` apply unconditionally, before the caller ever sees the body — it doesn't
matter whether the caller buffers with `io.ReadAll` or streams with `io.Copy` /
`c.DataFromReader`. The consequence differs by which one you use, though:

- **Buffering** (`io.ReadAll`): the error surfaces from the `ReadAll` call itself, before any
  response has gone to the client. A handler can still turn it into a clean `502`.
- **Streaming** (`c.DataFromReader`, `io.Copy`, `ginpingo.ProxyHandler`): the `200` and headers are
  already sent when the cap trips. If a `Content-Length` was forwarded (SAP sent one and Go's
  transport didn't decompress the body), `btpingo.CompressHandler`'s internal `contentLengthGuard`
  (wired in `cmd/server/main.go`'s `newHTTPServer`) sees the short write and aborts the connection,
  so the client gets an unexpected EOF, with or without compression. If there is none, it depends
  on who decoded the body. `ginpingo.ProxyHandler`
  relays SAP's `Content-Encoding` and the encoded bytes unchanged, so a cut there leaves an
  incomplete gzip stream that the client's decoder rejects. A typed handler whose transport
  decompressed SAP's gzip (so `resp.ContentLength` is `-1`), or any handler reading a chunked
  uncompressed answer, ends cleanly instead: a proper final chunk, or a complete gzip/zstd stream
  that our own compression wraps around the partial bytes, just shorter. No HTTP-level check can
  tell that apart from a complete response. Only the payload itself can (see "Payload shape"). The
  same happens if `DefaultOnPremiseTimeout` fires mid-body (see "Timeouts").

**What the cap counts depends on who asked for compression.** A typed handler (all three examples)
forwards no `Accept-Encoding`, so Go's transport requests gzip itself, decompresses transparently,
and the cap measures **decompressed** bytes. `ginpingo.ProxyHandler` forwards the client's
`Accept-Encoding`. If SAP compresses, the body is passed through undecoded and the cap measures
**compressed** bytes, so the same endpoint can succeed for a browser and hit the cap for `curl`
without `--compressed`. Size the limit for the decompressed payload.

## Buffering vs. streaming

This repo's three example handlers show both patterns:

- [examples/adtdiscovery](../examples/adtdiscovery/handler.go) and
  [examples/adtcheckrun](../examples/adtcheckrun/handler.go) call `io.ReadAll(resp.Body)`, then
  unmarshal the buffered bytes (XML in both cases) and re-marshal a reshaped JSON view. Fine for the
  small, fixed-shape ADT payloads these handlers target.
- [examples/invoicesync](../examples/invoicesync/handler.go) calls
  `c.DataFromReader(resp.StatusCode, resp.ContentLength,
resp.Header.Get("Content-Type"), resp.Body, nil)` — it streams SAP's response bytes straight
  through without buffering or reshaping them.

The difference is a size-driven choice, and each pattern has a real limit:

- **`io.ReadAll` + reshape** only works while the buffered size stays comfortably inside the
  process's memory budget. Reshaping (XML → JSON, or any other transform) that needs the whole
  document in memory at once — as the ADT examples' XML unmarshalling does — doesn't have a small
  code change that fixes this; a genuinely large payload needs a streaming decoder/encoder pair
  instead, which is a different, more involved implementation than either example ships.
- **`c.DataFromReader` verbatim streaming** (`invoicesync`'s pattern) only works when the on-premise
  system already emits exactly the bytes the client should receive — it can't reshape the payload
  in flight. Note `invoicesync` is a reference example only: it is not wired into `cmd/server`'s
  router today (see the comment at the top of `examples/adtdiscovery/handler.go`, which explains why
  only `adtdiscovery`/`adtcheckrun` are).

**Memory math.** The backend app's `memory:` and `GOMEMLIMIT` values live in `manifest.yml` and are
meant to be raised as a pair; see [the "Body-size cap" section](../README.md#body-size-cap) for why.
Budget about **3.5× the payload per in-flight buffered request**, not 1×: the raw bytes, the decoded
structs, and for a reshaping handler the re-encoded output. Measured with go1.27: a 20 MB JSON
time-series array reached 47–64 MiB of peak heap for `ReadAll` + `Unmarshal` (+ `Marshal`). Keep
`GOMEMLIMIT` sized for the process's idle heap plus `(max concurrent requests on the route) × 3.5 ×
(raised payload limit)`, and keep `memory:` about 25% above it. **That formula only holds if the
maximum is enforced**: nothing in this template bounds it (`http.Server` has no in-flight limit and
`btpingo.Service` has no concurrency option), so a fork that raises the cap must also add the bound
described in ["Bound the concurrency"](#bound-the-concurrency).
Streaming keeps a single request's incremental memory use close to `io.Copy`'s buffer size (32 KiB
per copy by default, plus the per-response compressor state; gzhttp's zstd encoder uses a 128 KiB
window) regardless of the total response size, which is what makes it the correct choice once
responses stop being small and fixed-size.

## Timeouts across the chain

The Go-side pair — `http.Server.WriteTimeout` (900 s) and `btpingo.DefaultOnPremiseTimeout` (10
min, asymmetric on purpose) — is already documented in [the "Timeouts — four layers, three of them
ours" section](../README.md#timeouts--four-layers-three-of-them-ours); this doesn't repeat that
table. What that section adds for the latency case applies here for the payload-size case too: a
large response that's slow to write can exhaust `WriteTimeout` even if the on-premise call itself
returned promptly, and a single route that legitimately needs longer gets the same escape hatch —
`http.NewResponseController(w).SetWriteDeadline(...)` on the server side, paired with a dedicated
`*btpingo.Service` built via `btpingo.WithOnPremiseTimeout(...)` for that route, rather than
loosening the global defaults.

For a streamed response the whole body transfer counts against `DefaultOnPremiseTimeout` too, since
`http.Client.Timeout` includes reading the body: a stream still running 600 s after the request
started is cut mid-body, before the 900 s `WriteTimeout` is reached, and ends the same way as a cap
hit (see ["The on-premise response cap"](#the-on-premise-response-cap)).

Two more hops sit in the path besides the CF Gorouter (covered in that README section). **The
approuter** (`@sap/approuter` 23.0.0) gives each destination a default `timeout` of 30 000 ms, an
inactivity timer on the backend connection that answers 504 when it fires, and that cuts the body
short if the stall happens after the `200` has gone out. `manifest.yml`'s `GoBackend` destination
sets `"timeout": 900000`, matching `WriteTimeout`, so a request through the approuter gets the same
900 s budget the Go server itself has, rather than failing after 30 s of silence from this backend
long before `DefaultOnPremiseTimeout` or `WriteTimeout` ever matter. Nothing flows until SAP has
answered, and an ABAP handler answers only once the whole page is built — a slow page is now bounded by
`DefaultOnPremiseTimeout` (600 s), not by the approuter's 30 s default. **The Cloud Connector** may have its
own ceiling. This repo doesn't set it — check for your landscape.

## Compression

[The "Response compression" section](../README.md#response-compression) covers what `gzhttp` does
at the `http.Server.Handler` level — this doesn't restate it. One thing specific to a proxied
on-premise response:

- `ginpingo.ProxyHandler` forwards the inbound request's `Accept-Encoding` header to the on-premise
  call (it's not in the internal header-drop list `internal/fwdheader` applies to both the outbound
  request and the relayed response), and relays the on-premise response's `Content-Encoding` header
  back to the client unchanged. If ABAP already gzips its response, that compression survives the
  proxy hop as-is.

## Payload shape for time series

- **NDJSON (or CSV) with an explicit trailer.** Rows can be produced and consumed one at a time. On
  the Go side a JSON array can be streamed too (`json.Decoder.Token`/`More`), but NDJSON also lets a
  client use rows before the response ends. Neither format makes truncation reliably detectable: a
  cut on a line boundary looks complete. So end every page with a trailer record, e.g.
  `{"end":true,"rows":N,"next":"<cursor>"}`, and have clients treat a missing trailer as failure. For
  a verbatim stream (`invoicesync`'s pattern) the trailer has to come from the ABAP side.
- **Timestamps:** pick one format and use it consistently end to end — ISO 8601 in UTC (e.g.
  `2026-09-30T12:00:00Z`) is the common choice and avoids ambiguity around local time / DST that a
  Go client, a JS client and an ABAP-side date/time pair can each get wrong differently. This repo
  doesn't currently standardize a timestamp format anywhere else, so this is a decision your fork
  makes once and documents for its own API.
- **Decimals as JSON strings.** Most parsers (JavaScript's, Go's default decoding into `float64`)
  read JSON numbers as IEEE-754 doubles; a SAP `DEC`/`CURR`/`QUAN` value
  round-tripped through a JSON number can lose precision on the low digits. Send decimals as
  strings (`"123.45"` rather than `123.45`) if exact round-tripping matters for the field, and say so
  in your API contract so clients parse them as decimals rather than floats.

## Paging

Recommend a paging contract over one huge response: page by time window (e.g. `from`/`to` query
parameters bounding a page) or by a keyset cursor (an opaque cursor carrying the last row's key
forward to the next request). The corresponding ABAP-side considerations — what
bounds a page's size and processing time on that side — are in [the playbook's "Data-heavy
endpoints" section](abap-backend-playbook.md#4-data-heavy-endpoints-considerations); the format
(timestamps, decimals) has to agree between the two sides, which is exactly the contract described
above.

Make the cursor a **unique** key: if several series share a timestamp, carry `(series id,
timestamp)`, not the timestamp alone, or rows are lost or duplicated at page boundaries. Use
half-open windows (`from` inclusive, `to` exclusive). Enforce a server-side maximum page size that
fits under the size cap and the on-prem timeout.

## Sizing memory and instances

Raise `memory:` and `GOMEMLIMIT` together, as already covered in [the "Body-size cap"
section](../README.md#body-size-cap) — this doesn't restate the gate that enforces it. Size the
increase for the memory math above: the worst case is concurrent large in-flight requests, not one
request at a time. Do not answer that with "proportionally more headroom" alone: without an
enforced bound there is no number to be proportional to (see below). How much memory and how many
instances a given CF org/space plan or quota actually allows — **check for your landscape**.

### Bound the concurrency

The memory formula has a term the template does not control: how many large requests are in flight
at once. A client that fans out, or several clients retrying together, can run 20 requests at 32 MiB
× 3.5 each in a container sized for four. The app is then OOM-killed, every in-flight request
(streams included) is cut, and the SAP dialog work processes and the Cloud Connector have seen the
same unbounded fan-out first. So put a **process-wide** limit on the memory-heavy calls and size
`GOMEMLIMIT` from it:

```text
GOMEMLIMIT >= idle heap + limit × 3.5 × (response cap)
```

A per-request limit (`errgroup.SetLimit`) is not enough: it bounds one request's fan-out, not the
sum across requests. The limit is per instance and deliberately process-local, because it protects
the heap of that container; `cf scale` multiplies it.

There are two ways to behave when the limit is reached. **Recommended: refuse with `429`.**

**Option A, refuse with `429` and `Retry-After` (recommended).** A counting semaphore that never
waits. A queued request keeps its parsed body and its memory while it waits, and it can outlive a
deadline the client cannot see; a 429 hands the decision (retry, back off, give up) back to the
client, and the behaviour is deterministic: full means refused. Do not decide on the heap size
instead (a "refuse when the heap looks high" check): it is racy, because the next request has
allocated before the heap looks high, and the same request then succeeds or fails depending on GC
timing. A count is a memory bound in the unit the server controls.

```go
// Imports: net/http, sync/atomic, github.com/hochfrequenz/btpingo and .../humapingo.

// slots bounds in-flight memory-heavy on-prem calls of the whole process, so
// GOMEMLIMIT >= idle heap + limit × 3.5 × response limit.
type slots struct {
    limit int64 // set once at startup, from configuration
    cur   atomic.Int64
}

// tryAcquire never waits.
func (s *slots) tryAcquire() bool {
    for {
        cur := s.cur.Load()
        if cur >= s.limit {
            return false
        }
        if s.cur.CompareAndSwap(cur, cur+1) {
            return true
        }
    }
}

func (s *slots) release() {
    if s.cur.Add(-1) < 0 { // a negative count would silently raise the limit
        panic("slots released more than acquired")
    }
}

const codeTooManyRequests btpingo.ErrorCode = "too_many_requests"

// retryAfterSeconds is advice: roughly how long one full page takes.
// Measure it; 3 is a placeholder.
const retryAfterSeconds = "3"

// in a huma handler, after every check that can refuse without calling SAP:
if !limiter.tryAcquire() {
    return nil, humapingo.Error(ctx, http.StatusTooManyRequests, codeTooManyRequests,
        "this instance is serving as many large reads as it allows; retry after the Retry-After seconds").
        WithHeader("Retry-After", retryAfterSeconds)
}
```

`humapingo.Error` accepts any `btpingo.ErrorCode`. If huma itself can raise a 429 in your API,
map its code with `humapingo.WithStatusCode` for `humapingo.Install`, because the default for an
unlisted status is `invalid_request`.

Where the slot is taken and released matters:

- **Take it after every check that can refuse without SAP** (authentication, scope, validation,
  allow-lists). A bad request then still gets its 4xx rather than a 429, and an unauthenticated
  flood never holds a slot.
- **Release it after the response is written, not when the handler returns.** The decoded page and
  its re-encoded body are both alive while the response is written, which is about as large as the
  decode peak, and huma encodes a handler's return value only after the handler has returned, so a
  `defer` in the handler releases too early. Put a **lease** on the context in a huma operation
  middleware (`huma.Operation.Middlewares`) that releases it in a `defer` around `next(ctx)`; the
  handler takes the slot into the lease, after its own checks. That ordering matters: a middleware
  runs before huma binds and validates the input, so acquiring in the middleware itself would answer
  a malformed request with a 429 instead of its 422. The `defer` also releases on a panic and on a
  client that went away.

  ```go
  type lease struct{ held bool }
  type leaseKey struct{}

  func slotMiddleware(l *slots) func(huma.Context, func(huma.Context)) {
      return func(ctx huma.Context, next func(huma.Context)) {
          ls := &lease{}
          defer func() {
              if ls.held {
                  l.release()
              }
          }()
          next(huma.WithContext(ctx, context.WithValue(ctx.Context(), leaseKey{}, ls)))
      }
  }

  // in the handler (needs slotMiddleware on the operation, else this assertion panics;
  // imports: context and huma): take the slot into the lease.
  ls := ctx.Value(leaseKey{}).(*lease)
  if !limiter.tryAcquire() { /* the 429 from above */ }
  ls.held = true
  ```

- **Do not limit health, readiness or capability routes.** A busy instance must never be restarted
  by its own health check.
- Pick a `Retry-After` from how long a full page takes, not a round number. Document the `429` and
  the header in the OpenAPI response list so clients can see it.

**Option B, queue on the context.** A buffered channel used as a semaphore, acquired with the
request context so a waiting request still honours cancellation:

```go
// GOMEMLIMIT >= idle heap + cap(onPremSlots) × 3.5 × response limit.
var onPremSlots = make(chan struct{}, 16)

func acquire(ctx context.Context) (release func(), err error) {
    select {
    case onPremSlots <- struct{}{}:
        return func() { <-onPremSlots }, nil
    case <-ctx.Done():
        return nil, ctx.Err()
    }
}
```

This smooths short bursts at the cost of holding every waiter's request state, goroutine and the
client's patience. Use it only where callers cannot retry (for example a fixed integration that
treats a 429 as fatal) and size the wait with a short per-route deadline, not the 600 s on-prem
timeout. Either option needs a test that starts `n+1` concurrent calls against a blocking fake
`OnPremCaller` and asserts that at most `n` are in flight; option B also that a cancelled waiter
returns `context.Canceled` without a slot, option A that the `n+1`-th gets the 429 immediately.

**Size the limit from a measured peak, not from `cf app`.** One downstream product measured about
19.6 MiB in flight for a full page with a runtime-instrumented unit test; for a page of a wide
table at the 10 MiB response cap it uses 25 MiB as a planning figure (reasoned, not measured). This
is a different sizing basis from the 3.5× rule above (a measured or planning peak per request
instead of the cap times a factor). With
a limit of 3 that is 3 × 25 MiB against `GOMEMLIMIT=100MiB` in a 128M container. A live load test
of a wide page was still outstanding there, so treat such a default as a hypothesis. `cf app`
samples memory every few tens of seconds and misses a peak that lasts seconds: a reading smaller
than the body just served proves the sample missed it. Memory also need not be the first limit: the
same product measured on 2026-09-18 that one 128M instance serving cached 83 KB responses (no SAP
call) plateaued at about 145 rps with memory at about 11M, so the CF CPU share was the limit and
raising `memory:` would have bought nothing.

**Write the arithmetic next to `memory:` in `manifest.yml`**: the largest legitimate page, the
chosen response cap and headroom factor, the concurrency limit and the resulting bound. Choose the
cap from the largest legitimate page with a few times headroom, not from "large enough to never
trip", and pair it with [paging](#paging).

**SAP work processes.** Every on-prem call holds a dialog work process, from the same pool as
interactive users, for its whole runtime, and an abandoned call keeps running, so scaling out
multiplies SAP load. A rule of thumb from a downstream product (reasoned, not measured):
`instances × process-wide limit ≤ ½ of the free dialog work processes`.
