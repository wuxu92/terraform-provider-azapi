# Resource plugins

A resource plugin is a set of curated rules for one ARM resource type over a range of API versions. `azapi_resource` applies these rules at runtime. Plugins never change the `azapi_resource` schema or state. They only add plan-time diagnostics, replacement decisions and request adjustments.

Plugins are off by default. They are enabled with the provider argument `enable_resource_plugins = true` or the environment variable `ARM_ENABLE_RESOURCE_PLUGINS=true`. When they are off, or when no plugin covers the configured `type`, `azapi_resource` behaves exactly as before.

## Layout

| Path | Contents |
|---|---|
| `plugin.go` | `Plugin`, `Rules`, `VersionRange`, `Registry` (`NewRegistry`, `Lookup`) |
| `checks.go` | The `Check` interface and the built-in checks |
| `engine.go` | `Validate`, `PlanDiff`, `Diff`, `DiffResult`, `Put`, `Finding`, `Unknown` |
| `path.go` | ARM JSON path syntax and `Value(doc, path)` |
| `values.go` | Document helpers for `CustomizeDiff` and `BeforePut`: `String`, `IsUnknownAt`, `Findingf` |
| `conditions.go` | `Condition` (`Equal`, `EqualWithDefault`, `OneOf`, `HasPrefix`, `Present`, `And`, `Or`, `Not`) and `Requirement` |
| `transitions.go` | `Transition`, its matchers and `Outcome` |
| `resolve.go` | `Resolve`: checks rules against one bicep definition |
| `catalog/` | `Registry`, which lists every built-in plugin, and the resolve-gate test |
| `<service>/` | One file per ARM type, e.g. `keyvault/vaults.go` |
| `../services/azapi_resource_plugins.go` | The adapter: plugin lookup, document building, diagnostics |
| `../../docs/guides/feature_resource_plugins.md` | User docs, one section per covered type |

## Runtime flow

The adapter looks up the plugin with `catalog.Registry.Lookup(resourceType, apiVersion)`, using the `type` attribute (`<type>@<version>`). The lookup is case-insensitive on the type and matches the version by date.

| `azapi_resource` stage | Rules | Input | Outcome |
|---|---|---|---|
| `ValidateConfig`, after bicep `schemaValidate`. Skipped when `schema_validation_enabled = false`. | `Validate` | Config document | Findings |
| `ModifyPlan`, after `replace_triggers_*` | `ForceNew`, `Requirements`, `Transitions`, then `CustomizeDiff` | `Prior` = state document (nil on create), `Planned` = plan document | Findings and replacements |
| `CreateUpdate`, just before the PUT | `BeforePut` | `Put.Body` = final request body (after the `sensitive_body` merge, `ignore_body_changes` and `ignore_null_property`). `Put.Remote` = GET response on update, nil on create. | The edited body is sent |

`Enforce` decides how outcomes are reported:

| | `Enforce: true` | `Enforce: false` (advisory) |
|---|---|---|
| Findings | Attribute error ("Invalid configuration") | Attribute warning; the plan continues |
| Replacements | `RequiresReplace(body)`, plus a warning naming the paths | Warning only; no replacement is planned |
| `BeforePut` | Runs | Runs |

Findings at the paths `name` and `location` are attached to those attributes; all other findings are attached to `body`. The adapter renders each finding as ``"`<path>` <message>."`` and adds "Reported by the azapi resource plugin for `<type>`."

## The document rules see

- **Validate and PlanDiff documents:** `body` as configured, plus `name`, plus `location` (taken from the top-level attribute when `body` has none). They never include `sensitive_body` or remote values.
- **Prior:** the body that was last applied, not the remote resource. A property the configuration never set is absent from it.
- **Value shapes:** values use encoding/json shapes: `string`, `float64`, `bool`, `[]any`, `map[string]any`, `nil`.
  - `plugins.Unknown` marks a value that won't be known until apply. Test it with `plugins.IsUnknown`.
  - When `body` itself is unknown, `Validate` and `PlanDiff` are skipped.
