package features

import "github.com/Azure/terraform-provider-azapi/internal/plugins"

type UserFeatures struct {
	DefaultTags              map[string]string
	DefaultLocation          string
	DefaultNaming            string
	EnablePreflight          bool
	IgnoreNoOpChanges        bool
	DisableDefaultOutput     bool
	PreserveResourceIDCasing bool
	ResourcePlugins          plugins.Policy
}

func Default() UserFeatures {
	return UserFeatures{
		DefaultTags:              nil,
		DefaultLocation:          "",
		DefaultNaming:            "",
		EnablePreflight:          false,
		IgnoreNoOpChanges:        true,
		DisableDefaultOutput:     false,
		PreserveResourceIDCasing: false,
		ResourcePlugins:          plugins.Policy{},
	}
}
