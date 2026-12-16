// Package acceptance verifies resource plugin rules against Azure. A service
// declares, next to each plugin, a Suite of cases: each case names the rules it
// exercises and a Script that runs the resource with those rules on and off.
//
//   - Run applies the cases with Terraform against a real subscription. The
//     on-half shows the plugin's effect; the off-half disables the case's rules
//     with disabled_rules and shows the Azure behavior the rule exists for.
//   - RequireCoverage, an offline test, requires a case for every rule of every
//     enforced plugin, replays each case against the plugin engine with the
//     rules on and off, and removes the plugin's rules and their parts one at
//     a time to require a case that notices each removal.
//
// The offline replay drives the plugin engine (plugins.Activate, Validate,
// PlanDiff, PlannedEdits, PreparePut) and the embedded schema the way
// azapi_resource does, from the same case declarations the live run uses.
// It does not mock HTTP or run the resource lifecycle: it is the cheap gate
// that keeps cases and rules in step on every go test, while Run is the
// evidence that the rules match Azure.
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

// M is an ARM document or a part of one, in its encoding/json shape: the
// short name keeps the nested bodies of case tables readable. Values may be
// Ref, plugins.Unknown in offline cases, or Go slices and integers, which
// stand for JSON arrays and numbers.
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
	// The cases use its VerifiedThrough API version unless they set Version.
	Plugin  plugins.Plugin
	Fixture Fixture
	// Gating is a body with a diagnostics error, for the generated gating
	// cases that check how the provider policy, resource_plugin, the API
	// version and ignore_body_changes gate the plugin.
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
	// Version overrides the plugin's VerifiedThrough, for rules of a
	// Versioned set whose versions end before it.
	Version string
	// ResourceName overrides the fixture's resource name, for rules on the
	// name; "{rand}" is replaced by the test's random string.
	ResourceName string
	// Expensive marks a case that only runs with ARM_PLUGIN_ACC_EXPENSIVE=1.
	Expensive bool
	// Offline, when set, says why no live configuration reaches the rule
	// branch the case is for: the case is replayed offline only, and must be
	// the only case that notices the removal of some part of the rules.
	Offline Offline
	// Template returns HCL for more resources only this case refers to.
	Template func(Data) string
	Script   Script
}

// Offline is why a case is replayed offline only. The set is closed: a case
// may be offline only for one of these reasons, and RequireCoverage rejects
// any other value.
type Offline int

const (
	// OnlineCase is the zero value: the case runs live.
	OnlineCase Offline = iota
	// OfflineRetired: Azure no longer creates the resources the rule branch
	// is about, e.g. retired account kinds, so no live case can reach it.
	OfflineRetired
	// OfflineRegistration: the branch needs a subscription feature
	// registration or allow list that test subscriptions do not have, e.g.
	// Azure Extended Zones.
	OfflineRegistration
	// OfflineUnknownUntilApply: the branch is for a planned value Terraform
	// knows only after apply. A live case would need a value computed by a
	// resource the same apply creates, so its plan never settles.
	OfflineUnknownUntilApply
	// OfflineIrreversible: reaching the branch leaves a resource that cannot
	// be deleted, e.g. a locked immutability policy.
	OfflineIrreversible
	// OfflineUnreachable: a defensive branch for a prior state no
	// configuration produces, e.g. a required property missing from the
	// state, or a value the plugin already rejects on create.
	OfflineUnreachable
	offlineReasons
)

var offlineNames = [...]string{
	OnlineCase:               "online",
	OfflineRetired:           "Azure no longer creates the resources the branch is about",
	OfflineRegistration:      "the branch needs a subscription registration test subscriptions lack",
	OfflineUnknownUntilApply: "the branch is for a value known only after apply",
	OfflineIrreversible:      "reaching the branch leaves a resource that cannot be deleted",
	OfflineUnreachable:       "the branch is for a prior state no configuration produces",
}

func (o Offline) String() string {
	if o < 0 || o >= offlineReasons {
		return fmt.Sprintf("Offline(%d)", int(o))
	}
	return offlineNames[o]
}

func (o Offline) valid() bool {
	return o >= 0 && o < offlineReasons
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
	if c.Version != "" {
		return c.Version
	}
	return s.Plugin.VerifiedThrough
}

// compiled returns the compiled plugin for version. plugins.NewRegistry
// compiles a declaration into one plugin per version range its Versioned sets
// mark out, each with the rules that apply in that range: a compiled plugin
// is one of these.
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
	case c.Offline != OnlineCase:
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
