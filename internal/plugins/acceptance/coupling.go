package acceptance

// The framework reads what azapi_resource and the plugin engine report by
// the strings below. Each block names its source of truth; TestCoupling fails
// when a source changes them.

// Summaries of the diagnostics azapi_resource reports for plugin findings,
// from addPluginFindings, addPluginReplacements and addPluginEdits in
// internal/services/azapi_resource_plugins.go.
const (
	summaryInvalid  = "Invalid configuration"
	summaryWarning  = "Configuration warning"
	summaryReplace  = "Resource replacement planned"
	summaryAdjusted = "Request adjusted by resource plugin"
	// summaryUnverified reports an Error finding of a plugin that is not
	// verified for the resource's API version, as a warning.
	summaryUnverified = "Configuration may be rejected by Azure"
)

// policyError is part of the error plugins.Policy.Validate returns for a
// disabled rule no plugin declares.
const policyError = "no rule has ID"

// Rule-ID prefixes plugins.NewRegistry gives the rules of a kind.
const (
	prefixTransition       = "transition:"
	prefixPreserveChildren = "preserve_children:"
	prefixResendImmutable  = "resend_immutable:"
	prefixOmitOnUpdate     = "omit_on_update:"
	prefixClearOnRemove    = "clear_on_remove:"
	prefixRequiredOnCreate = "required_on_create:"
)
