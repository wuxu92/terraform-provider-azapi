package plugins

import (
	"fmt"
	"strings"

	aztypes "github.com/Azure/terraform-provider-azapi/internal/azure/types"
)

// Resolve reports the rules of p that do not hold against def, the bicep
// definition of one API version: a path def does not declare, or a
// OneOfIgnoreCase check that rejects a value def declares. Paths cover
// Validate, ForceNew, Transitions and Requirements, including the paths their
// conditions and message placeholders read.
func (p *Plugin) Resolve(def *aztypes.ResourceType) []error {
	var errs []error
	resolvePath := func(kind, raw string, parsed path) []aztypes.TypeBase {
		leaves := resolve(def, parsed)
		if len(leaves) == 0 {
			errs = append(errs, fmt.Errorf("%s path %q is not declared by %s", kind, raw, def.Name))
		}
		return leaves
	}
	for _, rule := range p.validate {
		leaves := resolvePath("validate", rule.raw, rule.path)
		for _, check := range rule.checks {
			oneOf, ok := check.(oneOfIgnoreCase)
			if !ok {
				continue
			}
			var rejected []string
			for _, leaf := range leaves {
				for _, literal := range literals(leaf) {
					if !oneOf.accepts(literal) {
						rejected = append(rejected, literal)
					}
				}
			}
			if len(rejected) != 0 {
				errs = append(errs, fmt.Errorf("validate path %q rejects [%s], declared by %s", rule.raw, strings.Join(rejected, ", "), def.Name))
			}
		}
	}
	for i, parsed := range p.forceNew {
		resolvePath("force_new", p.Rules.ForceNew[i], parsed)
	}
	for _, t := range p.transitions {
		resolvePath("transitions", t.raw, t.path)
	}
	seen := make(map[string]bool)
	for _, r := range p.Rules.Requirements {
		for _, raw := range r.paths() {
			if seen[raw] {
				continue
			}
			seen[raw] = true
			parsed, _ := parsePath(raw) // NewRegistry rejected malformed paths
			resolvePath("requirement", raw, parsed)
		}
	}
	return errs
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
	switch t := t.(type) {
	case *aztypes.ResourceType:
		return properties(deref(t.Body), key)
	case *aztypes.ObjectType:
		if prop, ok := t.Properties[key]; ok {
			out = appendType(out, deref(prop.Type))
		}
	case *aztypes.DiscriminatedObjectType:
		if prop, ok := t.BaseProperties[key]; ok {
			out = appendType(out, deref(prop.Type))
		}
		for _, element := range t.Elements {
			out = append(out, properties(deref(element), key)...)
		}
	case *aztypes.UnionType:
		for _, element := range t.Elements {
			out = append(out, properties(deref(element), key)...)
		}
	}
	return out
}

// items returns the element types of the array types t stands for.
func items(t aztypes.TypeBase) []aztypes.TypeBase {
	var out []aztypes.TypeBase
	switch t := t.(type) {
	case *aztypes.ArrayType:
		out = appendType(out, deref(t.ItemType))
	case *aztypes.UnionType:
		for _, element := range t.Elements {
			out = append(out, items(deref(element))...)
		}
	}
	return out
}

// literals returns the string literal values t declares.
func literals(t aztypes.TypeBase) []string {
	switch t := t.(type) {
	case *aztypes.StringLiteralType:
		return []string{t.Value}
	case *aztypes.UnionType:
		var out []string
		for _, element := range t.Elements {
			out = append(out, literals(deref(element))...)
		}
		return out
	}
	return nil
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
