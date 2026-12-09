package docstrings

const (
	resourcePluginStr = `How the provider's resource plugin for the resource type applies to this resource, when the provider enables resource plugins. Possible values are %sinherit%s, %soff%s and %sfull%s. The default is %sinherit%s: the plugin reports plan-time diagnostics only. %soff%s runs no rule. %sfull%s also lets the plugin plan replacements, adjust the request and suppress drift, for the effects the provider's %sresource_plugins.allowed_effects%s allows for the type. Changing this argument does not send a request to Azure. See [Feature: Resource Plugins](../guides/feature_resource_plugins.html) to learn more.`
)

// ResourcePlugin returns the docstring for the resource_plugin schema attribute.
func ResourcePlugin() string {
	return addBackquotes(resourcePluginStr)
}
