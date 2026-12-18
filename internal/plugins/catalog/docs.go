package catalog

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Azure/terraform-provider-azapi/internal/plugins"
)

// Markers delimit the rule reference RulesMarkdown renders in the resource
// plugins guide.
const (
	BeginMarker = "<!-- BEGIN GENERATED RULE REFERENCE: go generate -->"
	EndMarker   = "<!-- END GENERATED RULE REFERENCE -->"
)

// RulesMarkdown renders the rule reference of every plugin in r: per resource
// type, its API versions, whether it is enforced, and every rule with its ID,
// effect and path, for the resource plugins guide.
func RulesMarkdown(r *plugins.Registry) string {
	var b strings.Builder
	all := r.Plugins()
	for i := 0; i < len(all); {
		j := i
		for j < len(all) && strings.EqualFold(all[j].Type, all[i].Type) {
			j++
		}
		renderType(&b, all[i:j])
		i = j
	}
	return b.String()
}

// renderType renders the pieces of one plugin, which NewRegistry split at the
// boundaries of its Versioned rules.
func renderType(b *strings.Builder, pieces []*plugins.Plugin) {
	first, last := pieces[0], pieces[len(pieces)-1]
	fmt.Fprintf(b, "### %s\n\n", first.Type)
	versions := "API versions " + first.Versions.From
	if last.Versions.Until == "" {
		versions += " and later"
	} else {
		versions += ", before " + last.Versions.Until
	}
	if first.Previews {
		versions += ", previews included"
	} else {
		versions += ", stable only"
	}
	var verified []string
	for _, p := range pieces {
		verified = append(verified, p.VerifiedVersions...)
	}
	status := "Advisory: errors are reported as warnings, and replacement, request and drift rules do not run."
	if len(verified) != 0 {
		status = fmt.Sprintf("Verified with API version %s: there, errors fail the plan when the type is in `enforced_types`, and replacement, request and drift rules can run with `resource_plugin = \"full\"`. Advisory for the other API versions.", strings.Join(verified, ", "))
	}
	fmt.Fprintf(b, "%s. %s\n\n", versions, status)

	// A rule is one row per ID and declaration: pieces can declare the same
	// ID differently, e.g. with more checks.
	type row struct {
		info   plugins.RuleInfo
		pieces []int
	}
	var rows []*row
	byInfo := map[plugins.RuleInfo]*row{}
	for i, p := range pieces {
		for _, info := range p.RuleInfos() {
			rw, ok := byInfo[info]
			if !ok {
				rw = &row{info: info}
				byInfo[info] = rw
				rows = append(rows, rw)
			}
			rw.pieces = append(rw.pieces, i)
		}
	}
	partial := slices.ContainsFunc(rows, func(rw *row) bool { return len(rw.pieces) != len(pieces) })
	if partial {
		b.WriteString("| Rule ID | Effect | Path | API versions | Rule |\n|---|---|---|---|---|\n")
	} else {
		b.WriteString("| Rule ID | Effect | Path | Rule |\n|---|---|---|---|\n")
	}
	for _, rw := range rows {
		fmt.Fprintf(b, "| `%s` | %s | `%s` |", rw.info.ID, rw.info.Effect, rw.info.Path)
		if partial {
			fmt.Fprintf(b, " %s |", describeRanges(pieces, rw.pieces))
		}
		fmt.Fprintf(b, " %s |\n", cell(rw.info.Summary))
	}
	b.WriteString("\n")
}

// describeRanges describes the API versions of the pieces at indexes, merging
// adjacent pieces.
func describeRanges(pieces []*plugins.Plugin, indexes []int) string {
	if len(indexes) == len(pieces) {
		return "all"
	}
	var parts []string
	for i := 0; i < len(indexes); {
		j := i
		for j+1 < len(indexes) && indexes[j+1] == indexes[j]+1 && pieces[indexes[j]].Versions.Until == pieces[indexes[j+1]].Versions.From {
			j++
		}
		from, until := pieces[indexes[i]].Versions.From, pieces[indexes[j]].Versions.Until
		if until == "" {
			parts = append(parts, "from "+from)
		} else {
			parts = append(parts, fmt.Sprintf("%s to before %s", from, until))
		}
		i = j + 1
	}
	return strings.Join(parts, "; ")
}

func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ").Replace(s)
}

// SpliceRules returns doc with the text between BeginMarker and EndMarker
// replaced by rules.
func SpliceRules(doc, rules string) (string, error) {
	begin := strings.Index(doc, BeginMarker)
	end := strings.Index(doc, EndMarker)
	if begin < 0 || end < begin {
		return "", fmt.Errorf("the document lacks %q followed by %q", BeginMarker, EndMarker)
	}
	return doc[:begin+len(BeginMarker)] + "\n\n" + rules + doc[end:], nil
}