- **Key matching:** keys match exactly. Use the property casing from the bicep definition.

## Paths

- **Syntax:** dot-separated ARM property names, e.g. `name`, `location`, `properties.networkAcls.defaultAction`.
- **Arrays:** a `[]` suffix steps into every array element, e.g. `properties.accessPolicies[].objectId` or `properties.accessPolicies[].permissions.keys[]`. Map keys have no wildcard.
- **Where `[]` is not allowed:** in `ForceNew` paths, `Transitions` keys, `Requirement.Path`, condition paths and message placeholders; in `plugins.Value(doc, path)` and the typed helpers built on it (`String`, `IsUnknownAt`) for `CustomizeDiff` and `BeforePut`. Put such helpers in `values.go`, not in a service package, so every plugin can use them.
- **Finding paths:** findings carry concrete paths such as `properties.accessPolicies[0].objectId`.
- **Order:** `Validate` findings are ordered by rule path. `PlanDiff` reports `ForceNew`, then `Requirements` in declaration order, then `Transitions` ordered by path, then `CustomizeDiff`.

## Rules

| Field | Semantics |
|---|---|
| `Type` | ARM type, e.g. `Microsoft.KeyVault/vaults`. |
| `Versions` | `plugins.From("YYYY-MM-DD")`: an open range. Alternatively `VersionRange{From, Until}`, where `From` is inclusive and `Until` is exclusive. Versions are compared on their date prefix, so `-preview` versions fall in by date. Ranges for the same type must not overlap; `NewRegistry` returns an error if they do. |
| `Enforce` | Start with `false` (advisory). Set it to `true` only once the API behavior the rules predict has been confirmed live. |
| `Validate map[string][]Check` | Every check runs on every known, non-null value at the path. A missing, null or `Unknown` value is skipped. |
| `ForceNew []string` | Update only. Triggers when the plan sets the path to a value that differs from `Prior`, or to `Unknown`. A path that was absent from `Prior` and is now set triggers it. Removing the path from the config does not. |
| `Requirements []Requirement` | Create and update. "When `When` holds, `Then` must hold", checked against `Planned`; a violation is a finding at `Path`. Example: `When: Equal("properties.isNfsV3Enabled", true)`, `Then: EqualWithDefault("properties.isHnsEnabled", true, false)`. A condition is not known when a value it reads is Unknown, or absent without a default; the requirement is then skipped. `And`/`Or` are not known when any operand is not known. `Equal` compares strings ignoring case and Go integers as JSON numbers. `Message` may use `{<path>}` placeholders, e.g. `{kind}`. |
| `Transitions map[string][]Transition` | Create and update. Maps the path of a string property to an ordered list of rules for how it may change. The first rule whose `From` (prior) and `To` (planned) match decides: `Allow`, `Reject` (finding) or `Replace`; `Outcome` has no default, and `Reject`/`Replace` need a `Message`. No match allows the change. Unchanged values and values removed from the plan are never checked. Matchers: `Is`, `IsNot`, `Unset`, `Creating`, `IsUnknownValue`; nil matches anything. `Message` may use `{from}` and `{to}`. |
| `CustomizeDiff func(Diff) DiffResult` | Plan-time logic that `Requirements` and `Transitions` cannot express (see `checkAccountSkuChange`). Return `Findings` for plans the API will reject, and `Replace` for changes it cannot apply in place. |
| `BeforePut func(*Put)` | Edits `Put.Body` in place. Use it only for request shapes the API requires; the change does not appear in the plan. |

**Built-in checks:**
- `StringLength(min, max)`
- `StringMatch(pattern, message)`
- `IntBetween(min, max)`
- `UUID`
- `IPv4OrCIDR`
- `OneOfIgnoreCase(values...)`

For anything else, use `CheckFunc(func(v any) error)`.

