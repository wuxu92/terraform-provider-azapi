# Resource plugins

A resource plugin is a set of curated rules for one ARM resource type over a range of API versions. `azapi_resource` applies these rules at runtime. Plugins never change the `azapi_resource` schema. They add plan-time diagnostics, replacement decisions and request adjustments, and they can declare that a remote value is the configured value written differently; `azapi_resource` then keeps the configured value in state, as `ignore_casing` does, so the difference never shows in a plan.

Plugins are off by default. They are enabled with the provider argument `enable_resource_plugins = true` or the environment variable `ARM_ENABLE_RESOURCE_PLUGINS=true`. When they are off, or when no plugin covers the configured `type`, `azapi_resource` behaves exactly as before.

## Layout

| Path | Contents |
|---|---|
| `plugin.go` | `Plugin`, `Rules`, `VersionRange`, `Registry` (`NewRegistry`, `Lookup`) |
| `versioned.go` | `VersionedRules`, and how `NewRegistry` splits a plugin with versioned rules into one plugin per piece of its range |
| `checks.go` | The `Check` interface and the built-in checks |
| `conditions.go` | `Condition` and its constructors, `Requirement` and its shorthands, `Phase` |
| `transitions.go` | `Transition`, its matchers and constructors, `Outcome`, `Retirement` |
| `equivalence.go` | `Equivalence` and the built-in equivalences |
| `engine.go` | `Validate`, `PlanDiff`, `PreparePut`, `RemoteDocument`, `Equivalent`, `ListKeys`, `Diff`, `DiffResult`, `Put`, `StripRule`, `Finding`, `Severity`, `Unknown` |
| `path.go` | ARM JSON path syntax and `Value(doc, path)` |
| `values.go` | Document helpers for `CustomizeDiff` and `BeforePut`: `String`, `IsUnknownAt`, `Findingf`, `Set`, `SetIfAbsent`, `Delete` |
| `resolve.go` | `Resolve`: checks rules against one bicep definition |
| `catalog/` | `Registry`, which collects the plugins of every service, and the resolve-gate test |
| `services/<service>/` | The plugins of one Azure resource provider: `registration.go` with `Plugins()`, and one file per ARM type, e.g. `services/keyvault/vaults.go` |
| `../services/azapi_resource_plugins.go` | The adapter: plugin lookup, document building, diagnostics, remote values in private state, drift options |
| `../../docs/guides/feature_resource_plugins.md` | User docs, one section per covered type |

Helpers that more than one plugin can use belong in this package (`internal/plugins`), never in a service package.

## Runtime flow

The adapter looks up the plugin with `catalog.Registry.Lookup(resourceType, apiVersion)`, using the `type` attribute (`<type>@<version>`). The lookup is case-insensitive on the type and matches the version by date. It returns the rules for that version: the plugin's `Rules` plus every `Versioned` set whose range contains it.

| `azapi_resource` stage | Rules | Input | Outcome |
|---|---|---|---|
| `ValidateConfig` during plan, after bicep `schemaValidate` (a schema error does not skip it). Terraform's validate walk runs before the provider is configured, so plugins don't run there, and `terraform validate` never runs them. Skipped when `schema_validation_enabled = false`. | `Validate`, `Deprecated` | Config document; `name` includes provider default naming. The bicep definition of the configured API version, for `KnownValues`. | Findings |
| `ModifyPlan`, after `replace_triggers_*` | `Unsupported`, even when `body` is not known yet; then `ForceNew`, `Requirements`, `Transitions`, `Retired` and `CustomizeDiff` | `Prior` = state document (nil on create), `Planned` = plan document, `Remote` = `RemotePaths` and `ForceNew` values from private state | Findings and replacements |
| `ModifyPlan` no-op check (`ignore_no_op_changes`) and `Read` | `Equivalent`, `ListKeys` | Configured body and GET response | The configured value is kept where it is equivalent to the remote value |
| `CreateUpdate`, just before the PUT | `KeepRemote` and `CreateOnly` (update only), `PutDefaults`, `Strip`, then `BeforePut` | `Put.Body` = final request body (after the `sensitive_body` merge, `ignore_body_changes` and `ignore_null_property`). `Put.Update` = the resource exists. `Put.Remote` = GET response on update when `KeepRemote`, `PutDefaults`, `Strip` or `BeforePut` is set, nil otherwise. The GET runs after the resource's `locks` are taken and is shared with `ignore_body_changes`. | The edited body is sent |
| `Read` and `CreateUpdate`, after the GET | `RemotePaths`, `ForceNew` | GET response | The values are kept in private state for the next plan |

