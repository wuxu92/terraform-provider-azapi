package catalog_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
)

// TestEnforcedPluginsHaveAcceptanceSuites is the registration gate for
// acceptance coverage: every directory under services is a catalog.Services
// entry, the catalog registers exactly the plugins the services declare, and
// a service with an enforced plugin has a TestPluginCoverage that passes all
// of its Plugins() to acceptance.RequireCoverage, which in turn requires a
// suite for each one.
func TestEnforcedPluginsHaveAcceptanceSuites(t *testing.T) {
	entries, err := os.ReadDir("../services")
	if err != nil {
		t.Fatal(err)
	}
	var dirs, names []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	for _, s := range catalog.Services {
		names = append(names, s.Name)
		if !slices.Contains(dirs, s.Name) {
			t.Errorf("catalog.Services names %s, which is not a directory under services/", s.Name)
		}
	}
	for _, dir := range dirs {
		if !slices.Contains(names, dir) {
			t.Errorf("services/%s is not in catalog.Services", dir)
		}
	}

	// A declaration compiles to one plugin per range its Versioned sets mark
	// out, so the plugins are compared by type and range, not counted.
	var declared []string
	for _, s := range catalog.Services {
		r, err := plugins.NewRegistry(s.Plugins...)
		if err != nil {
			t.Fatalf("services/%s: %v", s.Name, err)
		}
		declared = append(declared, keys(r.Plugins())...)
	}
	registered := keys(catalog.Registry.Plugins())
	slices.Sort(declared)
	slices.Sort(registered)
	if !slices.Equal(declared, registered) {
		t.Errorf("the catalog registers %v, but the services declare %v", registered, declared)
	}

	for _, s := range catalog.Services {
		if slices.ContainsFunc(s.Plugins, func(p plugins.Plugin) bool { return p.Enforce }) {
			checkCoverageTest(t, s.Name)
		}
	}
}

// keys names each compiled plugin by its type and range.
func keys(ps []*plugins.Plugin) []string {
	var out []string
	for _, p := range ps {
		out = append(out, strings.ToLower(p.Type)+" "+p.Versions.String())
	}
	return out
}

// checkCoverageTest requires the tests of service name to be an external test
// package with TestPluginCoverage calling
// acceptance.RequireCoverage(t, <name>.Plugins(), ...).
func checkCoverageTest(t *testing.T, name string) {
	t.Helper()
	dir := filepath.Join("..", "services", name)
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	fset := token.NewFileSet()
	for _, path := range files {
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != name+"_test" {
			t.Errorf("%s: package %s: the tests of a service with an enforced plugin are acceptance tests, in package %s_test",
				path, f.Name.Name, name)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "TestPluginCoverage" || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && isSelector(call.Fun, "acceptance", "RequireCoverage") &&
					len(call.Args) >= 2 && isPluginsCall(call.Args[1], name) {
					found = true
				}
				return true
			})
		}
	}
	if !found {
		t.Errorf("services/%s has an enforced plugin but no TestPluginCoverage calling acceptance.RequireCoverage(t, %s.Plugins(), ...)",
			name, name)
	}
}

func isSelector(e ast.Expr, pkg, sel string) bool {
	s, ok := e.(*ast.SelectorExpr)
	if !ok || s.Sel.Name != sel {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && strings.EqualFold(id.Name, pkg)
}

func isPluginsCall(e ast.Expr, pkg string) bool {
	call, ok := e.(*ast.CallExpr)
	return ok && len(call.Args) == 0 && isSelector(call.Fun, pkg, "Plugins")
}
