// Package adtcheckrun is the POST-side showcase for the constrained
// proxy pattern. It accepts a typed JSON request, runs an ADT syntax
// check against the configured destination (via the CSRF-aware
// CallOnPremiseMutating), parses SAP's XML response into typed
// structs, and returns a typed JSON response. The caller never sees
// XML even though the SAP-side protocol is XML end-to-end.
//
// Template discipline kept across this handler:
//
//   - btpingo.OnPremMutator dependency, not concrete Service type —
//     handler tests use a one-method fake. CSRF handshake is the
//     Service's concern, tested in btpingo's service_csrf_test.go.
//   - Destination + SAP path hard-coded at Register time — no
//     path or destination injection.
//   - huma schema tags on ObjectURI keep a malformed request from ever
//     reaching SAP (422), and land in the published OpenAPI document.
//   - It is a huma route like every /api route, so the document describes
//     it. The caller's user name reaches it through the request context
//     (internal/caller), not through the gin context.
//   - Input JSON → internal XML (built via struct marshalling, not
//     string concatenation) → SAP → response XML → typed Go structs
//     → output JSON. The caller boundary is JSON in both directions.
//
// The XML-side types are adapted from
// github.com/Hochfrequenz/adtler (MIT) — specifically adtler's
// `adt/adtxml/syntaxcheck.go`. We vendor rather than import because
// the template deliberately has zero external BTP-specific deps.
package adtcheckrun

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/hochfrequenz/btpingo"
	"github.com/hochfrequenz/btpingo/humapingo"

	"github.com/hochfrequenz/go-sap-btp-cf-template/internal/caller"
)

// CheckRunRequest is the typed view of the JSON body. The ObjectURI tag
// keeps a malformed path from ever reaching SAP.
type CheckRunRequest struct {
	// ObjectURI is the ADT URI of the object to check, e.g.
	// `/sap/bc/adt/oo/classes/cl_abap_syntax/source/main`.
	// Required and must be an ADT-shaped path.
	//
	// The pattern is ECMA-262, anchored with ^ and $ (README §"gin and
	// huma validate with different tags").
	ObjectURI string `json:"object_uri" required:"true" pattern:"^/sap/bc/adt/.+$" maxLength:"512" doc:"ADT URI of the object to check" example:"/sap/bc/adt/oo/classes/cl_abap_syntax/source/main"`
}

// Input is the huma input: the JSON body.
type Input struct {
	Body CheckRunRequest
}

// Output is the huma output: huma reads Body for the JSON payload.
type Output struct {
	Body CheckRunResponse
}

// CheckRunResponse is the typed JSON view of SAP's checkrun reply. The
// internal XML shape is decoded first, then translated to this flat
// JSON-friendly structure. Adtler's original struct has a `URI`
// on CheckMessage that carries encoded `#start=line,col`; the
// translation step below decodes that into line/column integers so
// callers don't have to parse fragment-strings.
type CheckRunResponse struct {
	Reports []Report `json:"reports"`
}

// Report is one per object being checked. Status is typically
// "notProcessed" (object not found), "processed" (ran to completion),
// or "processedWithErrors".
type Report struct {
	Reporter      string    `json:"reporter"`
	TriggeringURI string    `json:"triggering_uri"`
	Status        string    `json:"status"`
	StatusText    string    `json:"status_text,omitempty"`
	Messages      []Message `json:"messages"`
}

// Message is one issue the checker produced. Type is "E" (error),
// "W" (warning), "I" (informational), "S" (status). Line + Column
// come from decoding the SAP URI's `#start=line,col` fragment.
type Message struct {
	Type      string `json:"type"`
	ShortText string `json:"short_text"`
	URI       string `json:"uri"`
	Line      int    `json:"line,omitempty"`
	Column    int    `json:"column,omitempty"`
}

// JWT-guarded /api group. The destination name and SAP path are closed over
// in the handler: this is a constrained-proxy route, not a transparent one.
func Register(api huma.API, svc btpingo.OnPremMutator, destination string) {
	huma.Register(api, huma.Operation{
		OperationID: "adt-checkrun",
		Method:      http.MethodPost,
		Path:        "/adt-checkrun",
		Summary:     "Run an ADT syntax check on one object",
		Description: "Posts a check-run request for the given ADT object URI to SAP and " +
			"returns the reports and messages as typed JSON.",
		Tags: []string{"adt"},
	}, Handler(svc, destination))
}

