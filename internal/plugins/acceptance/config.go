package acceptance

import (
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// resourceAddress is the address of the resource the cases configure.
const resourceAddress = "azapi_resource.test"

// toggle is how a configuration sets resource plugins for the suite's type.
type toggle struct {
	// pluginsOff leaves resource_plugins disabled in the provider.
	pluginsOff bool
	// noBlock omits the provider's resource_plugins block, so only the
	// ARM_ENABLE_RESOURCE_PLUGINS environment variable enables plugins.
	noBlock bool
	// unenforced leaves the type out of the provider's enforced_types, so
	// the plugin's errors are warnings.
	unenforced bool
	// noEffects leaves the type out of the provider's allowed_effects, so
	// only the diagnostics rules run.
	noEffects bool
	// mode is the resource_plugin attribute; empty omits it (inherit).
	mode plugins.Mode
	// disabled lists rule IDs in the provider's disabled_rules.
	disabled []string
	// noSchema sets schema_validation_enabled = false, which also skips the
	// plugin's Validate rules.
	noSchema bool
	// ignore lists the resource's ignore_body_changes paths.
	ignore []string
}

// on runs every rule of the plugin.
func on() toggle {
	return toggle{mode: plugins.ModeFull}
}

// ruleOff runs every rule but ids.
func ruleOff(ids ...string) toggle {
	return toggle{mode: plugins.ModeFull, disabled: ids}
}

// unchecked is ruleOff without schema validation: the request Azure gets
// when no check of the provider stands in the way.
func unchecked(ids ...string) toggle {
	t := ruleOff(ids...)
	t.noSchema = true
	return t
}

func (t toggle) String() string {
	var parts []string
	switch {
	case t.pluginsOff:
		parts = append(parts, "plugins disabled")
	case t.noBlock:
		parts = append(parts, "no resource_plugins block")
	case len(t.disabled) != 0:
		parts = append(parts, fmt.Sprintf("rules %v off", t.disabled))
	default:
		parts = append(parts, fmt.Sprintf("resource_plugin = %q", t.mode))
	}
	if t.noEffects {
		parts = append(parts, "no allowed_effects")
	}
	if t.unenforced {
		parts = append(parts, "not in enforced_types")
	}
	if t.noSchema {
		parts = append(parts, "schema validation off")
	}
	if len(t.ignore) != 0 {
		parts = append(parts, fmt.Sprintf("ignore_body_changes %v", t.ignore))
	}
	return strings.Join(parts, ", ")
}

// policy is the provider policy t configures, for offline evaluation.
func (t toggle) policy(armType string) plugins.Policy {
	if t.noBlock {
		return plugins.Policy{Enabled: envEnabled()}
	}
	pol := plugins.Policy{Enabled: !t.pluginsOff}
	if !t.unenforced {
		pol.Enforced = []string{armType}
	}
	if !t.noEffects {
		pol.Allowed = map[string][]plugins.Effect{armType: plugins.Effects}
	}
	if len(t.disabled) != 0 {
		pol.Disabled = map[string][]string{armType: t.disabled}
	}
	return pol
}

// envEnabled reports whether ARM_ENABLE_RESOURCE_PLUGINS enables plugins
// for a provider without a resource_plugins block.
func envEnabled() bool {
	return os.Getenv("ARM_ENABLE_RESOURCE_PLUGINS") == "true"
}

func (t toggle) resourceMode() plugins.Mode {
	if t.mode == "" {
		return plugins.ModeInherit
	}
	return t.mode
}

// configuration is one step's configuration: the resource named name with
// body at version, or no resource when body is nil, and more HCL.
type configuration struct {
	version string
	toggle  toggle
	body    M
	name    string
	more    string
}

// config renders a configuration of the suite's resource.
func (s Suite) config(d Data, c configuration) string {
	f := s.Fixture
	t := c.toggle
	var b strings.Builder
	b.WriteString("provider \"azapi\" {\n")
	if !t.noBlock {
		fmt.Fprintf(&b, "  resource_plugins = {\n    enabled = %t\n", !t.pluginsOff)
		if !t.unenforced {
			fmt.Fprintf(&b, "    enforced_types = [%q]\n", s.armType())
		}
		if !t.noEffects {
			fmt.Fprintf(&b, "    allowed_effects = {\n      %q = [\"replace\", \"request\", \"drift\"]\n    }\n", s.armType())
		}
		if len(t.disabled) != 0 {
			fmt.Fprintf(&b, "    disabled_rules = {\n      %q = %s\n    }\n", s.armType(), hcl(toAny(t.disabled), 6))
		}
		b.WriteString("  }\n")
	}
	fmt.Fprintf(&b, `}

resource "azapi_resource" "resourceGroup" {
  type     = "Microsoft.Resources/resourceGroups@2021-04-01"
  name     = "acctestRG-plugin-%d"
  location = %q
}

data "azapi_client_config" "current" {}
`, d.RandomInteger, d.LocationPrimary)
	if f.Template != nil {
		b.WriteString(f.Template(d))
		b.WriteString("\n")
	}
	b.WriteString(c.more)
	if c.body == nil {
		return b.String()
	}
	fmt.Fprintf(&b, `
resource "azapi_resource" "test" {
  type      = %q
  parent_id = %s
  name      = %q
`, typeValue(s.armType(), c.version), f.parent(d), c.name)
	if f.Location {
		b.WriteString("  location  = azapi_resource.resourceGroup.location\n")
	}
	fmt.Fprintf(&b, "  body      = %s\n", hcl(f.body(d, c.body), 2))
	if t.mode != "" {
		fmt.Fprintf(&b, "  resource_plugin = %q\n", t.mode)
	}
	if t.noSchema {
		b.WriteString("  schema_validation_enabled = false\n")
	}
	if len(t.ignore) != 0 {
		fmt.Fprintf(&b, "  ignore_body_changes = %s\n", hcl(toAny(t.ignore), 2))
	}
	if f.Extra != "" {
		b.WriteString(f.Extra)
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func toAny[T any](in []T) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

// visit returns a copy of v, a value of a case body or an ARM document, with
// each leaf (a value that is neither a map nor a slice) replaced by
// leaf(value). Slices of any element type become []any.
func visit(v any, leaf func(any) any) any {
	switch v := v.(type) {
	case M:
		out := make(M, len(v))
		for k, e := range v {
			out[k] = visit(e, leaf)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = visit(e, leaf)
		}
		return out
	case nil, string, bool:
		return leaf(v)
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = visit(rv.Index(i).Interface(), leaf)
		}
		return out
	}
	return leaf(v)
}

// containsRef reports whether v holds a Ref.
func containsRef(v any) bool {
	found := false
	visit(v, func(leaf any) any {
		_, ok := leaf.(Ref)
		found = found || ok
		return leaf
	})
	return found
}

// hcl renders v as an HCL expression indented by indent spaces.
func hcl(v any, indent int) string {
	return renderHCL(visit(v, func(leaf any) any { return leaf }), indent)
}

func renderHCL(v any, indent int) string {
	pad := strings.Repeat(" ", indent)
	switch v := v.(type) {
	case nil:
		return "null"
	case Ref:
		return v.Expr
	case string:
		return quote(v)
	case bool:
		return fmt.Sprintf("%t", v)
	case M:
		if len(v) == 0 {
			return "{}"
		}
		var b strings.Builder
		b.WriteString("{\n")
		for _, k := range sortedKeys(v) {
			fmt.Fprintf(&b, "%s  %s = %s\n", pad, quote(k), renderHCL(v[k], indent+2))
		}
		b.WriteString(pad + "}")
		return b.String()
	case []any:
		if len(v) == 0 {
			return "[]"
		}
		var b strings.Builder
		b.WriteString("[\n")
		for _, e := range v {
			fmt.Fprintf(&b, "%s  %s,\n", pad, renderHCL(e, indent+2))
		}
		b.WriteString(pad + "]")
		return b.String()
	}
	switch reflect.ValueOf(v).Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return fmt.Sprintf("%v", v)
	}
	panic(fmt.Sprintf("acceptance: cannot render %T as HCL", v))
}

// quote renders s as an HCL string literal without template sequences.
func quote(s string) string {
	q := fmt.Sprintf("%q", s)
	return strings.NewReplacer("${", "$${", "%{", "%%{").Replace(q)
}

// document returns v in its encoding/json shape, with each Ref replaced by
// its Offline value.
func document(v any) any {
	return visit(v, func(leaf any) any {
		switch leaf := leaf.(type) {
		case Ref:
			return document(leaf.Offline)
		case nil, string, bool, float64:
			return leaf
		}
		if plugins.IsUnknown(leaf) || plugins.IsHidden(leaf) {
			return leaf
		}
		rv := reflect.ValueOf(leaf)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return float64(rv.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return float64(rv.Uint())
		case reflect.Float32:
			return rv.Float()
		}
		panic(fmt.Sprintf("acceptance: unsupported value %T", leaf))
	})
}

// withoutUnknown replaces Unknown values, which schema validation skips, by
// null.
func withoutUnknown(v any) any {
	return visit(v, func(leaf any) any {
		if plugins.IsUnknown(leaf) {
			return nil
		}
		return leaf
	})
}
