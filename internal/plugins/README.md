# Resource plugins

A resource plugin is a set of curated rules for one ARM resource type over a range of API versions. `azapi_resource` applies these rules at runtime. Plugins never change the `azapi_resource` schema. They add plan-time diagnostics, replacement decisions and request adjustments, and they can declare that a remote value is the configured value written differently; `azapi_resource` then keeps the configured value in state, as `ignore_casing` does, so the difference never shows in a plan.

Plugins are off by default. The provider argument `resource_plugins = { enabled = true }`, or the environment variable `ARM_ENABLE_RESOURCE_PLUGINS=true`, turns on their diagnostics. When they are off, or when no plugin covers the configured `type`, `azapi_resource` behaves exactly as before.

## Effects and opt-in

Every rule has an ID (e.g. `force_new:properties.isHnsEnabled`) and one effect:

| Effect | Rules | Runs when |
|---|---|---|
| `diagnostics` | `Unsupported`, `Validate`, `Deprecated`, `Requirements`, `Retired`, `Transitions` and `CustomizeDiff` without replacement | plugins are enabled and the resource's `resource_plugin` is not `off` |
| `replace` | `ForceNew`, `Transitions` with a `Replace` outcome, `CustomizeDiff` with `Replace: true` | all three hold: the provider's `resource_plugins.allowed_effects` lists the effect for the type, the resource sets `resource_plugin = "full"`, and the plugin is `Enforce` with `VerifiedThrough` at or after the resource's API version |
| `request` | `PreserveChildren`, `ResendImmutable`, `OmitOnUpdate`, `ClearOnRemove`, `RequiredOnCreate` | same |
| `drift` | `Equivalent`, `ListKeys` | same |

`resource_plugins.disabled_rules` turns off rules by ID; the provider rejects IDs no plugin has. `plugins.Policy` holds the provider setting, `plugins.Activate` combines it with the resource's `Mode` and the plugin, and the adapter only calls methods of the returned `*plugins.Active`. When the resource sets `full` but an effect does not run, `Active.Denied` reports a warning at `resource_plugin` that lists the rule IDs and the reason.

`Enforce` and `VerifiedThrough` also decide how `Error` findings are reported:

| | Enforced, API version verified | Advisory, or API version after `VerifiedThrough` |
|---|---|---|
| `Error` findings (the default severity) | Attribute error ("Invalid configuration") | Attribute warning; the plan continues |
| `Warning` findings | Attribute warning | Attribute warning |
| Replacement, request and drift rules | Run when allowed and opted in | Never run |

Findings at `name`, `location`, `type` and `resource_plugin` are attached to those attributes; all other findings are attached to `body`. The adapter renders each finding as ``"`<path>` <message>. (rule `<id>`)"`` and adds "Reported by the azapi resource plugin for `<type>`."

## Layout

| Path | Contents |
|---|---|
| `plugin.go` | `Plugin`, `Rules`, `CustomRule`, `Effect`, `RuleInfo`, `VersionRange`, `Registry` (`NewRegistry`, `Lookup`, `HasType`, `HasRule`) |
| `policy.go` | `Mode`, `Policy`, `Activate`, `Active` |
| `versioned.go` | `VersionedRules`, and how `NewRegistry` splits a plugin with versioned rules into one plugin per piece of its range |
| `checks.go` | The `Check` interface and the built-in checks |
| `conditions.go` | `Condition` (inspectable data: `Eval`, `Paths`, `String`) and its constructors, `Requirement` and its shorthands, `Phase` |
| `transitions.go` | `Transition`, its matchers and constructors, `Outcome`, `Retirement` |
| `request.go` | `RequestRule`, `RequiredValue`, `Put`, `PreparePut`, `PlannedEdits`, `OwnedPaths` |
| `equivalence.go` | `Equivalence` and the built-in equivalences |
| `engine.go` | `Validate`, `PlanDiff`, `RemoteDocument`, `Equivalent`, `ListKeys`, `Diff`, `DiffResult`, `Finding`, `Severity`, `Unknown`, `Hidden` |
| `path.go` | ARM JSON path syntax and `Value(doc, path)` |
| `values.go` | Document helpers for `CustomizeDiff`: `String`, `IsUnknownAt`, `Findingf`, `Set`, `SetIfAbsent`, `Delete`, `Copy` |
| `resolve.go` | `Resolve`: checks rules against one bicep definition |
| `acceptance/` | The acceptance-test framework: `Suite`, `Case`, the `Script` builders, `Evidence`, `Run` (live) and `RequireCoverage` (offline gate). Test-only; the provider must not import it |
| `catalog/` | `Registry`, which collects the plugins of every service; `RulesMarkdown`, the generated rule reference; the resolve-gate, docs and acceptance-registration tests |
| `services/<service>/` | The plugins of one Azure resource provider: `registration.go` with `Plugins()`, one file per ARM type, e.g. `services/keyvault/vaults.go`, and next to it the type's acceptance suite, e.g. `vaults_test.go` |
| `../services/azapi_resource_plugins.go` | The adapter: activation, document building, diagnostics, remote values and ownership in private state, drift options |
| `../provider/resource_plugins.go` | The provider `resource_plugins` attribute and its `Policy` |
| `../tools/genplugindocs` | Writes the rule reference into the guide (`go generate`) |
| `../../docs/guides/feature_resource_plugins.md` | User docs: one section per covered type, and the generated rule reference |

