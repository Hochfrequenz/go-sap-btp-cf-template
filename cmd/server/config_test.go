package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/corbym/gocrest/is"
	"github.com/corbym/gocrest/then"

	"github.com/hochfrequenz/btpingo"
)

// testDestination is an arbitrary destination name; the router takes it as a
// parameter (SAP_DESTINATION in production).
const testDestination = "SAPTEST"

// env turns a map into the getenv LoadConfig takes, so no test touches
// the process environment.
func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func Test_LoadConfig_DestinationIsRequired(t *testing.T) {
	_, err := LoadConfig(env(map[string]string{}))
	then.AssertThat(t, err, is.Not(is.Nil()))
	then.AssertThat(t, strings.Contains(err.Error(), "SAP_DESTINATION is required"), is.True())
}

func Test_LoadConfig_ClientIsOptional(t *testing.T) {
	cfg, err := LoadConfig(env(map[string]string{"SAP_DESTINATION": "SYS1"}))
	then.AssertThat(t, err, is.Nil())
	then.AssertThat(t, cfg, is.EqualTo(Config{Destination: "SYS1"}))
}

// A client that appears in no other fixture, and one with a leading
// zero that a numeric parse would eat.
func Test_LoadConfig_ValidClientIsKeptAsText(t *testing.T) {
	for _, c := range []string{"417", "010", "000"} {
		cfg, err := LoadConfig(env(map[string]string{"SAP_DESTINATION": "SYS1", "SAP_CLIENT": c}))
		then.AssertThat(t, err, is.Nil())
		then.AssertThat(t, cfg.SAPClient, is.EqualTo(c))
	}
}

// Near misses must be refused: each would otherwise surface later as an
// opaque 401 from SAP.
func Test_LoadConfig_RefusesMalformedClient(t *testing.T) {
	for _, c := range []string{"1", "12", "1234", "abc", "1a1", " 12", "12 ", "١٢٣"} {
		_, err := LoadConfig(env(map[string]string{"SAP_DESTINATION": "SYS1", "SAP_CLIENT": c}))
		then.AssertThat(t, err, is.Not(is.Nil()))
		then.AssertThat(t, strings.Contains(err.Error(), "SAP_CLIENT must be exactly three digits"), is.True())
	}
}

func Test_LoadConfig_RefusesDestinationWithWhitespace(t *testing.T) {
	for _, d := range []string{" SYS1", "SYS1\n", "SYS1 ", "  "} {
		_, err := LoadConfig(env(map[string]string{"SAP_DESTINATION": d}))
		then.AssertThat(t, err, is.Not(is.Nil()))
	}
}

// Every problem in one message: an operator fixes the manifest once.
func Test_LoadConfig_ReportsEveryProblemAtOnce(t *testing.T) {
	_, err := LoadConfig(env(map[string]string{"SAP_CLIENT": "abc"}))
	then.AssertThat(t, err, is.Not(is.Nil()))
	msg := err.Error()
	then.AssertThat(t, strings.Contains(msg, "SAP_DESTINATION"), is.True())
	then.AssertThat(t, strings.Contains(msg, "SAP_CLIENT"), is.True())
}

// serviceOptions must apply WithSAPClient exactly when a client is set.
// btpingo makes a CSRF fetch path that already carries a sap-client a
// startup error once a client is configured, which is how this test sees
// the option without a network. It cannot see that the client is sent on
// the wire; btpingo's own tests cover that.
func Test_serviceOptions_AppliesTheClientOnlyWhenSet(t *testing.T) {
	envStub := &btpingo.Env{Dest: &btpingo.DestCredentials{}, Conn: &btpingo.ConnCredentials{OnPremiseProxyHost: "127.0.0.1", OnPremiseProxyPort: "20003"}}
	conflicting := btpingo.WithCSRFFetchPath("/probe?sap-client=999")

	with := append(serviceOptions(Config{Destination: "SYS1", SAPClient: "417"}, nil), conflicting)
	_, err := btpingo.NewService(envStub, with...)
	then.AssertThat(t, errors.Is(err, btpingo.ErrSAPClientConflict), is.True())

	without := append(serviceOptions(Config{Destination: "SYS1"}, nil), conflicting)
	_, err = btpingo.NewService(envStub, without...)
	then.AssertThat(t, err, is.Nil())
}

func Test_LoadConfig_RequiredScopeIsOptionalAndOneToken(t *testing.T) {
	cfg, err := LoadConfig(env(map[string]string{"SAP_DESTINATION": "SYS1"}))
	then.AssertThat(t, err, is.Nil())
	then.AssertThat(t, cfg.RequiredScope, is.EqualTo(""))

	cfg, err = LoadConfig(env(map[string]string{"SAP_DESTINATION": "SYS1", "XSUAA_REQUIRED_SCOPE": "app!t1.User"}))
	then.AssertThat(t, err, is.Nil())
	then.AssertThat(t, cfg.RequiredScope, is.EqualTo("app!t1.User"))

	for _, bad := range []string{" app!t1.User", "app!t1.User\n", "app !t1.User", "a\tb", "a\vb", "a\fb"} {
		_, err = LoadConfig(env(map[string]string{"SAP_DESTINATION": "SYS1", "XSUAA_REQUIRED_SCOPE": bad}))
		then.AssertThat(t, err, is.Not(is.Nil()))
		then.AssertThat(t, strings.Contains(err.Error(), "XSUAA_REQUIRED_SCOPE"), is.True())
	}
}
