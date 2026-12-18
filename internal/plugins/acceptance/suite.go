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
	"slices"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/acceptance"
	"github.com/Azure/terraform-provider-azapi/internal/plugins"
	"github.com/Azure/terraform-provider-azapi/internal/plugins/catalog"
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

// TenantID and ObjectID are the tenant and the object ID of the principal
// that runs the live test, read from data.azapi_client_config; offline they
// are placeholder UUIDs. Use them instead of writing real IDs into a suite.
var (
	TenantID = Expr("data.azapi_client_config.current.tenant_id", "00000000-0000-0000-0000-000000000001")
	ObjectID = Expr("data.azapi_client_config.current.object_id", "00000000-0000-0000-0000-000000000002")
)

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
	// Type is the ARM type of the plugin the cases exercise, e.g.
	// "Microsoft.KeyVault/vaults". The plugin is the declaration
	// catalog.Services registers for it, so the cases test what the provider
	// ships. The cases run against each of its VerifiedVersions.
	Type string
	// Versions picks the declaration when the catalog declares several
	// plugins for Type; the zero value requires exactly one.
	Versions plugins.VersionRange
	Fixture  Fixture
	// Gating is a body with a diagnostics error, for the generated gating
	// cases that check how the provider policy, resource_plugin, the API
	// version and ignore_body_changes gate the plugin.
	Gating M
	Cases  []Case
	// WithoutNullCase waives, by rule ID, the live case with an explicit
	// null that every request rule needs, with the reason no live
	// configuration can send it. An explicit null is how a configuration
	// says it does not manage a property, and the rule's Evidence covers it:
	// review every entry.
	WithoutNullCase map[string]string

	// plugin is the declaration resolve finds, or a mutant of it.
	plugin plugins.Plugin
}

// resolve returns s with the declaration the catalog registers for its type.
func (s Suite) resolve() (Suite, error) {
	var found []plugins.Plugin
	for _, svc := range catalog.Services {
		for _, p := range svc.Plugins {
			if strings.EqualFold(p.Type, s.Type) && (s.Versions == plugins.VersionRange{} || p.Versions == s.Versions) {
				found = append(found, p)
			}
		}
	}
	switch len(found) {
	case 0:
		if s.Versions != (plugins.VersionRange{}) {
			return s, fmt.Errorf("the catalog declares no plugin for %s %s", s.Type, s.Versions)
		}
		return s, fmt.Errorf("the catalog declares no plugin for %s", s.Type)
	case 1:
		s.plugin = found[0]
		return s, nil
	}
	return s, fmt.Errorf("the catalog declares %d plugins for %s: set Versions", len(found), s.Type)
}

// Case exercises some rules of a plugin.
type Case struct {
	// Name names the subtest, e.g. "nameTooShort".
	Name string
	// Rules are the IDs of the rules the case exercises. The off-half
	// disables them.
	Rules []string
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
	offlineReasons
)

var offlineNames = [...]string{
	OnlineCase:               "online",
	OfflineRetired:           "Azure no longer creates the resources the branch is about",
	OfflineRegistration:      "the branch needs a subscription registration test subscriptions lack",
	OfflineUnknownUntilApply: "the branch is for a value known only after apply",
	OfflineIrreversible:      "reaching the branch leaves a resource that cannot be deleted",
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
	return s.plugin.Type
}

// versions are the API versions the cases run against: the plugin's
// VerifiedVersions, oldest first.
func (s Suite) versions() []string {
	out := slices.Clone(s.plugin.VerifiedVersions)
	slices.Sort(out)
	return out
}

// version is the latest API version the plugin is verified with, which the
// generated cases use.
func (s Suite) version() string {
	vs := s.versions()
	if len(vs) == 0 {
		return ""
	}
	return vs[len(vs)-1]
}

// tier is the subtest group a case runs in; its value is the subtest name.
type tier string

const (
	tierGating    tier = "gating"
	tierPlan      tier = "plan"
	tierLifecycle tier = "lifecycle"
	tierExpensive tier = "expensive"
	tierOffline   tier = "offline"
)

// liveTiers are the tiers Run runs, in order.
var liveTiers = []tier{tierGating, tierPlan, tierLifecycle, tierExpensive}

// tier names the subtest group a case runs in. A "plan" case leaves no
// resource of the suite's type: it plans, and Azure rejects the request its
// off-half sends. It still creates the resource group and the resources of
// the templates, e.g. a vault for a customer-managed key.
func (c Case) tier() tier {
	switch {
	case c.Offline != OnlineCase:
		return tierOffline
	case c.Expensive:
		return tierExpensive
	case !c.Script.createsResource():
		return tierPlan
	}
	return tierLifecycle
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