`Enforce` decides how outcomes are reported:

| | `Enforce: true` | `Enforce: false` (advisory) |
|---|---|---|
| `Error` findings (the default severity) | Attribute error ("Invalid configuration") | Attribute warning; the plan continues |
| `Warning` findings | Attribute warning ("Configuration warning") | Attribute warning ("Configuration warning") |
| Replacements | `RequiresReplace(body)`, plus a warning naming the paths | Same as enforced |
| Request shaping and drift equivalence | Apply | Apply |

Findings at the paths `name` and `location` are attached to those attributes; all other findings are attached to `body`. The adapter renders each finding as ``"`<path>` <message>."`` and adds "Reported by the azapi resource plugin for `<type>`."

## The documents rules see

- **Validate and PlanDiff documents:** `body` as configured, plus `name`, plus `location`, `tags` and `identity` taken from the top-level attributes when `body` has none. `identity` has its ARM shape: `{"type": …, "userAssignedIdentities": {<id>: {}}}`. They never include `sensitive_body`.
- **Prior:** the state body as of the last refresh. Configured paths carry the remote value; a property the configuration never set is absent.
- **Remote:** the `RemotePaths` and `ForceNew` values of the last GET (refresh, create or update), so a plan with `-refresh=false` can see stale values. Nil on create and when the plugin declares neither. The values are kept with the rules of the API version that made the GET, so in the plan that changes the version in `type`, a path only the new version's rules list is absent until the next refresh.
- **Prior side:** `ForceNew`, `Transitions` and `Retired` read `Remote` when `Prior` lacks the property; `ForceNew` then reads `Defaults`.
- **Same value:** `ForceNew` and `Transitions` treat a planned value as unchanged when it equals the prior side (strings ignoring case) or is equivalent to it per `Equivalent`.
- **Fallback:** value conditions (`Equal`, `OneOf`, `HasPrefix`, `Compare`, `ComparePaths`, `EqualPaths`) read a property the plan omits from `Remote`, else `Prior`, else `Defaults`. On update an omitted property keeps its remote value, so a default is used only when nothing better is known. Presence conditions (`Present`, `Absent`, `Empty`) read the planned document only.
- **Value shapes:** values use encoding/json shapes: `string`, `float64`, `bool`, `[]any`, `map[string]any`, `nil`.
  - `plugins.Unknown` marks a value that won't be known until apply. Test it with `plugins.IsUnknown`.
  - When `body` itself is unknown, `Validate` and `PlanDiff` are skipped.
- **Key matching:** keys match exactly. Use the property casing from the bicep definition.

## Paths

- **Syntax:** dot-separated ARM property names, e.g. `name`, `location`, `properties.networkAcls.defaultAction`.
- **Arrays:** a `[]` suffix steps into every array element, e.g. `properties.accessPolicies[].objectId` or `properties.accessPolicies[].permissions.keys[]`. Map keys have no wildcard. `[]` is allowed in `Validate`, `Deprecated`, `Equivalent` and `ListKeys` keys only.
- **Relative paths:** inside `ForEach(arrayPath, r)`, a path starting with `.` is relative to the array element, e.g. `.tenantId`.
- **Helpers:** `plugins.Value(doc, path)` and the helpers built on it take paths without `[]`. Put new helpers in `values.go`, not in a service package, so every plugin can use them.
- **Finding paths:** findings carry concrete paths such as `properties.accessPolicies[0].objectId`.
- **Order:** `Validate` findings are ordered by rule path, then `Deprecated` by path. `PlanDiff` reports `ForceNew`, then `Requirements` in declaration order, then `Transitions` ordered by path, then `Retired`, then `CustomizeDiff`.

