// Package adtdiscovery is the GET-side showcase for the constrained
// proxy pattern. It wraps SAP's `/sap/bc/adt/discovery` endpoint —
// the cheapest non-mutating ADT call — and returns a typed JSON
// view of the ATOM service document the SAP side emits.
//
// Why this handler ships wired into cmd/server/main.go's router
// (together with adtcheckrun for the POST side; invoicesync stays
// a pure-reference example because it targets a Z-endpoint that
// isn't guaranteed to exist on any given S/4): the showcase deploy
// needs a safe read-path endpoint that demonstrates the three-leg
// dance end-to-end. Discovery is ideal because it:
//
//   - Requires only ADT-developer authority on the SAP side
//     (anything broader would be a privilege surface).
//   - Does not mutate state.
//   - Has a well-known XML shape that maps cleanly to a small
//     JSON schema — no caller-visible XML.
//
// Template discipline kept across this handler:
//
//   - Output is typed JSON. SAP's XML is consumed internally;
//     callers never see it.
//   - The destination name and SAP path are hard-coded at the
//     route registration site (Register below), not taken from
//     the request — no path or destination injection surface.
//   - Depends on the narrow btpingo.OnPremCaller interface so the
//     unit test uses a one-method fake.
package adtdiscovery

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/hochfrequenz/btpingo"
	"github.com/hochfrequenz/btpingo/humapingo"
)

// FORK: "HF_S4" is the name of Hochfrequenz's on-prem destination.
// apply-config rewrites this literal across examples/**/*.go via
// `examples.destination_name` in config.yml — change config.yml,
// re-run apply-config, this constant updates with everything else.
// The SAP path /sap/bc/adt/discovery is standard across any
// ADT-enabled S/4 system and rarely needs changing.
//
// Package-level (not local to Handler) because Probe, the /readyz
// probe cmd/server wires up, calls the same destination and path.
const (
	destinationName = "HF_S4"
	sapPath         = "/sap/bc/adt/discovery"
)

// codeUpstreamTimeout is this template's own code for an on-premise call
// that ran into its deadline: SAP is slow, not down, and the client may
// retry later or with a smaller request. btpingo has no built-in code for
// it (README: declare your own ErrorCode constants).
const codeUpstreamTimeout btpingo.ErrorCode = "upstream_timeout"

// codeClientClosedRequest labels the 499 answer for a client that went
// away. Nobody reads it; it exists so the access log shows 499, not 502.
const codeClientClosedRequest btpingo.ErrorCode = "client_closed_request"

// Response is the JSON shape the handler returns to the caller.
// A flat workspace → collection map of the ATOM service document,
// with every other ADT-specific thing (categories, templateLinks,
// accept-types) deliberately dropped — they're noise at the API
// boundary and should stay on the SAP side.
type Response struct {
	Workspaces []Workspace `json:"workspaces"`
}

// Workspace groups a set of collections under a human title.
// Matches ATOM's `app:workspace` element.
type Workspace struct {
	Title       string       `json:"title"`
	Collections []Collection `json:"collections"`
}

// Collection is one endpoint the ADT service advertises — href is
// the relative SAP path, title is the human label.
type Collection struct {
	Title string `json:"title"`
	Href  string `json:"href"`
}

// DiscoveryInput is the (empty) input shape huma binds to. GET
// /adt-discovery takes no body, no query, and no path parameters; the
// destination name and SAP path are baked into the handler. Keeping
// the type makes the OpenAPI spec generation trivial and matches
// huma's handler signature.
type DiscoveryInput struct{}

// DiscoveryOutput wraps the JSON body huma writes to the client. The
// embedded `Body` field is huma's convention for "this is the response
// payload, not a header". The OpenAPI schema is derived from
// Response's struct tags — no annotation comments, no manual spec.
type DiscoveryOutput struct {
	Body Response
}

// Register attaches GET /adt-discovery to the huma API. The
// destination name and SAP path are closed over in the handler so the
// route is not path-parameterised — that's the constrained-proxy
// pattern. huma generates the OpenAPI operation, request/response
// schemas, and the interactive docs entry from the function signature
// alone.
func Register(api huma.API, svc btpingo.OnPremCaller) {
	huma.Register(api, huma.Operation{
		OperationID: "adt-discovery",
		Method:      http.MethodGet,
		Path:        "/adt-discovery",
		Summary:     "List ADT workspaces and collections",
		Description: "Calls SAP's /sap/bc/adt/discovery on the configured " +
			"destination, parses the ATOM service document, and returns a " +
			"compact typed JSON view of workspaces + their collections.",
		Tags: []string{"adt"},
	}, Handler(svc))
}

