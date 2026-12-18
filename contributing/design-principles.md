# Design Principles

- The AzAPI provider is a very thin layer on top of the [Azure ARM REST APIs](https://learn.microsoft.com/rest/api/azure) and data plane APIs
- A single `azapi_resource` should correspond to CRUD of a single REST API domain object, avoid shoving complex logic such as payload manipulation or polling only for specific API
- API problems and bugs should be fixed upstream
- Prefer builtin Terraform features and constructs over implementing custom logic in the provider
- Past code that has been merged in the past is not necessarily a guideline / pattern for future changes, they might have to be kept solely for backward compatibility

## Exception: resource plugins

[Resource plugins](../internal/plugins/README.md) are the one place where per-API behavior is allowed, within these bounds:

- They are opt-in. Plugins are off by default; errors fail a plan only for types the user lists in `resource_plugins.enforced_types`; effects that change what Terraform does (`replace`, `request`, `drift`) need both the provider's `allowed_effects` and `resource_plugin = "full"` on the resource. With plugins off, `azapi_resource` behaves exactly as without them.
- They hold knowledge, not workarounds: every rule records how the behavior was confirmed against the live API, and only API versions an acceptance suite ran with are verified. Rules name the upstream fix that would make them unnecessary where one exists, and that fix should still be pursued.
- Prefer, in order: an upstream fix to the API or its specification; an existing `azapi_resource` argument (`replace_triggers_refs`, `ignore_body_changes`, `ignore_casing`, ...); a declarative plugin rule; and only then Go code in `CustomizeDiff`.
- Plugin code lives under `internal/plugins` and never reaches into `azapi_resource` beyond the adapter in `internal/services/azapi_resource_plugins.go`.
