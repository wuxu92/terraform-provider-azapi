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
	status := "Advisory: errors are reported as warnings, and replacement, request and drift rules do not run."
	if first.Enforce {
		status = fmt.Sprintf("Enforced through API version %s: errors fail the plan, and replacement, request and drift rules can run with `resource_plugin = \"full\"`. Advisory for later API versions.", first.VerifiedThrough)
	}
	fmt.Fprintf(b, "%s. %s\n\n", versions, status)

	type row struct {
		info   plugins.RuleInfo
		ranges []plugins.VersionRange
	}
	var rows []*row
	byID := map[string]*row{}
	for _, p := range pieces {
		for _, info := range p.RuleInfos() {
			rw, ok := byID[info.ID]
			if !ok {
				rw = &row{info: info}
				byID[info.ID] = rw
				rows = append(rows, rw)
			}
			rw.ranges = append(rw.ranges, p.Versions)
		}
	}
	partial := slices.ContainsFunc(rows, func(rw *row) bool { return len(rw.ranges) != len(pieces) })
	if partial {
		b.WriteString("| Rule ID | Effect | Path | API versions | Rule |\n|---|---|---|---|---|\n")
	} else {
		b.WriteString("| Rule ID | Effect | Path | Rule |\n|---|---|---|---|\n")
	}
	for _, rw := range rows {
		fmt.Fprintf(b, "| `%s` | %s | `%s` |", rw.info.ID, rw.info.Effect, rw.info.Path)
		if partial {
			fmt.Fprintf(b, " %s |", describeRanges(rw.ranges, len(pieces)))
		}
		fmt.Fprintf(b, " %s |\n", cell(rw.info.Summary))
	}
	b.WriteString("\n")
}

// describeRanges describes the contiguous pieces a rule applies to.
func describeRanges(ranges []plugins.VersionRange, pieces int) string {
	if len(ranges) == pieces {
		return "all"
	}
	from, until := ranges[0].From, ranges[len(ranges)-1].Until
	if until == "" {
		return "from " + from
	}
	return fmt.Sprintf("%s to before %s", from, until)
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