## Rules

| Field | Semantics |
|---|---|
| `Type` | ARM type, e.g. `Microsoft.KeyVault/vaults`. |
| `Versions` | `plugins.From("YYYY-MM-DD")`: an open range. Alternatively `VersionRange{From, Until}`, where `From` is inclusive and `Until` is exclusive. Versions are compared on their date prefix, so `-preview` versions fall in by date. Ranges for the same type must not overlap; `NewRegistry` returns an error if they do. |
| `Enforce` | Start with `false` (advisory). Set it to `true` only once the API behavior the rules predict has been confirmed live. It decides only how `Error` findings are reported: replacements from `ForceNew`, `Replace` transitions and `CustomizeDiff` are planned in both modes, so add them only for changes the API is known to refuse in place, e.g. AzureRM `ForceNew` attributes. |
| `Versioned []VersionedRules` | Rules that hold for part of `Versions` only, each set with its own `VersionRange` inside the plugin's: a property added in a later API version (`From`), or a behavior that ended (`Until`). `Rules` keeps what holds in every version. A version gets `Rules` plus every set that contains it; sets only add rules. Lists, `Validate` checks and `Requirements` are appended, the plugin's first; `CustomizeDiff` and `BeforePut` run the plugin's first. `Unsupported`, and a path in `Deprecated`, `Defaults`, `Transitions`, `Equivalent` or `ListKeys`, may be set by only one set that applies to a version; `NewRegistry` returns an error otherwise. Versions no set covers and `Rules` leaves empty get no plugin. For a different `Enforce` mode per range, declare separate plugins with non-overlapping `Versions`. |
| `Unsupported string` | For a type `azapi_resource` cannot manage, e.g. one the API has no GET for: an `Error` finding at `type` in every plan, with this message. It reads as a predicate on the type and names the resource to use instead. |
| `Validate map[string][]Check` | Every check runs on every known, non-null value at the path. A missing, null or `Unknown` value is skipped. Add only what bicep does not already declare: bicep schema validation enforces closed enums, but most Azure enums are extensible (an open union of the known values and any string), which it accepts unchecked. Limit those with `KnownValues`. |
| `Deprecated map[string]string` | A `Warning` finding with the message for every known, non-null value at the path. |
| `Defaults map[string]any` | The value Azure assumes when the property is omitted, read by value conditions (see Fallback) and by `ForceNew` when neither `Prior` nor `Remote` has the property. |
| `ForceNew []string` | Update only. Triggers when the plan sets the path to a value that is not the same as the prior side (see Same value), or to `Unknown`. Removing the path from the config does not trigger it. Its remote values are kept like `RemotePaths`. |
| `Requirements []Requirement` | "When `When` holds, `Then` must hold", checked against `Planned`; a violation is a finding at `Path`. An empty `When` always holds. A condition is not known when a value it reads is `Unknown`, or absent with no fallback; the requirement is then skipped. `On` restricts it to `Create` or `Update`, `Severity: Warning` makes it a warning, and `ForEach(arrayPath, r)` checks `r` per element. `Message` may use `{<path>}` placeholders, e.g. `{kind}` or `{.tenantId}`. Shorthands: `RequiredWhen`, `ConflictsWith`, `ExactlyOneOf`, `AtLeastOneOf`. |
| `Transitions map[string][]Transition` | Create and update. Maps the path of a property to an ordered list of rules for how it may change. The first rule whose `From` (prior), `To` (planned) and `Change` (both) match decides: `Allow`, `Reject` (finding), `Warn` (warning finding) or `Replace`; `Outcome` has no default, and every outcome but `Allow` needs a `Message`. No match allows the change. Unchanged values (see Same value) are never checked. A removal (planned absent, prior set) reaches only rules whose `To` is set, so it takes `To: Removed`. `Message` may use `{from}` and `{to}`. |
| `Retired []Retirement` | From `Since` (YYYY-MM-DD, empty = already): a planned value in `Values` is an error when the plan introduces it and a warning when the prior side already has it. |
| `CustomizeDiff func(Diff) DiffResult` | Plan-time logic the declarative rules cannot express (see `checkAccountSkuChange`). Return `Findings` for plans the API will reject, and `Replace` for changes it cannot apply in place. |
| `RemotePaths []string` | Remote values kept from the last GET for `Diff.Remote`. Use it when a rule must see a value the configuration may not set, e.g. a property set outside Terraform. |
| `PutDefaults []PutDefault` | A property the API requires in every request, sent when the request omits it (absent or null) and `When` holds for the request (an empty `When` always holds): the remote value on update, so an existing resource keeps its setting, else `Value`. Missing objects on the way are created. Defaults apply in order. Example: `{Path: "properties.accessTier", Value: "Hot", When: OneOf("kind", "BlobStorage", "FileStorage", "StorageV2")}`. |
| `KeepRemote []string` | Update only. Copied from the remote resource when the request has the parent object but omits the property, e.g. a sibling the API drops when the parent object is replaced. |
| `CreateOnly []string` | Update only. Deleted from the request: a property the API applies only on create and mishandles on update, e.g. Key Vault's `createMode`. The configured value stays in the plan and state. Array markers are not allowed. |
| `Strip []StripRule` | Deleted from the request when `When` holds for it. |
| `BeforePut func(*Put)` | Edits `Put.Body` in place after the declarative request rules. Use it only for request shapes the API requires that they cannot express; the change does not appear in the plan. |
| `Equivalent map[string]Equivalence` | The remote value at the path counts as the configured value when the equivalence holds, and the configured value is kept. Items of a list matched by `ListKeys` also match when their key values are equivalent. An array and its elements share one path (`a.list` and `a.list[]` both address `a.list`), so only one of them may be a key; `NewRegistry` returns an error otherwise. For an array of strings compared as a set, key the array: `"properties.items": SetIgnoreCase`. |
| `ListKeys map[string]string` | Comma-separated keys that identify the elements of an array of objects; the default `list_unique_id_property`. The resource's own `list_unique_id_property` entries win. |

