package main

import (
	"errors"
	"fmt"
	"strings"
)

// Config is the deployment-specific runtime configuration: the part of
// the setup that differs between two deployments of the same binary
// (see README §"Runtime configuration").
// Everything CF supplies on its own (VCAP_SERVICES, PORT) is read where
// it is used.
type Config struct {
	// Destination is the BTP Destination name every on-prem call goes
	// through, and therefore which SAP system this deployment talks to.
	// From SAP_DESTINATION; required.
	Destination string

	// SAPClient is the SAP client (Mandant), exactly three digits, sent
	// as sap-client on every call to Destination. From SAP_CLIENT;
	// OPTIONAL. Empty means no sap-client is sent and the system's
	// default client decides (the ICF node's logon data, otherwise
	// login/system_client). Keep it as text: "010" keeps its zero.
	SAPClient string

	// RequiredScope, when non-empty, is a qualified XSUAA scope every /api
	// route requires (ginpingo.RequireScope, directly after the JWT
	// middleware). From XSUAA_REQUIRED_SCOPE; OPTIONAL, and OFF when
	// empty: with it unset every valid token of the bound XSUAA instance
	// reaches the routes, whatever role collections it carries. The value is
	// the qualified name as it appears in a token's scope claim, for example
	// "go-btp-mwe!t1234.User", never the bare "User".
	RequiredScope string
}

// LoadConfig reads the configuration through getenv (never os.Getenv
// directly, so tests pass a map instead of mutating process-global
// state). It validates everything and reports every problem in ONE
// error, so an operator fixes the manifest once instead of once per
// restart.
func LoadConfig(getenv func(string) string) (Config, error) {
	cfg := Config{
		Destination: getenv("SAP_DESTINATION"),
		SAPClient:   getenv("SAP_CLIENT"),

		RequiredScope: getenv("XSUAA_REQUIRED_SCOPE"),
	}
	var problems []string

	// Exactly as typed: a name with a stray space or newline (a common
	// result of pasting into a CF variable) would be "destination not
	// found" at the first call, far from its cause.
	switch {
	case cfg.Destination == "":
		problems = append(problems, "SAP_DESTINATION is required: it names the BTP Destination, and therefore which SAP system this deployment talks to")
	case strings.TrimSpace(cfg.Destination) != cfg.Destination:
		problems = append(problems, fmt.Sprintf("SAP_DESTINATION %q has leading or trailing whitespace", cfg.Destination))
	}

	// Optional, but when set it must be exactly three ASCII digits. A
	// lenient check would accept "100 " or "abc" and fail later as an
	// opaque 401 from SAP, the failure this validation exists to prevent.
	if c := cfg.SAPClient; c != "" && !isThreeDigits(c) {
		problems = append(problems, fmt.Sprintf("SAP_CLIENT must be exactly three digits when set (leave it unset to use the SAP system's default client), got %q", c))
	}

	// Optional and off when empty. When set it must be one token: a stray
	// space or newline pasted into a variable would otherwise make every
	// request answer 403, with a message that looks right.
	if sc := cfg.RequiredScope; sc != "" && (strings.TrimSpace(sc) != sc || strings.ContainsAny(sc, " \t\r\n")) {
		problems = append(problems, fmt.Sprintf("XSUAA_REQUIRED_SCOPE %q must be one qualified scope without whitespace, for example <xsappname>!t<tenant>.User (leave it unset to switch the scope check off)", sc))
	}

	if len(problems) > 0 {
		return Config{}, errors.New(strings.Join(problems, "; "))
	}
	return cfg, nil
}

func isThreeDigits(s string) bool {
	if len(s) != 3 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