// codeUpstreamTimeout is this template's own code for an on-premise call
// that ran into its deadline: SAP is slow, not down. btpingo has no
// built-in code for it (README: declare your own ErrorCode constants).
// Declared per example on purpose: examples are deletable and self-contained.
const codeUpstreamTimeout btpingo.ErrorCode = "upstream_timeout"

// codeClientClosedRequest labels the 499 answer for a client that went
// away. Nobody reads it; it exists so the access log shows 499, not 502.
const codeClientClosedRequest btpingo.ErrorCode = "client_closed_request"

// Handler runs the POST demo. Flow:
//
//  1. huma validates the JSON Request against its schema tags.
//  2. Build the internal XML payload SAP's checkrun expects.
//  3. Call svc.CallOnPremiseMutating, which runs the CSRF dance.
//  4. Read the SAP XML response and decode into CheckRunReports.
//  5. Translate to the JSON-shaped CheckRunResponse and return.
//
// Errors are btpingo.ErrorEnvelope via humapingo.Error (never the raw Go
// error): 503 sap_logon_rejected, 504 upstream_timeout, 502
// upstream_unreachable; a client that hung up is logged at INFO and
// answered 499.
func Handler(svc btpingo.OnPremMutator, destination string) func(context.Context, *Input) (*Output, error) {
	// The SAP path /sap/bc/adt/checkruns is standard across any
	// ADT-enabled S/4 system and rarely needs changing. The destination
	// name comes from SAP_DESTINATION, not from a constant here.
	const sapPath = "/sap/bc/adt/checkruns"

	return func(ctx context.Context, in *Input) (*Output, error) {
		slog.InfoContext(ctx, "adt check-run requested",
			"user", caller.UserName(ctx), "object", in.Body.ObjectURI)

		body := buildCheckRunXML(in.Body.ObjectURI)
		headers := http.Header{
			"Content-Type": []string{"application/vnd.sap.adt.checkobjects+xml"},
			"Accept":       []string{"application/vnd.sap.adt.checkmessages+xml"},
		}

		resp, err := svc.CallOnPremiseMutating(
			ctx,
			destination,
			http.MethodPost,
			sapPath,
			headers,
			bytes.NewReader(body),
		)
		if err != nil {
			// A client that hung up is not an upstream failure: one INFO
			// line, no ERROR, no 502.
			if btpingo.IsClientGone(ctx, err) {
				slog.InfoContext(ctx, "client disconnected",
					"request_id", btpingo.RequestIDFromContext(ctx), "err", err)
				return nil, humapingo.Error(ctx, btpingo.StatusClientClosedRequest,
					codeClientClosedRequest, "client closed request")
			}
			kind, detail := btpingo.ClassifyOnPremError(err)
			slog.ErrorContext(ctx, "adt-checkrun on-premise call failed", "kind", kind, "err", err)
			switch kind {
			case btpingo.OnPremFailureLogonRejected:
				// The logon breaker refused the call: SAP rejected the
				// destination user's logon and nothing was sent. 503 with
				// its own code, because the remedy is an operator fixing
				// the destination, not a client retry.
				return nil, humapingo.Error(ctx, http.StatusServiceUnavailable,
					btpingo.CodeSAPLogonRejected, detail)
			case btpingo.OnPremFailureTimeout:
				// SAP is slow, not down: 504 with its own code.
				return nil, humapingo.Error(ctx, http.StatusGatewayTimeout,
					codeUpstreamTimeout, detail)
			}
			return nil, humapingo.Error(ctx, http.StatusBadGateway,
				btpingo.CodeUpstreamUnreachable, "on-premise call failed")
		}
		defer func() { _ = resp.Body.Close() }()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			slog.ErrorContext(ctx, "adt-checkrun on-premise non-2xx", "status", resp.StatusCode)
			return nil, humapingo.Error(ctx, http.StatusBadGateway,
				btpingo.CodeUpstreamUnreachable, btpingo.OnPremNon2xxDetail(resp.StatusCode))
		}

		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			slog.ErrorContext(ctx, "adt-checkrun body read failed", "err", err)
			return nil, humapingo.Error(ctx, http.StatusBadGateway,
				btpingo.CodeUpstreamUnreachable, "reading on-premise response body failed")
		}

		var reports checkRunReports
		if err := xml.Unmarshal(raw, &reports); err != nil {
			slog.ErrorContext(ctx, "adt-checkrun xml parse failed", "err", err)
			return nil, humapingo.Error(ctx, http.StatusBadGateway,
				btpingo.CodeUpstreamUnreachable, "parsing on-premise check-run response failed")
		}

		return &Output{Body: toResponse(reports)}, nil
	}
}

