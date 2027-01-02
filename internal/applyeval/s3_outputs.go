package applyeval

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/lonegunmanb/r42/internal/plan"
	s3spec "github.com/lonegunmanb/r42/internal/s3/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
)

type MaterializedS3Folder struct {
	Provider        s3spec.ProviderConfig
	Bucket          string
	Source          string
	Prefix          string
	Exclude         []string
	Retry           s3spec.RetryOverride
	UpstreamBlobRef string
}

type EvaluatedOutput struct {
	Value       cty.Value
	Description string
	Sensitive   bool
}

// EvalReadyS3Folder decodes an s3_folder snapshot, computes the final logical
// prefix, and binds any matching completed upstream blob reference.
func EvalReadyS3Folder(node plan.NodeSpec, snap RuntimeSnapshot) (MaterializedS3Folder, error) {
	provider, folder, err := s3spec.DecodeFolderPlan(node.Config)
	if err != nil {
		return MaterializedS3Folder{}, err
	}
	prefix := folder.Prefix
	if folder.UseRunIDSubfolder {
		prefix = path.Join(prefix, snap.RunID)
	}
	upstreamBlobRef, err := resolveUpstreamBlobRef(folder.Source, snap)
	if err != nil {
		return MaterializedS3Folder{}, err
	}
	return MaterializedS3Folder{
		Provider:        provider,
		Bucket:          folder.Bucket,
		Source:          folder.Source,
		Prefix:          prefix,
		Exclude:         slices.Clone(folder.Exclude),
		Retry:           folder.Retry,
		UpstreamBlobRef: upstreamBlobRef,
	}, nil
}

// EvalOutputs re-evaluates deferred root outputs and preserves cty sensitivity
// marks end to end.
func EvalOutputs(evalCtx *hcl.EvalContext, planned *plan.Plan) (map[string]EvaluatedOutput, error) {
	if planned == nil {
		return nil, fmt.Errorf("planned plan is required")
	}
	outputs := planned.Outputs()
	names := sortedKeys(outputs)
	result := make(map[string]EvaluatedOutput, len(outputs))
	for _, name := range names {
		output := outputs[name]
		value := output.Value
		sensitive := false
		if !isNilValue(value) {
			sensitive = corespec.IsSensitive(value)
		}
		if output.Expression != "" {
			if evalCtx == nil {
				return nil, fmt.Errorf("evaluate output %q: evaluation context is required", name)
			}
			expression, diagnostics := hclsyntax.ParseExpression(
				[]byte(output.Expression), "saved-plan-output", hcl.InitialPos,
			)
			if diagnostics.HasErrors() {
				return nil, fmt.Errorf("parse output %q expression: %w", name, diagnostics)
			}
			evaluated, diagnostics := expression.Value(evalCtx)
			if diagnostics.HasErrors() {
				return nil, fmt.Errorf("evaluate output %q: %w", name, diagnostics)
			}
			value = evaluated
			if !isNilValue(value) && value.ContainsMarked() {
				sensitive = true
			}
		}
		if sensitive && !isNilValue(value) && !corespec.IsSensitive(value) {
			value = corespec.MarkSensitive(value)
		}
		result[name] = EvaluatedOutput{
			Value:       value,
			Description: output.Description,
			Sensitive:   sensitive || (!isNilValue(value) && value.ContainsMarked()),
		}
	}
	return result, nil
}

func resolveUpstreamBlobRef(source string, snap RuntimeSnapshot) (string, error) {
	if source == "" {
		return "", nil
	}
	for _, key := range sortedKeys(snap.Research) {
		result := snap.Research[key]
		if !sameLogicalPath(result.Path, source, snap.LogicalRunWD) {
			continue
		}
		if !researchResultCompleted(result) || strings.TrimSpace(result.BlobRef) == "" {
			return "", ErrUnresolvedUpstream
		}
		return result.BlobRef, nil
	}
	for _, key := range sortedKeys(snap.DynamicResearch) {
		result := snap.DynamicResearch[key]
		for _, task := range result.Tasks {
			if !sameLogicalPath(task.Path, source, snap.LogicalRunWD) {
				continue
			}
			if !researchResultCompleted(task) || strings.TrimSpace(task.BlobRef) == "" {
				return "", ErrUnresolvedUpstream
			}
			return task.BlobRef, nil
		}
	}
	return "", nil
}

func sameLogicalPath(runtimePath, source, logicalRunWD string) bool {
	if strings.TrimSpace(runtimePath) == "" || strings.TrimSpace(source) == "" {
		return false
	}
	return resolveLogicalPath(runtimePath, logicalRunWD) == resolveLogicalPath(source, logicalRunWD)
}

func resolveLogicalPath(value, logicalRunWD string) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(value), `\`, "/")
	if normalized == "" {
		return ""
	}
	if path.IsAbs(normalized) || hasDrivePrefix(normalized) {
		return path.Clean(normalized)
	}
	base := strings.ReplaceAll(strings.TrimSpace(logicalRunWD), `\`, "/")
	if base == "" {
		return path.Clean(normalized)
	}
	return path.Clean(path.Join(base, normalized))
}

func isNilValue(value cty.Value) bool {
	return value == cty.NilVal || value.Type().Equals(cty.NilType)
}