A check's error message must read as a predicate on the value: `must be between 7 and 90, got 100`, or `cannot be false: <reason>`.

## Resolve gate

`catalog/catalog_test.go` (`TestRulesResolveInEveryVersion`) runs for every plugin and every embedded API version inside its range:

- **Paths:** every `Validate`, `ForceNew` and `Transitions` path, and every path a `Requirement` reads (`Path`, its conditions and its message placeholders), must exist in the bicep definition. Resolution looks through the resource envelope, unions and discriminated objects.
- **Literals:** every `OneOfIgnoreCase` check must accept every string literal that bicep declares at that path. To forbid a value that bicep declares, write a `CheckFunc` (see `purgeProtectionIsIrreversible`).
- **Coverage:** the range must match at least one embedded version.
- **Not checked:** paths used inside `CustomizeDiff` and `BeforePut`. Cover them with unit tests.

When the gate fails, fix the rule, or narrow the range by moving `From` or setting `Until`. Don't skip versions or weaken the test.

## Adding a plugin

1. **List the embedded versions.** For example: `jq -r '.resources | keys[] | select(ascii_downcase | startswith("microsoft.keyvault/vaults@"))' internal/azure/generated/index.json`. Each entry's `$ref` points to its bicep `types.json` under `internal/azure/generated/`.
2. **Collect rules.** Only add rules that bicep schema validation doesn't already enforce and that the API really applies. Good sources are the AzureRM resource's schema and validation functions, the REST spec, and API errors observed live. Record the sources and confirmed API errors in the plugin's doc comment.
3. **Write `internal/plugins/<service>/<type>.go`.** It exports `func <Type>() plugins.Plugin`, and its package is named after the resource provider (`keyvault`).
   - Prefer declarative `Validate`, `ForceNew`, `Requirements` and `Transitions`, written inline in the `Rules` literal so each rule shows the paths it reads.
   - Use `CustomizeDiff` and `BeforePut` only when the declarative rules can't express the behavior.
   - Never import Terraform framework packages.
4. **Pick the range.** Set `Versions` to the oldest version in which every rule holds, and leave it open.
5. **Register the plugin.** Add `<service>.<Type>()` to `Registry` in `catalog/catalog.go`.
6. **Write unit tests in `internal/plugins/<service>/<type>_test.go`** (package `<service>_test`). Get the plugin with `plugins.NewRegistry(...)` and then `Lookup`, and write table tests:
   - `Validate`: a valid document gives no findings; each invalid document gives the expected finding path.
   - `PlanDiff`: create (`Prior` nil), unchanged, changed, and `Unknown`.
   - `BeforePut`: create (`Remote` nil) and update.
7. **Add an acceptance test.** Add `TestAccGenericResource_resourcePlugins<Type>` to `internal/services/azapi_resource_plugins_test.go`, with these steps:
   - Plan-only with the flag off: the plan succeeds.
   - Plan-only with the flag on: the expected errors appear.
   - Real applies for `BeforePut` and update behavior.

   This test creates billable Azure resources, so only a human with credentials runs it.
8. **Update the docs.** In `docs/guides/feature_resource_plugins.md` under "Covered resource types", add `### <ARM type> (API versions <From> and later, enforced|advisory)` with the subsections Validation, Plan-time checks and Request adjustments. Add a `CHANGELOG.md` entry under `ENHANCEMENTS`.
9. **Verify** with `go test ./internal/plugins/...`, which includes the resolve gate.

## Limits

`body` is a single Dynamic attribute. Terraform accepts a planned value only if it equals the config value or the prior state value, so a plugin cannot:

- show defaults in the plan,
- plan nested computed values,
- redact individual fields,
- make the plan name the field that forces replacement (Terraform shows `body`; the adapter adds a warning naming the path).

`Prior` has no knowledge of server-side defaults. For example, a vault created without `softDeleteRetentionInDays` still fails at apply when the property is set later.