**Built-in checks:**
- Enums: `KnownValues(extra...)` and `DelimitedKnownValues(sep, extra...)` accept, ignoring case, the values the bicep definition of the configured API version declares at the path, plus `extra`. The values come from the definition, so they follow each API version and need no list in the plugin; use `extra` only for values the API accepts although some versions' definitions omit them. They must be direct checks of a `Validate` path, not inside `All` or `Any`. `OneOfIgnoreCase(values...)` and `DelimitedOneOfIgnoreCase(sep, values...)` take a fixed list, for paths where bicep declares no values.
- Strings: `StringLength(min, max)`, `StringMatch(pattern, message)`, `StringNotMatch(pattern, message)`, `Forbid(reason, values...)`
- Formats: `UUID`, `IPv4OrCIDR(MaxPrefix(n), PublicOnly())`, `ResourceID(types...)`, `URL(schemes...)`, `ISO8601Duration(min, max)`, `RFC3339`, `Base64`, `JSONString`
- Numbers: `IntBetween(min, max)`, `IntAtLeast(min)`, `IntAtMost(max)`, `IntOneOf(values...)`, `FloatBetween(min, max)`
- Collections: `MinItems(n)`, `MaxItems(n)`, `MaxEntries(n)`, `UniqueBy(keys...)`
- Combinators: `All(checks...)`, `Any(checks...)`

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
- **Not checked:** paths used inside `CustomizeDiff` and `BeforePut`. Cover them with unit tests.

When the gate fails, fix the rule; move a rule that only some versions support into a `Versioned` set; or narrow the range by moving `From` or setting `Until`. Don't skip versions or weaken the test.