// buildCheckRunXML returns the check-run request body naming a
// single object. The exact shape is documented in SAP Note 1922353
// and in adtler's source.
func buildCheckRunXML(objectURI string) []byte {
	// Single-object checkrun payload. maximumVerdicts caps how many
	// issues SAP returns per object.
	return []byte(
		`<?xml version="1.0" encoding="UTF-8"?>` +
			`<chkrun:checkObjectList xmlns:chkrun="http://www.sap.com/adt/checkrun" chkrun:maximumVerdicts="100">` +
			`<chkrun:checkObject adtcore:uri="` + xmlEscape(objectURI) + `" chkrun:version="active" xmlns:adtcore="http://www.sap.com/adt/core"/>` +
			`</chkrun:checkObjectList>`)
}

// xmlEscape escapes a string for use as an XML attribute value.
// objectURI is validated by the struct tag to start with
// /sap/bc/adt/ but may still contain path segments that need
// escaping (e.g. angle brackets in method names). Using Go's
// encoding/xml for a single attribute is overkill; this covers
// the five XML-significant characters.
func xmlEscape(s string) string {
	r := strings.NewReplacer(
		`&`, `&amp;`,
		`<`, `&lt;`,
		`>`, `&gt;`,
		`"`, `&quot;`,
		`'`, `&apos;`,
	)
	return r.Replace(s)
}

// --- SAP-side XML types (adapted from github.com/Hochfrequenz/adtler, MIT) ---

// checkRunReports is the XML response from POST /sap/bc/adt/checkruns.
// Verified shape (adtler, 2026-03-24, S/4 on-prem).
type checkRunReports struct {
	XMLName xml.Name         `xml:"checkRunReports"`
	Reports []checkRunReport `xml:"checkReport"`
}

type checkRunReport struct {
	Reporter   string         `xml:"reporter,attr"`
	TriggerURI string         `xml:"triggeringUri,attr"`
	Status     string         `xml:"status,attr"`
	StatusText string         `xml:"statusText,attr"`
	Messages   []checkMessage `xml:"checkMessageList>checkMessage"`
}

type checkMessage struct {
	URI       string `xml:"uri,attr"`
	Type      string `xml:"type,attr"`
	ShortText string `xml:"shortText,attr"`
}

// parseMessagePosition extracts (line, column) from a checkMessage URI
// fragment of the form `.../source/main#start=42,5`. Returns zeros
// when the fragment is absent or malformed.
func parseMessagePosition(uri string) (int, int) {
	idx := strings.Index(uri, "#start=")
	if idx < 0 {
		return 0, 0
	}
	parts := strings.SplitN(uri[idx+len("#start="):], ",", 2)
	line, _ := strconv.Atoi(parts[0])
	col := 0
	if len(parts) == 2 {
		col, _ = strconv.Atoi(parts[1])
	}
	return line, col
}

func toResponse(r checkRunReports) CheckRunResponse {
	out := CheckRunResponse{Reports: make([]Report, 0, len(r.Reports))}
	for _, rep := range r.Reports {
		msgs := make([]Message, 0, len(rep.Messages))
		for _, m := range rep.Messages {
			line, col := parseMessagePosition(m.URI)
			msgs = append(msgs, Message{
				Type:      m.Type,
				ShortText: m.ShortText,
				URI:       m.URI,
				Line:      line,
				Column:    col,
			})
		}
		out.Reports = append(out.Reports, Report{
			Reporter:      rep.Reporter,
			TriggeringURI: rep.TriggerURI,
			Status:        rep.Status,
			StatusText:    rep.StatusText,
			Messages:      msgs,
		})
	}
	return out
}
