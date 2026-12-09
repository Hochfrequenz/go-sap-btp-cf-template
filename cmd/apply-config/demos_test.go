package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/corbym/gocrest/is"
	"github.com/corbym/gocrest/then"
)

// demoTree writes a minimal tree that looks like the template: the demo
// packages, the wiring and test files that the drop touches, one file it
// must leave alone.
func demoTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, content string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		then.AssertThat(t, os.MkdirAll(filepath.Dir(full), 0o755), is.Nil())
		then.AssertThat(t, os.WriteFile(full, []byte(content), 0o644), is.Nil())
	}
	write("examples/adtdiscovery/handler.go", "package adtdiscovery\n")
	write("examples/adtdiscovery/handler_test.go", "package adtdiscovery_test\n")
	write("examples/adtcheckrun/handler.go", "package adtcheckrun\n")
	write("examples/invoicesync/handler.go", "package invoicesync\n")
	write("cmd/server/demos.go", "package main\n\n// examples/adtdiscovery wiring\nvar real = true\n")
	write("cmd/server/demos_test.go", "package main\n\nvar demoRoutes = map[string]bool{\"GET /api/adt-discovery\": true}\n")
	write("cmd/server/demo_client_gone_test.go", "package main\n")
	write("cmd/server/demo_router_test.go", "package main\n")
	write("cmd/server/router_test.go", "package main\n")
	return dir
}

func exists(dir, rel string) bool {
	_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil
}

func Test_planDropDemos_DryRunPlansEverythingAndWritesNothing(t *testing.T) {
	dir := demoTree(t)
	plan, err := planDropDemos(dir, nil)
	then.AssertThat(t, err, is.Nil())

	var removed, replaced []string
	for _, p := range plan {
		if p.result.Removed {
			removed = append(removed, p.result.Path)
		} else if string(p.result.Before) != string(p.result.After) {
			replaced = append(replaced, p.result.Path)
		}
	}
	then.AssertThat(t, strings.Join(removed, ","), is.EqualTo(strings.Join([]string{
		"examples/adtdiscovery/handler.go", "examples/adtdiscovery/handler_test.go",
		"examples/adtcheckrun/handler.go",
		"cmd/server/demo_client_gone_test.go", "cmd/server/demo_router_test.go",
	}, ",")))
	then.AssertThat(t, len(replaced), is.EqualTo(2)) // demos.go, demos_test.go
	then.AssertThat(t, exists(dir, "examples/adtdiscovery/handler.go"), is.True())
}

func Test_Run_DropsDemosByDefault_AndIsIdempotent(t *testing.T) {
	dir := demoTree(t)
	writeMinimalForRun(t, dir)
	cfg := testConfig()

	res, err := Run(dir, cfg, false)
	then.AssertThat(t, err, is.Nil())
	then.AssertThat(t, res.HasChanges(), is.True())

	for _, gone := range []string{
		"examples/adtdiscovery", "examples/adtcheckrun",
		"cmd/server/demo_client_gone_test.go", "cmd/server/demo_router_test.go",
	} {
		then.AssertThat(t, exists(dir, gone), is.False())
	}
	// Untouched: the never-mounted example and an ordinary test file.
	then.AssertThat(t, exists(dir, "examples/invoicesync/handler.go"), is.True())
	then.AssertThat(t, exists(dir, "cmd/server/router_test.go"), is.True())

	demos, _ := os.ReadFile(filepath.Join(dir, "cmd/server/demos.go"))
	then.AssertThat(t, strings.Contains(string(demos), "func registerRoutes("), is.True())
	then.AssertThat(t, strings.Contains(string(demos), "var real"), is.False())
	routes, _ := os.ReadFile(filepath.Join(dir, "cmd/server/demos_test.go"))
	then.AssertThat(t, strings.Contains(string(routes), "map[string]bool{}"), is.True())

	// A second run reports no changes (this is what --check relies on).
	again, err := Run(dir, cfg, true)
	then.AssertThat(t, err, is.Nil())
	then.AssertThat(t, again.HasChanges(), is.False())
}

func Test_Run_KeepDemosLeavesThemAlone(t *testing.T) {
	dir := demoTree(t)
	writeMinimalForRun(t, dir)
	cfg := testConfig()
	cfg.KeepDemos = true

	_, err := Run(dir, cfg, false)
	then.AssertThat(t, err, is.Nil())
	then.AssertThat(t, exists(dir, "examples/adtdiscovery/handler.go"), is.True())
	then.AssertThat(t, exists(dir, "cmd/server/demo_client_gone_test.go"), is.True())
	demos, _ := os.ReadFile(filepath.Join(dir, "cmd/server/demos.go"))
	then.AssertThat(t, strings.Contains(string(demos), "var real"), is.True())
}

