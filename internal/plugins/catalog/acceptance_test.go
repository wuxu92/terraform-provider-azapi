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
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/authorization"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/keyvault"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/network"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/services/storage"
)

// services maps each directory under internal/plugins/services to its
// Plugins().
var services = map[string][]plugins.Plugin{
	"authorization": authorization.Plugins(),
	"keyvault":      keyvault.Plugins(),
	"network":       network.Plugins(),
	"storage":       storage.Plugins(),
}

// TestEnforcedPluginsHaveAcceptanceSuites is the registration gate for
// acceptance coverage: every service is in the catalog, and a service with an
// enforced plugin has a TestPluginCoverage that passes all of its Plugins() to
// acceptance.RequireCoverage, which in turn requires a suite for each one.
func TestEnforcedPluginsHaveAcceptanceSuites(t *testing.T) {
	entries, err := os.ReadDir("../services")
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	for _, dir := range dirs {
		if _, ok := services[dir]; !ok {
			t.Errorf("services/%s is not in this test's services map", dir)
		}
	}
	total := 0
	for name, declared := range services {
		if !slices.Contains(dirs, name) {
			t.Errorf("services map names %s, which is not a directory under services/", name)
		}
		total += len(declared)
	}
	if got := len(catalog.Registry.Plugins()); got < total {
		t.Errorf("the catalog registers %d plugins, fewer than the services declare (%d): a service is missing from catalog.go", got, total)
	}

	for name, declared := range services {
		if !slices.ContainsFunc(declared, func(p plugins.Plugin) bool { return p.Enforce }) {
			continue
		}
		checkCoverageTest(t, name)
	}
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