Helpers that more than one plugin can use belong in this package (`internal/plugins`), never in a service package.

## Runtime flow

The adapter looks up the plugin with `catalog.Registry.Lookup(resourceType, apiVersion)`, using the `type` attribute (`<type>@<version>`), and activates it. The lookup is case-insensitive on the type and matches the version by date; prerelease versions match only plugins with `Previews: true`. It returns the rules for that version: the plugin's `Rules` plus every `Versioned` set whose range contains it.

| `azapi_resource` stage | Rules | Input | Outcome |
|---|---|---|---|
| `ValidateConfig` during plan, after bicep `schemaValidate` (a schema error does not skip it). Terraform's validate walk runs before the provider is configured, so plugins don't run there, and `terraform validate` never runs them. Skipped when `schema_validation_enabled = false`. | `Validate`, `Deprecated` | Config document; `name` includes provider default naming. The bicep definition of the configured API version, for `KnownValues`. | Findings |
| `ModifyPlan`, after `replace_triggers_*` | `Unsupported`, even when `body` is not known yet; then `ForceNew`, `Requirements`, `Transitions`, `Retired` and `CustomizeDiff`, then `PlannedEdits` | `Prior` = state document (nil on create), `Planned` = plan document without `ignore_body_changes` paths, `Remote` = the remote values from private state | Findings; replacements and a warning listing the request edits, only on create or when `body` or `type` changes |
| `ModifyPlan` no-op check (`ignore_no_op_changes`) and `Read` | `Equivalent`, `ListKeys` | Configured body and GET response | The configured value is kept where it is equivalent to the remote value |
| `CreateUpdate`, just before the PUT | `RequiredOnCreate` on create; `PreserveChildren`, `ResendImmutable`, `ClearOnRemove`, `OmitOnUpdate` on update | `Put.Body` = final request body (after the `sensitive_body` merge, `ignore_body_changes` and `ignore_null_property`). `Put.Remote` = GET response on update when `PutNeedsRemote`; the GET runs after the resource's `locks` are taken and is shared with `ignore_body_changes`. `Put.Owned` = the `ClearOnRemove` paths the configuration set at the last apply. `Put.Writable` drops read-only properties from copied values. | The edited body is sent; each edit is logged |
| `Read` and `CreateUpdate`, after the GET (also on the recovery path of a failed create) | The paths the rules read | GET response | The remote values, tagged with `Plugin.Revision`, are kept in private state for the next plan; after create or update, also the owned `ClearOnRemove` paths. A revision mismatch makes the remote values unavailable until the next refresh. |

## The documents rules see

- **Validate and PlanDiff documents:** `body` as configured, plus `name`, plus `location`, `tags` and `identity` taken from the top-level attributes when `body` has none. `identity` has its ARM shape: `{"type": …, "userAssignedIdentities": {<id>: {}}}`. A key set in `sensitive_body` is present with the value `plugins.Hidden`: presence conditions see it, checks and value conditions skip it. PlanDiff documents leave out the `ignore_body_changes` paths.
- **Prior:** the state body as of the last refresh. Configured paths carry the remote value; a property the configuration never set is absent. Import puts the whole writable GET body into state, so Prior is not a record of what the configuration set; `ClearOnRemove` uses the owned paths instead.
- **Remote:** the values of the last GET (refresh, create or update) for every path the rules read (`RemoteDocument`), plus `RemotePaths`, so a plan with `-refresh=false` can see stale values. Nil on create, and when no snapshot for the current `Plugin.Revision` exists, e.g. right after a provider upgrade changed the rules or after the plugin was off.
- **Prior side:** `ForceNew`, `Transitions` and `Retired` read `Prior`, else `Remote`, else `Defaults`; without `Remote`, a property Prior lacks is not known, and the rule is skipped. An unknown prior side never plans a replacement.
- **Removed and null:** a planned value that is absent or `null` is a removal. `ForceNew` ignores it; `Transitions` reach it only through `To: Removed`.
- **Same value:** `ForceNew` and `Transitions` treat a planned value as unchanged when it equals the prior side (strings ignoring case) or is equivalent to it per `Equivalent`.
- **Fallback:** value conditions (`Equal`, `OneOf`, `HasPrefix`, `Compare`, `ComparePaths`, `EqualPaths`) read a property the plan omits from `Remote` when it is available, else `Prior`; then `Defaults`. Without `Remote`, a property Prior lacks is not known. `Planned(c)` reads the planned document only. Presence conditions (`Present`, `Absent`, `Empty`) read the planned document only.
- **Value shapes:** values use encoding/json shapes: `string`, `float64`, `bool`, `[]any`, `map[string]any`, `nil`.
  - `plugins.Unknown` marks a value that won't be known until apply. Test it with `plugins.IsUnknown`.
  - When `body` itself is unknown, `Validate` and `PlanDiff` are skipped.