## Adding a plugin

1. **List the embedded versions.** For example: `jq -r '.resources | keys[] | select(ascii_downcase | startswith("microsoft.keyvault/vaults@"))' internal/azure/generated/index.json`. Each entry's `$ref` points to its bicep `types.json` under `internal/azure/generated/`.
2. **Collect rules.** Only add rules that bicep schema validation doesn't already enforce and that the API really applies. Good sources are the AzureRM resource's schema and validation functions, the REST spec, and API errors observed live. Where AzureRM validates an enum with `StringInSlice(PossibleValuesFor…())` and bicep's union is open, use `KnownValues`. Keep the plugin's doc comment short: say whether the rules were confirmed live, and don't cite other providers.
3. **Write `internal/plugins/services/<service>/<type>.go`.** It exports `func <Type>() plugins.Plugin`, and its package is named after the resource provider (`keyvault`).
   - Prefer the declarative fields, written inline in the `Rules` literal so each rule shows the paths it reads.
   - Use `CustomizeDiff` and `BeforePut` only when the declarative rules can't express the behavior. A helper that another plugin could use goes in `internal/plugins`, not in the service package.
   - Never import Terraform framework packages.
4. **Pick the range.** Set `Versions` to the oldest version in which the plugin's `Rules` hold, and leave it open. Put rules on a property added later in a `Versioned` set starting at the version that adds it. For a behavior that changed, put the old rules in a set ending at that version and the new ones in a set starting there. Older versions then keep every rule that still applies to them.
5. **Register the plugin.** Add `<Type>()` to `Plugins()` in `services/<service>/registration.go`. For a new service, create that file, with the package doc comment, and add `<service>.Plugins()` to `Registry` in `catalog/catalog.go`.
6. **Write unit tests in `internal/plugins/services/<service>/<type>_test.go`** (package `<service>_test`). Get the plugin with `plugins.NewRegistry(...)` and then `Lookup`, and write table tests:
   - `Validate`: a valid document gives no findings; each invalid document gives the expected finding path. Pass the definition from `azure.GetResourceDefinition` so `KnownValues` checks run.
   - `PlanDiff`: create (`Prior` nil), unchanged, changed, `Unknown`, and `Remote` for rules that read it.
   - `PreparePut`: create (`Update` false, `Remote` nil) and update (`Update` true).
   - `Equivalent` and `ListKeys`: `utils.UpdateObject` of the configured and remote bodies returns the configured body.
7. **Add an acceptance test.** Add `TestAccGenericResource_resourcePlugins<Type>`, named after the `<Type>()` function, to `internal/services/azapi_resource_plugins_test.go`, with these steps:
   - Plan-only with the flag off: the plan succeeds.
   - Plan-only with the flag on: an enforced plugin reports the expected errors; an advisory plugin's plan succeeds, because its findings are warnings.
   - Real applies for request shaping and update behavior. Configure values Azure writes back differently, so the test framework's empty-plan check after each apply covers the drift rules.

   This test creates billable Azure resources, so only a human with credentials runs it.
8. **Update the docs.** In `docs/guides/feature_resource_plugins.md` under "Covered resource types", add `### <ARM type> (API versions <From> and later, enforced|advisory)` with the subsections Validation, Plan-time checks, Request adjustments and Drift. Add a `CHANGELOG.md` entry under `ENHANCEMENTS`.
9. **Verify** with `go test ./internal/plugins/...`, which includes the resolve gate.

## Limits

`body` is a single Dynamic attribute. Terraform accepts a planned value only if it equals the config value or the prior state value, so a plugin cannot:

- show defaults in the plan,
- plan nested computed values,
- redact individual fields,
- make the plan name the field that forces replacement (Terraform shows `body`; the adapter adds a warning naming the path).

`Remote` holds only the `RemotePaths` and `ForceNew` values, as of the last GET. Lifecycle behavior around the requests (soft-delete recovery and purge, readiness waits, implicit locks, request sequencing, reading the parent resource) is not supported.
