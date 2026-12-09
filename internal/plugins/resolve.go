package plugins

import (
	"fmt"
	"math"
	"strings"

	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
)

// literalCheck is a check the resolve gate compares with the string literals
// bicep declares at its path, e.g. OneOfIgnoreCase.
type literalCheck interface {
	acceptsLiteral(s string) bool
}

// Resolve reports the rules of p that do not hold against def, the bicep
// definition of one API version: a path def does not declare, a literal check
// (OneOfIgnoreCase, DelimitedOneOfIgnoreCase) that rejects a value def
// declares, a KnownValues path where def declares no values, or a Defaults
// value def does not accept. Paths cover every rule field, including the paths
// conditions, message placeholders, UniqueBy keys and ListKeys read;
// ForEach-relative paths resolve under the array.
func (p *Plugin) Resolve(def *aztypes.ResourceType) []error {
	var errs []error
	leavesOf := func(raw string) []aztypes.TypeBase {
		parsed, _ := parsePath(raw) // NewRegistry rejected malformed paths
		return resolve(def, parsed)
	}
	seen := make(map[rulePath]bool)
	for _, ref := range p.refs {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		if len(leavesOf(ref.raw)) == 0 {
			errs = append(errs, fmt.Errorf("%s path %q is not declared by %s", ref.kind, ref.raw, def.Name))
		}
	}
	for _, rule := range p.validate {
		declared := declaredValues(def, rule.path)
		if rule.known && len(declared) == 0 {
			errs = append(errs, fmt.Errorf("validate path %q uses KnownValues, but %s declares no values there", rule.raw, def.Name))
		}
		for _, check := range rule.checks {
			lc, ok := check.check.(literalCheck)
			if !ok {
				continue
			}
			var rejected []string
			for _, literal := range declared {
				if !lc.acceptsLiteral(literal) {
					rejected = append(rejected, literal)
				}
			}
			if len(rejected) != 0 {
				errs = append(errs, fmt.Errorf("validate path %q rejects [%s], declared by %s", rule.raw, strings.Join(rejected, ", "), def.Name))
			}
		}
	}
	for _, raw := range sortedKeys(p.Rules.Defaults) {
		v := jsonValue(p.Rules.Defaults[raw])
		leaves := leavesOf(raw)
		if len(leaves) != 0 && !acceptsAny(leaves, v) {
			errs = append(errs, fmt.Errorf("defaults path %q: %s is not accepted by %s", raw, describe(v), def.Name))
		}
	}
	return errs
}

func acceptsAny(types []aztypes.TypeBase, v any) bool {
	for _, t := range types {
		for _, variant := range variants(t) {
			if accepts(variant, v) {
				return true
			}
		}
	}
	return false
}

// accepts reports whether the bicep type t, not a union, admits the JSON
// value v. String patterns and lengths are not checked.
func accepts(t aztypes.TypeBase, v any) bool {
	switch t := t.(type) {
	case *aztypes.AnyType:
		return true
	case *aztypes.StringLiteralType:
		return v == t.Value
	case *aztypes.StringType:
		_, ok := v.(string)
		return ok
	case *aztypes.BooleanType:
		_, ok := v.(bool)
		return ok
	case *aztypes.IntegerType:
		f, ok := v.(float64)
		return ok && f == math.Trunc(f) && (t.MinValue == nil || f >= float64(*t.MinValue)) && (t.MaxValue == nil || f <= float64(*t.MaxValue))
	case *aztypes.ArrayType:
		_, ok := v.([]any)
		return ok
	case *aztypes.ObjectType, *aztypes.DiscriminatedObjectType:
		_, ok := v.(map[string]any)
		return ok
	}
	return false
}

// resolve returns the types a path reaches from t.
func resolve(t aztypes.TypeBase, p path) []aztypes.TypeBase {
	current := []aztypes.TypeBase{t}
	for _, seg := range p {
		var next []aztypes.TypeBase
		for _, c := range current {
			for _, prop := range properties(c, seg.key) {
				if seg.each {
					next = append(next, items(prop)...)
				} else {
					next = append(next, prop)
				}
			}
		}
		if len(next) == 0 {
			return nil
		}
		current = next
	}
	return current
}

// properties returns the types of property key on t, looking through the
// resource envelope, unions and discriminated objects.
func properties(t aztypes.TypeBase, key string) []aztypes.TypeBase {
	var out []aztypes.TypeBase
	for _, variant := range variants(t) {
		switch v := variant.(type) {
		case *aztypes.ResourceType:
			out = append(out, properties(deref(v.Body), key)...)
		case *aztypes.ObjectType:
			if prop, ok := v.Properties[key]; ok {
				out = appendType(out, deref(prop.Type))
			}
		case *aztypes.DiscriminatedObjectType:
			if prop, ok := v.BaseProperties[key]; ok {
				out = appendType(out, deref(prop.Type))
			}
			for _, element := range v.Elements {
				out = append(out, properties(deref(element), key)...)
			}
		}
	}
	return out
}

// items returns the element types of the array types t stands for.
func items(t aztypes.TypeBase) []aztypes.TypeBase {
	var out []aztypes.TypeBase
	for _, variant := range variants(t) {
		if array, ok := variant.(*aztypes.ArrayType); ok {
			out = appendType(out, deref(array.ItemType))
		}
	}
	return out
}

// literals returns the string literal values t declares.
func literals(t aztypes.TypeBase) []string {
	var out []string
	for _, variant := range variants(t) {
		if literal, ok := variant.(*aztypes.StringLiteralType); ok {
			out = append(out, literal.Value)
		}
	}
	return out
}

// declaredValues returns the string literals def declares at p.
func declaredValues(def aztypes.TypeBase, p path) []string {
	var out []string
	for _, leaf := range resolve(def, p) {
		out = append(out, literals(leaf)...)
	}
	return out
}

// variants returns the members of t, flattened, when t is a union, else t.
func variants(t aztypes.TypeBase) []aztypes.TypeBase {
	union, ok := t.(*aztypes.UnionType)
	if !ok {
		return appendType(nil, t)
	}
	var out []aztypes.TypeBase
	for _, element := range union.Elements {
		out = append(out, variants(deref(element))...)
	}
	return out
}

func deref(ref *aztypes.TypeReference) aztypes.TypeBase {
	if ref == nil || ref.Type == nil {
		return nil
	}
	return *ref.Type
}

func appendType(out []aztypes.TypeBase, t aztypes.TypeBase) []aztypes.TypeBase {
	if t == nil {
		return out
	}
	return append(out, t)
}
