package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// --- demo-route walker ---------------------------------------------------
//
// The template mounts two demo routes (GET /api/adt-discovery, POST
// /api/adt-checkrun) and probes /readyz through one of them. A fork that
// does not want them used to remove them by hand, and missing one of the
// several edits produced a red CI run that did not obviously relate to the
// removal. By default apply-config now does all of them; --keep-demos
// leaves the tree as it is.
//
// What "dropping" means, all of it by file, nothing by line editing of Go:
//
//   - examples/adtdiscovery and examples/adtcheckrun are deleted
//     (examples/invoicesync is never mounted and stays as a crib-sheet);
//   - cmd/server/demos.go and cmd/server/demos_test.go, the one place the
//     routes, the readiness probe and the allow-list entries live, are
//     replaced by stubs: no routes, and a probe of SAP's standard ping
//     service;
//   - cmd/server/demo_*_test.go, the tests that need a demo route behind
//     them, are deleted;
//
// Every step acts only on what exists, so a second run, or a run on a
// tree that never had the demos, plans nothing.

// demoDirs are deleted recursively.
var demoDirs = []string{"examples/adtdiscovery", "examples/adtcheckrun"}

// demoGlobs are deleted file by file.
var demoGlobs = []string{"cmd/server/demo_*_test.go"}

// demoStubs replace a file, only if it exists AND still holds the
// template's demo content (the marker substring). A fork that has put its
// own routes into the stubbed file keeps them on every later run.
var demoStubs = []struct {
	path, marker, stub string
}{
	{"cmd/server/demos.go", "examples/adtdiscovery", demosStub},
	{"cmd/server/demos_test.go", "GET /api/adt-discovery", demosTestStub},
}

// planDropDemos returns the plan for dropping the demos. overrides carries
// earlier phases' planned content (keyed by absolute path), as for the
// other walkers.
func planDropDemos(root string, overrides map[string][]byte) ([]pending, error) {
	var out []pending

	for _, dir := range demoDirs {
		abs := filepath.Join(root, filepath.FromSlash(dir))
		err := filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			out = append(out, removalOf(root, p, "drop demo example"))
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("walk %s: %w", dir, err)
		}
	}

	for _, glob := range demoGlobs {
		matches, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(glob)))
		if err != nil {
			return nil, err
		}
		sort.Strings(matches)
		for _, m := range matches {
			out = append(out, removalOf(root, m, "drop demo test"))
		}
	}

	for _, ds := range demoStubs {
		abs := filepath.Join(root, filepath.FromSlash(ds.path))
		old, err := readWithOverride(abs, overrides)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !strings.Contains(string(old), ds.marker) {
			continue // already stubbed, or the fork's own content: leave it
		}
		out = append(out, pending{absPath: abs, result: RewriterResult{
			Name: "drop demo wiring", Path: ds.path, Before: old, After: []byte(ds.stub),
		}})
	}

	return out, nil
}

func removalOf(root, abs, name string) pending {
	old, _ := os.ReadFile(abs)
	rel, _ := filepath.Rel(root, abs)
	return pending{absPath: abs, result: RewriterResult{
		Name: name, Path: filepath.ToSlash(rel), Before: old, Removed: true,
	}}
}

// pruneEmptyDemoDirs removes the demo directories (and their empty
// subdirectories) once their files are gone. Best effort: a directory
// that still holds something is left alone.
func pruneEmptyDemoDirs(root string) {
	for _, dir := range demoDirs {
		abs := filepath.Join(root, filepath.FromSlash(dir))
		var dirs []string
		_ = filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				dirs = append(dirs, p)
			}
			return nil
		})
		for i := len(dirs) - 1; i >= 0; i-- {
			_ = os.Remove(dirs[i]) // fails, harmlessly, unless empty
		}
	}
}

// demosStub is cmd/server/demos.go without demo routes. The readiness
// probe asks SAP's standard authenticated ping service. That the service
// exists and answers a logged-on user with 200 on a system is reasoned from
// SAP's documentation, not measured here: replace it with the cheapest
// read-only GET of your own backend.
var demosStub = strings.Join([]string{
	`package main`,
	``,
	`import (`,
	`	"context"`,
	`	"errors"`,
	`	"io"`,
	`	"net/http"`,
	``,
	`	"github.com/danielgtaylor/huma/v2"`,
	`	"github.com/gin-gonic/gin"`,
	``,
	`	"github.com/hochfrequenz/btpingo"`,
	`)`,
	``,
	`// registerRoutes mounts your routes. hapi is the huma API on the`,
	`// JWT-guarded /api group, api that group itself. apply-config dropped the`,
	`// template's demo routes; see README §"Adding your service" for how to`,
	`// add one, and add its entry to the allow-list in router_test.go.`,
	`func registerRoutes(hapi huma.API, api *gin.RouterGroup, caller btpingo.OnPremCaller, mutator btpingo.OnPremMutator, destination string) {`,
	`}`,
	``,
	`// readinessPath is the one SAP path /readyz asks. FORK: replace it with`,
	`// the cheapest read-only GET of your own backend (README §"Readiness").`,
	`const readinessPath = "/sap/bc/ping"`,
	``,
	`// readinessProbe is the /readyz probe: the cheapest read-only call that`,
	`// goes through the whole on-prem chain (Destination service, Cloud`,
	`// Connector, SAP logon).`,
	`func readinessProbe(caller btpingo.OnPremCaller, destination string) func(context.Context) error {`,
	`	return func(ctx context.Context) error {`,
	`		resp, err := caller.CallOnPremise(ctx, destination, http.MethodGet, readinessPath, nil, nil)`,
	`		if err != nil {`,
	`			return err`,
	`		}`,
	`		defer func() { _ = resp.Body.Close() }()`,
	`		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))`,
	`		if resp.StatusCode < 200 || resp.StatusCode >= 300 {`,
	`			return errors.New(btpingo.OnPremNon2xxDetail(resp.StatusCode))`,
	`		}`,
	`		return nil`,
	`	}`,
	`}`,
	``,
}, "\n")

// demosTestStub is cmd/server/demos_test.go without demo routes.
var demosTestStub = strings.Join([]string{
	`package main`,
	``,
	`// demoRoutes are routes added to Test_RouterAllowList's allow-list. There`,
	`// are none: apply-config dropped the template's demo routes. Add yours`,
	`// here or to the allow-list in router_test.go.`,
	`var demoRoutes = map[string]bool{}`,
	``,
}, "\n")
