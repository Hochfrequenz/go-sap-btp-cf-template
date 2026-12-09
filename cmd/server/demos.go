package main

import (
	"context"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gin-gonic/gin"

	"github.com/hochfrequenz/btpingo"

	"github.com/hochfrequenz/go-sap-btp-cf-template/examples/adtcheckrun"
	"github.com/hochfrequenz/go-sap-btp-cf-template/examples/adtdiscovery"
)

// This file is the one place the template's demo routes are wired. A
// fork's `go run ./cmd/apply-config` replaces it with an empty
// registerRoutes (and deletes examples/adtdiscovery, examples/adtcheckrun
// and the demo_*_test.go files here) unless it is run with --keep-demos.
// Put your own routes into registerRoutes.

// registerRoutes mounts the demo routes. hapi is the huma API on the
// JWT-guarded /api group, api that group itself.
//
// Two constrained-proxy demos. Both are fully typed (JSON in, JSON out):
// SAP's XML is consumed and parsed inside the handler, never emitted at
// the client boundary:
//
//	GET  /api/adt-discovery  huma-style: typed Input/Output, appears in the OpenAPI spec.
//	POST /api/adt-checkrun   gin-style: raw c.ShouldBindJSON, does NOT appear in the OpenAPI spec.
func registerRoutes(hapi huma.API, api *gin.RouterGroup, caller btpingo.OnPremCaller, mutator btpingo.OnPremMutator, destination string) {
	adtdiscovery.Register(hapi, caller, destination)
	adtcheckrun.Register(api, mutator, destination)
}

// readinessProbe is the /readyz probe: the cheapest read-only call that
// goes through the whole on-prem chain (Destination service, Cloud
// Connector, SAP logon). A fork replaces it with a probe of its own
// backend, usually a small GET such as /system.
func readinessProbe(caller btpingo.OnPremCaller, destination string) func(context.Context) error {
	return adtdiscovery.Probe(caller, destination)
}
