package acceptance

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// resourceAddress is the address of the resource the cases configure.
const resourceAddress = "azapi_resource.test"

// toggle is how a configuration sets resource plugins for the suite's type.
type toggle struct {
	// pluginsOff leaves resource_plugins disabled in the provider.
	pluginsOff bool
	// mode is the resource_plugin attribute; empty omits it (inherit).
	mode plugins.Mode
	// disabled lists rule IDs in the provider's disabled_rules.
	disabled []string
	// noSchema sets schema_validation_enabled = false, which also skips the
	// plugin's Validate rules.
	noSchema bool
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
	switch {
	case t.pluginsOff:
		return "plugins disabled"
	case t.noSchema:
		return fmt.Sprintf("rules %v and schema validation off", t.disabled)
	case len(t.disabled) != 0:
		return fmt.Sprintf("rules %v off", t.disabled)
	}
	return fmt.Sprintf("resource_plugin = %q", t.mode)
}

// policy is the provider policy t configures, for offline evaluation.
func (t toggle) policy(armType string) plugins.Policy {
	pol := plugins.Policy{
		Enabled: !t.pluginsOff,
		Allowed: map[string][]plugins.Effect{armType: plugins.Effects},
	}
	if len(t.disabled) != 0 {
		pol.Disabled = map[string][]string{armType: t.disabled}
	}
	return pol
}

func (t toggle) resourceMode() plugins.Mode {
	if t.mode == "" {
		return plugins.ModeInherit
	}
	return t.mode
}

// config renders the configuration of one step: the resource named name
// with body, or without the resource when body is nil, and more HCL.
func (s Suite) config(d Data, version string, t toggle, body M, name, more string) string {
	f := s.Fixture
	var b strings.Builder
	fmt.Fprintf(&b, `provider "azapi" {
  resource_plugins = {
    enabled = %t
    allowed_effects = {
      %q = ["replace", "request", "drift"]
    }
`, !t.pluginsOff, s.armType())
	if len(t.disabled) != 0 {
		fmt.Fprintf(&b, "    disabled_rules = {\n      %q = %s\n    }\n", s.armType(), hcl(toAny(t.disabled), 6))
	}
	fmt.Fprintf(&b, `  }
}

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
	if more != "" {
		b.WriteString(more)
	}
	if body == nil {
		return b.String()
	}
	fmt.Fprintf(&b, `
resource "azapi_resource" "test" {
  type      = %q
  parent_id = %s
  name      = %q
`, typeValue(s.armType(), version), f.parent(d), name)
	if f.Location {
		b.WriteString("  location  = azapi_resource.resourceGroup.location\n")
	}
	fmt.Fprintf(&b, "  body      = %s\n", hcl(f.body(d, body), 2))
	if t.mode != "" {
		fmt.Fprintf(&b, "  resource_plugin = %q\n", t.mode)
	}
	if t.noSchema {
		b.WriteString("  schema_validation_enabled = false\n")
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

// containsRef reports whether v holds a Ref.
func containsRef(v any) bool {
	switch v := v.(type) {
	case Ref:
		return true
	case M:
		for _, e := range v {
			if containsRef(e) {
				return true
			}
		}
	case []any:
		for _, e := range v {
			if containsRef(e) {
				return true
			}
		}
	}
	return false
}

// hcl renders v as an HCL expression indented by indent spaces.
func hcl(v any, indent int) string {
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
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		b.WriteString("{\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "%s  %s = %s\n", pad, quote(k), hcl(v[k], indent+2))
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
			fmt.Fprintf(&b, "%s  %s,\n", pad, hcl(e, indent+2))
		}
		b.WriteString(pad + "]")
		return b.String()
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = rv.Index(i).Interface()
		}
		return hcl(out, indent)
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
	switch v := v.(type) {
	case nil:
		return nil
	case Ref:
		return document(v.Offline)
	case M:
		out := make(M, len(v))
		for k, e := range v {
			out[k] = document(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = document(e)
		}
		return out
	case string, bool, float64:
		return v
	}
	if plugins.IsUnknown(v) || plugins.IsHidden(v) {
		return v
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = document(rv.Index(i).Interface())
		}
		return out
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(rv.Uint())
	case reflect.Float32:
		return rv.Float()
	}
	panic(fmt.Sprintf("acceptance: unsupported value %T", v))
}