// Handler calls the configured destination's /sap/bc/adt/discovery,
// parses the ATOM service XML, and returns a compact typed JSON view.
// Fatal on XML parse failure — a well-formed SAP response is a
// prerequisite for the three-leg call to be considered working at
// all. Errors surface as btpingo.ErrorEnvelope via humapingo.Error
// (502 upstream_unreachable, 504 upstream_timeout, or 503
// sap_logon_rejected while the logon breaker refuses calls; a client
// that hung up is logged at INFO and answered 499), with request_id read from ctx; the SAP-side
// Go error is logged for operator-side context, never sent.
//
// Requires humapingo.Install() before the API is built (cmd/server's
// buildRouter does it); without it huma's own errors, such as a 422
// on a bad parameter, stay RFC 9457 problem+json without request_id.
func Handler(svc btpingo.OnPremCaller) func(context.Context, *DiscoveryInput) (*DiscoveryOutput, error) {
	return func(ctx context.Context, _ *DiscoveryInput) (*DiscoveryOutput, error) {
		resp, err := svc.CallOnPremise(ctx,
			destinationName, http.MethodGet, sapPath,
			http.Header{"Accept": []string{"application/atomsvc+xml"}}, nil)
		if err != nil {
			// Never put err's text into the response: it can carry
			// hostnames and SAP internals. Log the raw err server-side
			// (operator context); surface only the safe, classified
			// detail (client contract). The kind also lands in slog so
			// operators can grep / aggregate by it.
			//
			// A client that hung up is not an upstream failure: one INFO
			// line, no ERROR, no 502. IsClientGone needs BOTH a Canceled
			// error and the request's own cancelled context, so a Canceled
			// from SAP with the caller still connected stays an error.
			if btpingo.IsClientGone(ctx, err) {
				slog.InfoContext(ctx, "client disconnected",
					"request_id", btpingo.RequestIDFromContext(ctx), "err", err)
				return nil, humapingo.Error(ctx, btpingo.StatusClientClosedRequest,
					codeClientClosedRequest, "client closed request")
			}
			kind, detail := btpingo.ClassifyOnPremError(err)
			slog.ErrorContext(ctx, "adt-discovery on-premise call failed",
				"kind", kind, "err", err)
			if kind == btpingo.OnPremFailureTimeout {
				// SAP is slow, not down: 504 with its own code so a
				// client can tell the two apart.
				return nil, humapingo.Error(ctx, http.StatusGatewayTimeout,
					codeUpstreamTimeout, detail)
			}
			if kind == btpingo.OnPremFailureLogonRejected {
				// The logon breaker refused the call: SAP rejected the
				// destination user's logon and nothing was sent. 503
				// with its own code, because the remedy is an operator
				// fixing the destination, not a client retry.
				return nil, humapingo.Error(ctx, http.StatusServiceUnavailable,
					btpingo.CodeSAPLogonRejected, detail)
			}
			return nil, humapingo.Error(ctx, http.StatusBadGateway,
				btpingo.CodeUpstreamUnreachable, detail)
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			slog.ErrorContext(ctx, "adt-discovery on-premise non-2xx",
				"status", resp.StatusCode)
			return nil, humapingo.Error(ctx, http.StatusBadGateway,
				btpingo.CodeUpstreamUnreachable, btpingo.OnPremNon2xxDetail(resp.StatusCode))
		}

		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			slog.ErrorContext(ctx, "adt-discovery body read failed", "err", err)
			return nil, humapingo.Error(ctx, http.StatusBadGateway,
				btpingo.CodeUpstreamUnreachable, "reading on-premise response body failed")
		}

		var svcDoc atomService
		if err := xml.Unmarshal(raw, &svcDoc); err != nil {
			slog.ErrorContext(ctx, "adt-discovery xml parse failed", "err", err)
			return nil, humapingo.Error(ctx, http.StatusBadGateway,
				btpingo.CodeUpstreamUnreachable, "parsing on-premise ATOM service document failed")
		}

		return &DiscoveryOutput{Body: toResponse(svcDoc)}, nil
	}
}

// Probe is the readiness probe cmd/server hands to btpingo.NewReadiness:
// the same cheap GET as Handler, on the same destination, answering nil
// on a 2xx. It proves the whole chain (Destination service,
// Connectivity proxy, Cloud Connector, SAP logon) without parsing the
// body.
//
// Pick a probe target that is cheap, read-only and allowed for the
// destination's user; in your own ABAP API that is usually a small
// GET such as /system (see docs/abap-backend-playbook.md). The probe
// goes through the same svc as the handlers, so with a logon breaker
// installed it is counted and paused like any other call.
func Probe(svc btpingo.OnPremCaller) func(context.Context) error {
	return func(ctx context.Context) error {
		resp, err := svc.CallOnPremise(ctx, destinationName, http.MethodGet, sapPath,
			http.Header{"Accept": []string{"application/atomsvc+xml"}}, nil)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return errors.New(btpingo.OnPremNon2xxDetail(resp.StatusCode))
		}
		return nil
	}
}

// atomService mirrors the bits of ATOM/app we care about. SAP's
// response has many more fields (category scheme, accept-types,
// templateLinks, …) which are intentionally not decoded — we only
// need the workspace titles and their collections' title + href.
//
// Local-name XML matching (no namespace URI in the tags) follows
// adtler's (github.com/Hochfrequenz/adtler, MIT) approach: SAP
// sends namespace-prefixed elements (app:workspace, atom:title,
// …) and Go's encoding/xml matches on local name when no
// namespace URI is given, which works across SAP's actual shape.
type atomService struct {
	XMLName    xml.Name        `xml:"service"`
	Workspaces []atomWorkspace `xml:"workspace"`
}

type atomWorkspace struct {
	Title       string           `xml:"title"`
	Collections []atomCollection `xml:"collection"`
}

type atomCollection struct {
	Href  string `xml:"href,attr"`
	Title string `xml:"title"`
}

func toResponse(s atomService) Response {
	out := Response{Workspaces: make([]Workspace, 0, len(s.Workspaces))}
	for _, w := range s.Workspaces {
		cols := make([]Collection, 0, len(w.Collections))
		for _, c := range w.Collections {
			cols = append(cols, Collection{Title: c.Title, Href: c.Href})
		}
		out.Workspaces = append(out.Workspaces, Workspace{
			Title:       w.Title,
			Collections: cols,
		})
	}
	return out
}
