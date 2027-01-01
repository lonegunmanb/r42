// Package brand owns r42's product-prefix configuration for the nib substrate.
package brand

import nibbrand "github.com/lonegunmanb/sofa/nib/brand"

// DefaultR42 returns the r42 product-prefix defaults shared with nib packages.
func DefaultR42() nibbrand.Config {
	return nibbrand.Config{
		AppName:          "r42",
		PubSubName:       "r42-pubsub",
		EventTopicPrefix: "r42",
		EnvVarPrefix:     "R42_VAR_",
		PlanExtension:    ".r42plan",
		ToolPrefix:       "r42_",
		ContainerRootDir: "/.r42",
	}
}
