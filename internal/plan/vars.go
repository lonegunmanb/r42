package plan

// VarValue is one typed JSON input variable together with its sensitivity.
type VarValue struct {
	ValueJSON string
	Sensitive bool
}

// MergeTieredVars merges variable layers with global < project < run <
// cliOverrides precedence while monotonically ORing sensitivity.
func MergeTieredVars(global, project, run, cliOverrides map[string]VarValue) map[string]VarValue {
	merged := make(map[string]VarValue, len(global)+len(project)+len(run)+len(cliOverrides))
	applyVarLayer(merged, global)
	applyVarLayer(merged, project)
	applyVarLayer(merged, run)
	applyVarLayer(merged, cliOverrides)
	return merged
}

func applyVarLayer(merged, layer map[string]VarValue) {
	for key, value := range layer {
		if existing, ok := merged[key]; ok {
			value.Sensitive = existing.Sensitive || value.Sensitive
		}
		merged[key] = value
	}
}

// BuildForkVarSet merges a fork's overrides on top of its base run variables
// without allowing a sensitive base value to be downgraded to plaintext.
func BuildForkVarSet(baseRunVars, forkOverrides map[string]VarValue) map[string]VarValue {
	return MergeTieredVars(nil, nil, baseRunVars, forkOverrides)
}

// RedactVarPreview renders sensitive variables as "<sensitive>" and preserves
// the raw JSON of every non-sensitive variable.
func RedactVarPreview(vars map[string]VarValue) map[string]string {
	preview := make(map[string]string, len(vars))
	for key, value := range vars {
		if value.Sensitive {
			preview[key] = "<sensitive>"
			continue
		}
		preview[key] = value.ValueJSON
	}
	return preview
}