- **Key matching:** keys match exactly. Use the property casing from the bicep definition.

## Paths

- **Syntax:** dot-separated ARM property names, e.g. `name`, `location`, `properties.networkAcls.defaultAction`.
- **Arrays:** a `[]` suffix steps into every array element, e.g. `properties.accessPolicies[].objectId` or `properties.accessPolicies[].permissions.keys[]`. Map keys have no wildcard. `[]` is allowed in `Validate`, `Deprecated`, `Equivalent` and `ListKeys` keys only.
- **Rule IDs:** derived from the field and path, e.g. `validate:name`, `force_new:<path>`, `transition:<path>`, `retired:<path>`, `preserve_children:<path>`, `equivalent:<path>`. A `Requirement` gets `requirement:<path>`; set `ID` when two requirements share a path. A `CustomRule` sets its own `ID`. IDs are unique per plugin (`NewRegistry` checks), and users list them in `disabled_rules`, so renaming one is a breaking change.
- **Relative paths:** inside `ForEach(arrayPath, r)`, a path starting with `.` is relative to the array element, e.g. `.tenantId`.
- **Helpers:** `plugins.Value(doc, path)` and the helpers built on it take paths without `[]`. Put new helpers in `values.go`, not in a service package, so every plugin can use them.
- **Finding paths:** findings carry concrete paths such as `properties.accessPolicies[0].objectId`.
- **Order:** `Validate` findings are ordered by rule path, then `Deprecated` by path. `PlanDiff` reports `ForceNew`, then `Requirements` in declaration order, then `Transitions` ordered by path, then `Retired`, then `CustomizeDiff`.

## Rules