func Test_Run_DropDemosOnATreeWithoutDemosIsANoOp(t *testing.T) {
	dir := t.TempDir()
	writeMinimalForRun(t, dir)
	res, err := Run(dir, testConfig(), true)
	then.AssertThat(t, err, is.Nil())
	for _, rr := range res.Rewriters {
		then.AssertThat(t, strings.HasPrefix(rr.Name, "drop demo"), is.False())
	}
}

// A fork that put its own routes into the stubbed demos.go must keep them
// when it re-runs apply-config (for example after editing config.yml).
func Test_Run_KeepsAForksOwnRoutesInTheStubbedFiles(t *testing.T) {
	dir := demoTree(t)
	writeMinimalForRun(t, dir)
	_, err := Run(dir, testConfig(), false)
	then.AssertThat(t, err, is.Nil())

	mine := "package main\n\n// my routes\nfunc registerRoutes() {}\n"
	then.AssertThat(t, os.WriteFile(filepath.Join(dir, "cmd/server/demos.go"), []byte(mine), 0o644), is.Nil())
	mineTest := "package main\n\nvar demoRoutes = map[string]bool{\"GET /api/mine\": true}\n"
	then.AssertThat(t, os.WriteFile(filepath.Join(dir, "cmd/server/demos_test.go"), []byte(mineTest), 0o644), is.Nil())

	res, err := Run(dir, testConfig(), false)
	then.AssertThat(t, err, is.Nil())
	then.AssertThat(t, res.HasChanges(), is.False())
	got, _ := os.ReadFile(filepath.Join(dir, "cmd/server/demos.go"))
	then.AssertThat(t, string(got), is.EqualTo(mine))
	gotTest, _ := os.ReadFile(filepath.Join(dir, "cmd/server/demos_test.go"))
	then.AssertThat(t, string(gotTest), is.EqualTo(mineTest))
}

// The stubs are Go source embedded in a string: pin the parts a fork
// relies on, since only the smoke job in template-guards.yml compiles them.
func Test_demosStub_HasTheFunctionsMainGoCalls(t *testing.T) {
	for _, want := range []string{"func registerRoutes(", "func readinessProbe(", `"/sap/bc/ping"`} {
		then.AssertThat(t, strings.Contains(demosStub, want), is.True())
	}
	then.AssertThat(t, strings.Contains(demosTestStub, "var demoRoutes = map[string]bool{}"), is.True())
	// A stub must not contain its own marker, or every run would replace it again.
	for _, ds := range demoStubs {
		then.AssertThat(t, strings.Contains(ds.stub, ds.marker), is.False())
	}
}

// writeMinimalForRun adds the files Run's single-file rewriters require.
func writeMinimalForRun(t *testing.T, dir string) {
	t.Helper()
	write := func(rel, content string) {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		then.AssertThat(t, os.MkdirAll(filepath.Dir(full), 0o755), is.Nil())
		then.AssertThat(t, os.WriteFile(full, []byte(content), 0o644), is.Nil())
	}
	write("go.mod", "module github.com/hochfrequenz/mwe\n\ngo 1.27\n")
	write("manifest.yml", "applications:\n  - name: foo\n    services:\n      - go-xsuaa\n      - go-dest\n      - go-cc\n  - name: foo-approuter\n    services:\n      - go-xsuaa\n")
	write("xs-security.json", `{"xsappname":"go-btp-mwe"}`)
	write("vars.example.yml", "backend-host: go-btp-mwe\ndomain: cfapps.eu10.hana.ondemand.com\n")
	write("web/package.json", `{"name":"go-btp-mwe-web"}`)
	write(".github/workflows/deploy.yml", "env:\n  CF_API: x\n  CF_ORG: x\n  CF_SPACE: x\n  BACKEND_HOST: x\n  DOMAIN: x\n")
	write("scripts/smoke-btp.py", "DEFAULT_APP = \"go-btp-mwe\"\n")
	write("cmd/server/main.go", "package main\n\nfunc openAPIConfig() {\n	cfg := huma.DefaultConfig(\"Go SAP BTP CF Template\", openAPIVersion())\n	_ = cfg\n}\n")
}
