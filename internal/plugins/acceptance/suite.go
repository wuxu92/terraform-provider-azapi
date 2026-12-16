// Package acceptance verifies resource plugin rules against Azure. A service
// declares, next to each plugin, a Suite of cases: each case names the rules it
// exercises and a Script that runs the resource with those rules on and off.
//
//   - Run applies the cases with Terraform against a real subscription. The
//     on-half shows the plugin's effect; the off-half disables the case's rules
//     with disabled_rules and shows the Azure behavior the rule exists for.
//   - RequireCoverage, an offline test, requires a case for every rule of every
//     enforced plugin, evaluates each case's documents with the plugin's rules
//     on and off, and removes the plugin's checks, transitions, retired values
//     and defaults one at a time to require a case that notices each.
//
// Service tests must be external test packages (package <service>_test): this
// package imports the provider, which imports every service package.
package acceptance

import (
	"fmt"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// M is an ARM document or a part of one, in its encoding/json shape. Values
// may be Ref; Go integers are JSON numbers.
type M = map[string]any

// Ref is a value the live configuration computes, e.g. the tenant ID of the
// client. Offline evaluation uses Offline instead, which may be
// plugins.Unknown.
type Ref struct {
	// Expr is a Terraform expression, e.g. "data.azapi_client_config.current.tenant_id".
	Expr string
	// Offline is the value the expression stands for offline. It is
	// plugins.Unknown when Terraform knows the value only after apply, e.g.
	// the ID of a resource of the case template: the rules cannot see such
	// a value at plan time.
	Offline any
}

// Expr returns a Ref.
func Expr(expr string, offline any) Ref {
	return Ref{Expr: expr, Offline: offline}
}

// Data is what fixtures render a configuration from: the random names and
// locations of one live test, or fixed values offline.
type Data struct {
	acceptance.TestData
	// Offline is true when the configuration is evaluated without Azure.
	Offline bool
}

func offlineData() Data {
	return Data{
		TestData: acceptance.TestData{
			LocationPrimary:   "eastus",
			LocationSecondary: "westus2",
			LocationTernary:   "westeurope",
			RandomInteger:     1234567890,
			RandomString:      "offln",
			ResourceName:      resourceAddress,
			ResourceType:      "azapi_resource",
		},
		Offline: true,
	}
}

// Fixture describes the resource every case of a suite configures.
type Fixture struct {
	// Name returns the resource name; the default is "acctest<random>".
	Name func(Data) string
	// Parent returns the parent_id expression; the default is the resource
	// group every test creates, azapi_resource.resourceGroup.
	Parent func(Data) string
	// Template returns HCL for more resources the cases refer to. The
	// configuration always declares the resource group and
	// data.azapi_client_config.current.
	Template func(Data) string
	// Envelope returns the top-level body keys every case shares, e.g. kind
	// and sku. A key a case's body sets replaces the envelope's.
	Envelope func(Data) M
	// Location sets the location attribute to the resource group's.
	Location bool
	// Extra is more HCL inside the resource block, e.g. timeouts.
	Extra string
}

// Suite holds the cases for the plugin of one ARM type.
type Suite struct {
	// Plugin is the declaration the cases exercise, e.g. keyvault.Vaults().
	Plugin plugins.Plugin
	// APIVersion is the version the cases use unless they set Version; the
	// default is the plugin's VerifiedThrough.
	APIVersion string
	Fixture    Fixture
	// Gating is a body with a diagnostics error, for the generated case that
	// checks how the provider policy and resource_plugin gate the plugin.
	Gating M
	Cases  []Case
}

// Case exercises some rules of a plugin.
type Case struct {
	// Name names the subtest, e.g. "nameTooShort".
	Name string
	// Rules are the IDs of the rules the case exercises. The off-half
	// disables them.
	Rules []string
	// Version overrides Suite.APIVersion, for rules of a Versioned set.
	Version string
	// ResourceName overrides the fixture's resource name, for rules on the
	// name; "{rand}" is replaced by the test's random string.
	ResourceName string
	// Expensive marks a case that only runs with ARM_PLUGIN_ACC_EXPENSIVE=1.
	Expensive bool
	// Offline, when set, says why Azure cannot produce the case: it is
	// evaluated offline only.
	Offline string
	// Template returns HCL for more resources only this case refers to.
	Template func(Data) string
	Script   Script
}

// extra is the HCL a case adds to the fixture's: its template and the
// outputs its remote checks read.
func (c Case) extra(d Data, checks []RemoteCheck) string {
	out := outputs(checks)
	if c.Template != nil {
		out = c.Template(d) + "\n" + out
	}
	return out
}

func (s Suite) armType() string {
	return s.Plugin.Type
}

func (s Suite) version(c Case) string {
	switch {
	case c.Version != "":
		return c.Version
	case s.APIVersion != "":
		return s.APIVersion
	}
	return s.Plugin.VerifiedThrough
}

// compiled returns the piece of the plugin that applies to version.
func (s Suite) compiled(version string) (*plugins.Plugin, error) {
	r, err := plugins.NewRegistry(s.Plugin)
	if err != nil {
		return nil, err
	}
	p := r.Lookup(s.Plugin.Type, version)
	if p == nil {
		return nil, fmt.Errorf("plugin %s does not cover API version %s", s.Plugin.Type, version)
	}
	return p, nil
}

// tier names the subtest group a case runs in.
func (c Case) tier() string {
	switch {
	case c.Offline != "":
		return "offline"
	case c.Expensive:
		return "expensive"
	case !c.Script.applies():
		return "plan"
	}
	return "lifecycle"
}

// body returns a case body over the fixture envelope.
func (f Fixture) body(d Data, body M) M {
	out := M{}
	if f.Envelope != nil {
		for k, v := range f.Envelope(d) {
			out[k] = v
		}
	}
	for k, v := range body {
		out[k] = v
	}
	return out
}

func (f Fixture) name(d Data) string {
	if f.Name == nil {
		return "acctest" + d.RandomString
	}
	return f.Name(d)
}

// resourceName is the name of the resource case c configures.
func (s Suite) resourceName(d Data, c Case) string {
	if c.ResourceName != "" {
		return strings.ReplaceAll(c.ResourceName, "{rand}", d.RandomString)
	}
	return s.Fixture.name(d)
}

func (f Fixture) parent(d Data) string {
	if f.Parent == nil {
		return "azapi_resource.resourceGroup.id"
	}
	return f.Parent(d)
}

// typeValue is the azapi_resource type attribute.
func typeValue(armType, version string) string {
	return fmt.Sprintf("%s@%s", armType, version)
}