| Field | Semantics |
|---|---|
| `Type` | ARM type, e.g. `Microsoft.KeyVault/vaults`. |
| `Versions` | `plugins.From("YYYY-MM-DD")`: an open range. Alternatively `VersionRange{From, Until}`, where `From` is inclusive and `Until` is exclusive. Versions are compared on their date prefix; prerelease versions are covered only with `Previews`. Ranges for the same type must not overlap; `NewRegistry` returns an error if they do. |
| `Previews` | Include prerelease API versions (e.g. `2024-01-01-preview`), matched by date. Off by default: previews often behave differently. |
| `Enforce`, `VerifiedThrough` | Start with `Enforce: false` (advisory): every finding is a warning, and replacement, request and drift rules never run. Set `Enforce: true` and `VerifiedThrough` to the newest API version the rules were confirmed live with, once they are. For later API versions the plugin is advisory again until someone re-verifies and moves `VerifiedThrough`. |
| `Versioned []VersionedRules` | Rules that hold for part of `Versions` only, each set with its own `VersionRange` inside the plugin's: a property added in a later API version (`From`), or a behavior that ended (`Until`). `Rules` keeps what holds in every version. A version gets `Rules` plus every set that contains it; sets only add rules. Lists, `Validate` checks and `Requirements` are appended, the plugin's first; `CustomizeDiff` runs the plugin's first. `Unsupported`, and a path in `Deprecated`, `Defaults`, `Transitions`, `Equivalent` or `ListKeys`, may be set by only one set that applies to a version; `NewRegistry` returns an error otherwise. Versions no set covers and `Rules` leaves empty get no plugin. For a different `Enforce` mode per range, declare separate plugins with non-overlapping `Versions`. |
| `Unsupported string` | For a type `azapi_resource` cannot manage, e.g. one the API has no GET for: an `Error` finding at `type` in every plan, with this message. It reads as a predicate on the type and names the resource to use instead. |
| `Validate map[string][]Check` | Every check runs on every known, non-null value at the path. A missing, null, `Unknown` or `Hidden` value is skipped. Add only what bicep does not already declare: bicep schema validation enforces closed enums, but most Azure enums are extensible (an open union of the known values and any string), which it accepts unchecked. `KnownValues` reports values the definition does not list as warnings, so a value Azure added later is never blocked. Wrap a check in `AsWarning(check)` when Azure accepts and stores the values it rejects, e.g. a tenant ID that is not a UUID: its failures are warnings. |
| `Deprecated map[string]string` | A `Warning` finding with the message for every known, non-null value at the path. |
| `Defaults map[string]any` | The value Azure assumes when the property is omitted, read by value conditions and the prior side when `Remote` is available but lacks the property (see Fallback). |
| `ForceNew []string` | Effect `replace`. Update only. Triggers when the plan sets the path to a value that is not the same as the prior side (see Same value), or to `Unknown`. A removal does not trigger it. |
| `Requirements []Requirement` | "When `When` holds, `Then` must hold", checked against `Planned`; a violation is a finding at `Path`. An empty `When` always holds. A condition is not known when a value it reads is `Unknown`, or absent with no fallback; the requirement is then skipped. `On` restricts it to `Create` or `Update`, `Severity: Warning` makes it a warning, and `ForEach(arrayPath, r)` checks `r` per element. `Message` may use `{<path>}` placeholders, e.g. `{kind}` or `{.tenantId}`. Shorthands: `RequiredWhen`, `ConflictsWith`, `ExactlyOneOf`, `AtLeastOneOf`. |
| `Transitions map[string][]Transition` | Create and update. Maps the path of a property to an ordered list of rules for how it may change. The first rule whose `From` (prior), `To` (planned) and `Change` (both) match decides: `Allow`, `Reject` (finding), `Warn` (warning finding) or `Replace` (effect `replace`; the path's ID has that effect when any of its rules replaces); `Outcome` has no default, and every outcome but `Allow` needs a `Message`. No match allows the change. Unchanged values (see Same value) are never checked. A removal reaches only rules whose `To` is set, so it takes `To: Removed`. `Message` may use `{from}` and `{to}`. |
| `Retired []Retirement` | From `Since` (YYYY-MM-DD, empty = already): a planned value in `Values` is an error when the plan introduces it and a warning when the prior side already has it. With `Severity: Warning` it is always a warning, for a value Azure still accepts although it no longer honors it or advises against it. `Diff.Date` is the evaluation date. |
| `CustomizeDiff []CustomRule` | Plan-time logic the declarative rules cannot express (see `checkAccountSkuChange`). Each rule has an `ID`, a `Path` and a `Summary` for the docs, and `Replace: true` when its `Check` may return `Replace`; its effect is then `replace`. Return `Findings` for plans the API will reject, and `Replace` for changes it cannot apply in place. |
| `RemotePaths []string` | More paths whose remote values are kept for `Diff.Remote`, for `CustomizeDiff`. The paths the declarative rules read are kept without being listed. |
| `PreserveChildren []RequestRule` | Effect `request`. Update only: when the request omits the property, the value Azure has is copied in, reduced to writable properties; missing parent objects are created. For child collections the API deletes when a PUT of the parent omits them, e.g. ExpressRoute peerings. |
| `ResendImmutable []RequestRule` | Effect `request`. Update only: when the request has the parent object but omits the property, the value Azure has is copied in. For a `ForceNew` property the API requires with every update of its parent. |
| `OmitOnUpdate []RequestRule` | Effect `request`. Update only: deleted from the request, for a property the API applies only on create and mishandles on update, e.g. Key Vault's `createMode`. The configured value stays in the plan and state. With `SendChanges: true` only a value that is the same as Azure's (see Same value; `Defaults` when Azure does not report the property) is deleted, so a change the API cannot apply is sent and rejected instead of dropped silently; `PreparePut` then needs `Put.Remote`, and without it sends the value. An explicit `null` is always deleted: it sets nothing, and the API can reject it like any other value. |
| `ClearOnRemove []RequestRule` | Effect `request`. Update only: sends `null` for a property the request omits, when the configuration set it at the last create or update (`Put.Owned`, from `OwnedPaths`) and Azure still has it. A value set outside Terraform or imported is never cleared. |
| `RequiredOnCreate []RequiredValue` | Effect `request`. Create only: sends `Value` when the request omits the property and `When` holds, for a property the API requires although its definition marks it optional. Needs `Upstream`: the spec fix that removes the rule. |
| `Equivalent map[string]Equivalence` | The remote value at the path counts as the configured value when the equivalence holds, and the configured value is kept. Items of a list matched by `ListKeys` also match when their key values are equivalent. An array and its elements share one path (`a.list` and `a.list[]` both address `a.list`), so only one of them may be a key; `NewRegistry` returns an error otherwise. For an array of strings compared as a set, key the array: `"properties.items": SetIgnoreCase`. |
| `ListKeys map[string]string` | Comma-separated keys that identify the elements of an array of objects; the default `list_unique_id_property`. The resource's own `list_unique_id_property` entries win. |

**Built-in checks:**
- Enums: `KnownValues(extra...)` and `DelimitedKnownValues(sep, extra...)` accept, ignoring case, the values the bicep definition of the configured API version declares at the path, plus `extra`. The values come from the definition, so they follow each API version and need no list in the plugin; use `extra` only for values the API accepts although some versions' definitions omit them. They must be direct checks of a `Validate` path, not inside `All` or `Any`. `OneOfIgnoreCase(values...)` and `DelimitedOneOfIgnoreCase(sep, values...)` take a fixed list, for paths where bicep declares no values.
- Strings: `StringLength(min, max)`, `StringMatch(pattern, message)`, `StringNotMatch(pattern, message)`, `Forbid(reason, values...)`
- Formats: `UUID`, `IPv4OrCIDR(MaxPrefix(n), PublicOnly())`, `ResourceID(types...)`, `URL(schemes...)`, `ISO8601Duration(min, max)`, `RFC3339`, `Base64`, `JSONString`
- Numbers: `IntBetween(min, max)`, `IntAtLeast(min)`, `IntAtMost(max)`, `IntOneOf(values...)`, `FloatBetween(min, max)`
- Collections: `MinItems(n)`, `MaxItems(n)`, `MaxEntries(n)`, `UniqueBy(keys...)`
- Combinators: `All(checks...)`, `Any(checks...)`, `AsWarning(check)` (a direct check of a `Validate` path only, like `KnownValues`)

For anything else, use `CheckFunc(func(v any) error)`. A check's error message must read as a predicate on the value: `must be between 7 and 90, got 100`, or `cannot be false: <reason>`.

**Conditions:** `Equal`, `OneOf`, `HasPrefix`, `Compare(path, op, n)`, `ComparePaths(a, op, b)` with `LessThan`, `AtMost`, `GreaterThan`, `AtLeast`, `EqualPaths(a, b)`, `Present`, `Absent`, `Empty`, `And`, `Or`, `Not`. Strings compare ignoring case and Go integers as JSON numbers.

**Transition matchers and constructors:** `Is(values...)`, `IsNot(values...)`, `IsTrue`, `IsFalse`, `IsSet`, `Unset`, `Creating`, `IsUnknownValue`, `Removed`; `Change` matchers `Decreased`, `Increased`, `Downgrade(order...)`, `Upgrade(order...)`; constructors `Immutable(message)`, `OneWay(from, to, outcome, message)`, `NoDecrease(outcome, message)`, `NoDowngrade(order, outcome, message)`. Choose `Replace` when a new resource can take the planned value, and `Reject` when it cannot: the API refuses the value on create, or the deleted resource keeps the name (a Key Vault stays soft-deleted). `Immutable` rejects; for a property a new resource can take, use `ForceNew` instead.

**Equivalences:** `IgnoreCase` (also for resource IDs), `CSVSetIgnoreCase(sep)`, `SetIgnoreCase` (string lists in any order and case), `IPv4HostAsCIDR32`, `Location`, `JSONText`, `RFC3339Equal`.

## Resolve gate

`catalog/catalog_test.go` (`TestRulesResolveInEveryVersion`) runs for every plugin and every embedded API version inside its range. A plugin with `Versioned` rules is checked piece by piece, so each set is checked only in the versions it applies to:

- **Paths:** every path a rule reads must exist in the bicep definition: the keys and paths of every `Rules` field, the paths conditions and message placeholders read, `ForEach`-relative paths under their array (`<array>[].<path>`), `UniqueBy` keys (`<path>[].<key>`) and `ListKeys` keys (`<path>[].<key>`). Resolution looks through the resource envelope, unions and discriminated objects.
- **Literals:** every `OneOfIgnoreCase` and `DelimitedOneOfIgnoreCase` check must accept every string literal that bicep declares at that path, and every `KnownValues` path must declare at least one. To forbid a value that bicep declares, use `Forbid`.
- **Defaults:** every `Defaults` value must be accepted by the bicep type at its path (kind, literals, integer bounds).
- **Coverage:** the plugins of a type must match at least one embedded version.
- **Not checked:** paths used inside `CustomizeDiff`. Cover each branch with an acceptance case.

When the gate fails, fix the rule; move a rule that only some versions support into a `Versioned` set; or narrow the range by moving `From` or setting `Until`. Don't skip versions or weaken the test.

## Adding a plugin

1. **List the embedded versions.** For example: `jq -r '.resources | keys[] | select(ascii_downcase | startswith("microsoft.keyvault/vaults@"))' internal/azure/generated/index.json`. Each entry's `$ref` points to its bicep `types.json` under `internal/azure/generated/`.
2. **Collect rules.** Only add rules that bicep schema validation doesn't already enforce and that the API really applies. Good sources are the AzureRM resource's schema and validation functions, the REST spec (`x-ms-mutability` create-only properties, `x-ms-identifiers` list keys, open enums, defaults), and API errors observed live. Every such source gives a lead, not a rule: a create-only property may still not survive delete-and-recreate, and a spec default is not necessarily what Azure sends back. Confirm behavior live before a rule gets an effect beyond diagnostics. Where AzureRM validates an enum with `StringInSlice(PossibleValuesFor…())` and bicep's union is open, use `KnownValues`. Keep the plugin's doc comment short: say which rules were confirmed live, with which API version, and don't cite other providers.
3. **Write `internal/plugins/services/<service>/<type>.go`.** It exports `func <Type>() plugins.Plugin`, and its package is named after the resource provider (`keyvault`).
   - Prefer the declarative fields, written inline in the `Rules` literal so each rule shows the paths it reads.
   - Every request rule needs `Evidence`: how the API behavior it works around was confirmed, both for an omitted value and for an explicitly cleared one. `NewRegistry` rejects a request rule without it. Add `Upstream` when an API or spec fix would make the rule unnecessary.
   - Use `CustomizeDiff` only when the declarative rules can't express the behavior. A helper that another plugin could use goes in `internal/plugins`, not in the service package.
   - Never import Terraform framework packages.
4. **Pick the range.** Set `Versions` to the oldest version in which the plugin's `Rules` hold, and leave it open. Put rules on a property added later in a `Versioned` set starting at the version that adds it. For a behavior that changed, put the old rules in a set ending at that version and the new ones in a set starting there. Older versions then keep every rule that still applies to them.
5. **Register the plugin.** Add `<Type>()` to `Plugins()` in `services/<service>/registration.go`. For a new service, create that file, with the package doc comment, and add the service to `Services` in `catalog/catalog.go`, which builds `Registry`.
6. **Write the acceptance suite in `internal/plugins/services/<service>/<type>_test.go`** (package `<service>_test`) for an enforced plugin; see [Acceptance tests](#acceptance-tests). Declare `func <type>Suite() acceptance.Suite` and `func TestAcc<Type>(t *testing.T) { acceptance.Run(t, <type>Suite()) }`, and pass every suite of the service to `acceptance.RequireCoverage(t, <service>.Plugins(), ...)` in `TestPluginCoverage` in the service's `coverage_test.go`. For a new service, create that `coverage_test.go`: `catalog/acceptance_test.go` fails for a service directory missing from `catalog.Services`, and for a service with an enforced plugin but no `TestPluginCoverage`. An advisory plugin keeps plain unit tests until it is enforced.
7. **Run the suite live** before setting `Enforce` or moving `VerifiedThrough` (see [Acceptance tests](#acceptance-tests)). It creates billable Azure resources, so only a human with credentials runs it.
8. **Update the docs.** In `docs/guides/feature_resource_plugins.md` under "Covered resource types", add `### <ARM type> (API versions <From> and later, enforced through <VerifiedThrough>|advisory)` with the subsections Validation, Plan-time checks, Replacement, Request adjustments and Drift. Run `go generate` (or `go run ./internal/tools/genplugindocs`) to update the rule reference; `TestGuideRuleReference` fails until you do. Add a `CHANGELOG.md` entry under `ENHANCEMENTS`.
9. **Verify** with `go test ./internal/plugins/...`, which includes the resolve gate, the docs test and the acceptance coverage gate.

## Acceptance tests

Every rule of every enforced plugin has a case that switches it off and on. Live cases run against Azure; offline cases, for the few branches no live case can reach, run against the plugin engine only (see below). A suite (`acceptance.Suite`) names the plugin by `Type` (and `Versions`, when the catalog declares several plugins for the type), a `Fixture` (the resource envelope, e.g. `kind` and `sku`, and HCL for dependencies), a `Gating` body and `Case`s. Bodies are `acceptance.M` maps. The suite runs the declaration `catalog.Services` registers for the type, so it cannot test a copy that differs from what the provider ships. Each case names the rule IDs it exercises and a `Script`:

| Script | On (the rules enabled) | Off (`disabled_rules` lists the case's rules) |
|---|---|---|
| `FlagsOnCreate`, `WarnsOnCreate` | the plan reports an error / warning naming the rules and containing `expect` | the plan is clean; the `Evidence` applies with schema validation off |
| `RejectsChange`, `WarnsOnChange` | the same for an update from `from` to `to` | the same |
| `ReplacesOnChange` | the update is planned as a replacement (`.Saying(fragment)` checks its message) | the plan updates in place; the `Evidence` applies it |
| `KeepsInPlace` | the update is planned in place: a default or an allowed transition | – (see below) |
| `Preserves`, `Omits`, `SendsOnCreate` | the plan reports the request edit; the apply succeeds and the `RemoteCheck`s hold on a GET | the `Evidence` applies the same body without the edit |
| `NoDrift` | the remote body (the `RemoteCheck`s, on a GET) plans no change; planning each rule's `Changes` body, a genuine change of that rule's property only, plans an update | the refresh plan is not empty |
| `NoDiff` | another client writes `from` (schema validation off); planning `to`, an equivalent spelling, plans no change; planning each rule's `Changes` body plans an update | the plan is not empty |

`KeepsInPlace` has no live off-half: disabling a replace rule can only remove a replacement, so the off plan would update in place too. Its counterfactual is offline instead: the gate requires a mutant, such as the plugin without the `Defaults` entry or allowing `Transitions` entry the case is about, to make the case plan a replacement, and the rule to have a `ReplacesOnChange` or `RejectsChange` case as well. No script exercises a `ResendImmutable` or `ClearOnRemove` rule, and cases run only at `VerifiedThrough`, as no enforced plugin has such a rule or a `Versioned` set yet: the plugin that does is advisory and needs no suite. Add the script kind, or a per-case API version, with the first enforced plugin that needs one.

azapi plans no update for a body that only adds or removes what Azure already returns, so the `to` of an update script must also change another property for the request to be sent. That property must be set in `from` too: once an evidence update Azure applies has written it, going back to a `from` that omits it leaves Azure's value, and `to` would plan no update.

A change script's `.Through(body, remote...)` first updates the resource from `from` to `body` with every rule on, so Azure holds values the configuration no longer sets, e.g. a create-only property an update omitted, which the prior state lacks; the `RemoteCheck`s hold after that update, and offline they make the remote document the rules read. The case's rules must say nothing about that update, live and offline, offline cases included. A request script with `.NullShowsDiff()` sets a property Azure keeps to an explicit `null`: `azapi_resource` refreshes the value Azure returns into the state, so the plan after the update is expected to update the resource again. That perpetual diff is azapi's, not the plugin's; a configuration avoids it with `ignore_null_property = true`, which strips the null before the plugin sees it.

`Evidence` states what Azure does without the rule: `AzureRejects(pattern)` (the apply fails with a matching error), `AzureIgnores(checks...)` (the apply succeeds but Azure keeps other values, so the refresh plan is not empty), `AzureAccepts(checks...)` (the apply succeeds and the refresh plan is empty), or, for warnings only, `NoEvidence(reason)`. When the evidence of a `ReplacesOnChange` or request case applies, the state keeps the applied body, so the case removes the resource and sets it up again under a new name, as a soft-deleted Key Vault keeps its name. Each rule's finding needs its own evidence: a diagnostic case names more than one rule only when no body breaks one of them alone, e.g. not the per-property requirements `RequiredWhen` declares, which Azure may answer differently. An error needs `AzureRejects` or `AzureIgnores`: when Azure accepts and stores a value, the rule reports a warning instead (`plugins.AsWarning`, `Requirement.Severity`, `Retirement.Severity`), and its case is `WarnsOnCreate` or `WarnsOnChange`. A `ReplacesOnChange` or request case may use `AzureAccepts` to show a request the rule leaves alone, such as an update omitting an unchanged read-only value, only if each of its rules also has a live case whose evidence is `AzureRejects` or `AzureIgnores`. A request rule needs live cases for both a set (or omitted) value and an explicit `null`, the two its `Evidence` covers; `Suite.WithoutNullCase` waives the `null` case of a rule, by ID, with the reason the case cannot be written. Values that the live configuration computes are written `acceptance.Expr("<terraform expression>", <offline value>)`; never write a real tenant, subscription or principal ID into a suite. `acceptance.TenantID` and `acceptance.ObjectID` read the tenant and principal from `data.azapi_client_config`, with placeholder UUIDs offline. Build them from values known at plan time (`data.azapi_client_config.current.subscription_id`, a resource's `name`): a value known only after apply hides the property from the plugin's plan, and its offline value must then be `plugins.Unknown`. A case with `Expensive: true` runs live only with `ARM_PLUGIN_ACC_EXPENSIVE=1`.

**Offline cases.** A case with `Offline` set is not a live test: it is a dry evaluation of a rule branch no live case can reach. `Offline` must be one of the documented reasons, `acceptance.OfflineRetired` (Azure no longer creates the resources the branch is about), `OfflineRegistration` (the branch needs a subscription registration test subscriptions lack), `OfflineUnknownUntilApply` (a planned value known only after apply) or `OfflineIrreversible` (reaching the branch leaves a resource that cannot be deleted). The gate also requires each offline case to be the only case that fails for some mutant: an offline case whose every check a live case or a generated edge variant already makes adds nothing, and must be removed.

**Generated cases.** Every suite also gets, under the `gating` tier, a `policy` case that plans `Gating` (a body with a rule error) with `resource_plugins.enabled = false` and `resource_plugin = "off"` (no rule reports), the inherited mode (the error fails the plan), an unknown ID in `disabled_rules` (the provider rejects the policy), `allowed_effects` without the type (diagnostics still fail the plan; a warning names the effects that do not run), the earliest embedded stable API version after `VerifiedThrough` (the error is downgraded to the warning "Configuration may be rejected by Azure") and the latest embedded preview in the range (no rule runs unless `Previews`; then the error is downgraded). Variants a plugin has no behavior for are left out: `allowed_effects` for a plugin with diagnostics only, a later version when none is embedded. An `ignoreBodyChanges` case takes the first live `RejectsChange` or `ReplacesOnChange` case without a `Through` body that changes only its rules' paths, and checks that with those paths in `ignore_body_changes` the change plans nothing. No variant is generated for a version before a `Versioned` set's `From`: only the advisory network plugin has `Versioned` sets, and advisory plugins have no suite.

**Offline gate.** `go test ./internal/plugins/...` runs `TestPluginCoverage` for each service and `catalog/acceptance_test.go`. The gate replays each case offline against the plugin engine, the way `azapi_resource` drives it: the plan of every body with the rules on, off and with schema validation off, including azapi's embedded schema validation, the request edits and the drift comparison. This duplicates a slice of `azapi_resource` on purpose: it runs every case, mutant and variant in seconds without Azure or a Terraform binary, and the live run checks the same expectations against the real provider. `RequireCoverage` fails when:

- a declaration passed to it is not the one `catalog.Registry` holds (compared by range, enforcement, `VerifiedThrough`, rule IDs, effects, paths and summaries), or a suite's `Type` does not resolve to exactly one of the declarations;
- an enforced plugin has no suite, or a rule of a verified compiled plugin (one per range its `Versioned` sets mark out, counting a range that holds `VerifiedThrough`) has no case;
- a case does not behave as its script says: every rule it names must report, with the script's severity; a drift script needs a `Changes` body for each of its rules, and only for them, that changes only that rule's property and still shows a difference with every rule on. With the case's rules off, every plan of a case, its evidence request included, must report, replace and edit nothing of them, as the live steps expect. The evidence request of a diagnostic, replacement or request case must plan cleanly and send the planned value of each rule's property, a `null` or a missing value included: a request that is not sent, or that lacks a value `to` has or has one `to` omits, is not what the evidence is about. With every rule on, a request case must send the rule's edit: nothing for `OmitOnUpdate`, `null` for `ClearOnRemove`, the `Value` for `RequiredOnCreate` and the value Azure has for the others, so a rule that reports an edit it does not make fails. As in `azapi_resource`, a body that fails validation is not planned further. Or a generated edge variant of it fails; for a path through an array, every element is set, and the variants plan on past validation errors, so a property the schema requires is checked too: each rule's value unknown until apply reports nothing of the rule and plans no request edit; removed from `to`, or null, it reports nothing and plans no replacement of the rule (a transition may warn), and a request rule sends the same request for both. A request rule's path that `to` leaves unset gets the same variants with the value set where its parent is; a path ending in `[]` also gets them for each element. An update without the remote values azapi keeps reports, replaces and edits nothing the update with them does not; planning `to` again once applied reports nothing of the case's rules that creating `to` does not, and replaces nothing;
- a case's evidence is `AzureAccepts` where an error or a rule without other evidence needs `AzureRejects` or `AzureIgnores` (see above);
- a diagnostic case names two requirements of one group, with the same message and severity about different properties, as `RequiredWhen` declares: each needs its own case, with the others' properties set, and its own evidence;
- a request rule of a verified compiled plugin has no live case that sets or omits its property, or none that sets it to an explicit `null` and no `WithoutNullCase` waiver; or a waiver is not for a request rule, gives no reason, or waives a rule that has a `null` case;
- a body, `Through` body, `Changes` body or `RemoteCheck` value of a case does not render as HCL;
- a gating variant does not behave as described above;
- a mutant of the plugin passes every case. Mutants remove one `Validate` check, `Transitions` entry, `Retired` value, `Defaults` entry or `Versioned` set (one whose range holds a verified version) at a time, or a whole rule (each `Requirements` entry, `ForceNew` path, request rule, `Equivalent` entry and `CustomizeDiff` rule); or flip one severity (`AsWarning` on a `Validate` check, `Requirement.Severity`, `Retirement.Severity`), a `Transitions` outcome between `Reject` and `Warn`, or an `OmitOnUpdate` rule's `SendChanges`. A mutant `NewRegistry` rejects cannot ship and is left out. A mutant is killed only by a case that fails when replayed against it, or that it no longer covers. A mutant that survives is a missing case, or a declaration with no observable effect, which should be removed;
- an offline case is not the only case some mutant fails, or a `KeepsInPlace` case fails for no mutant when replayed against it. Cases of a `CustomizeDiff` rule are exempt from both, as the mutants cannot take Go code apart: an offline case such as `skuUnknownUntilApply` checks a branch of it no mutant removes.

**Live run.** Live tests skip unless `TF_ACC` is set to any non-empty value, as terraform-plugin-testing requires, and `ARM_PLUGIN_ACC` is exactly `1`, so `make testacc` doesn't create plugin resources:

```sh
TF_ACC=1 ARM_PLUGIN_ACC=1 ARM_TEST_LOCATION=eastus \
  go test ./internal/plugins/services/keyvault -run 'TestAccVaults/plan' -v -timeout 3h
```

Subtests are grouped by tier, `TestAcc<Type>/<tier>/<case>`: `gating` (the generated cases), `plan` (no resource of the type is created; the resource group and the fixture's template resources, e.g. a vault, still are, and a case whose evidence Azure rejects still sends the create), `lifecycle` and `expensive`. Each step's diagnostics are recorded from the provider server and compared with the case's expectations when the next step starts, and the last step's once the test ends. Expectations match findings by their rule marker, so a case does not check the order of findings: the order is the engine's (see Order under Paths), the same for every plugin rather than something Azure decides, and `azapi_resource` lists the findings of one attribute in that order; each apply is followed by an ARM GET for the `RemoteCheck`s. Plan-only checks of the planned action read the plan after the refresh, so a replacement the refresh causes shows.

**Scope.** The suites test the plugins' rules, and through the live run how `azapi_resource` wires them in. What no suite reaches stays in `internal/services`: `TestAccGenericResource_resourcePluginsRoleAssignments` in `azapi_resource_plugins_test.go` for the advisory role assignment plugin, and the `TestResourcePluginsBoundary_*` tests in `azapi_resource_plugins_boundary_test.go` for wiring with a fake ARM client, which the offline gate's replay of the engine does not cover: `Create` and `Update` sending what `PreparePut` edits, with the GET `PutNeedsRemote` asks for; an explicit HCL `null` reaching the plugin as a null; no replacement under the inherited mode, `ignore_body_changes` with an unknown planned body, advisory request rules denied, a mode change alone, a stale remote snapshot and `clear_on_remove` with an update.

`acceptance/deps_test.go` keeps the framework out of the provider binary and terraform-plugin-testing out of `catalog`. The provider binary itself already imports terraform-plugin-testing, through `internal/services` and `internal/acceptance`; that predates the plugins.

## Limits

`body` is a single Dynamic attribute. Terraform accepts a planned value only if it equals the config value or the prior state value, so a plugin cannot:

- show defaults in the plan,
- plan nested computed values,
- redact individual fields,
- make the plan name the field that forces replacement (Terraform shows `body`; the adapter adds a warning naming the path).

`Remote` holds only the values of the paths the rules read, as of the last GET. Lifecycle behavior around the requests (soft-delete recovery and purge, readiness waits, implicit locks, request sequencing, reading the parent resource) is not supported.
