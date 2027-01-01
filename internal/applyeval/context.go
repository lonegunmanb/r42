package applyeval

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	modulespec "github.com/lonegunmanb/r42/internal/module/spec"
	"github.com/lonegunmanb/r42/internal/plan"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/zclconf/go-cty/cty"
)

type ArtifactRuntimeState struct {
	ID            string
	Name          string
	RelPath       string
	BlobRef       string
	ContentSHA256 string
}

type ResearchRuntimeResult struct {
	Address   string
	Name      string
	Path      string
	BlobRef   string
	Result    *string
	Artifacts map[string]ArtifactRuntimeState
}

type DynamicResearchRuntimeResult struct {
	Address string
	Name    string
	Tasks   []ResearchRuntimeResult
}

type S3FolderRuntimeResult struct {
	Address     string
	Name        string
	Bucket      string
	Prefix      string
	Root        string
	ObjectCount int
}

type VarOverride struct {
	Value     cty.Value
	Sensitive bool
}

type RuntimeSnapshot struct {
	RunID           string
	LogicalRunWD    string
	Research        map[string]ResearchRuntimeResult
	DynamicResearch map[string]DynamicResearchRuntimeResult
	S3Folders       map[string]S3FolderRuntimeResult
	VarOverrides    map[string]VarOverride
}

// BuildEvalContext assembles the pure in-memory evaluation context from the
// planned context, completed runtime upstreams, variable overrides, and locals.
func BuildEvalContext(planned *plan.Plan, snap RuntimeSnapshot) (*hcl.EvalContext, error) {
	if planned == nil {
		return nil, fmt.Errorf("planned plan is required")
	}
	if strings.TrimSpace(snap.LogicalRunWD) == "" {
		return nil, fmt.Errorf("logical run working directory is required")
	}
	contextValues := planned.Context()
	if contextValues == nil {
		contextValues = make(map[string]cty.Value)
	}
	if err := mergeVarOverrides(contextValues, snap.VarOverrides); err != nil {
		return nil, err
	}
	evalCtx := &hcl.EvalContext{
		Variables: contextValues,
		Functions: PureFunctions(snap.LogicalRunWD),
	}
	if err := injectS3FolderResults(contextValues, snap); err != nil {
		return nil, err
	}
	if err := injectResearchResults(evalCtx, planned, snap); err != nil {
		return nil, err
	}
	if err := LocalExpressions(evalCtx, planned.LocalExpressions()); err != nil {
		return nil, err
	}
	if err := refreshDeferredStaticArtifacts(evalCtx, planned, snap); err != nil {
		return nil, err
	}
	if err := injectDynamicResearchResults(evalCtx, planned, snap); err != nil {
		return nil, err
	}
	if err := LocalExpressions(evalCtx, planned.LocalExpressions()); err != nil {
		return nil, err
	}
	if err := refreshDeferredStaticArtifacts(evalCtx, planned, snap); err != nil {
		return nil, err
	}
	if err := injectDynamicResearchResults(evalCtx, planned, snap); err != nil {
		return nil, err
	}
	if err := LocalExpressions(evalCtx, planned.LocalExpressions()); err != nil {
		return nil, err
	}
	return evalCtx, nil
}

// LocalExpressions statically detects local.* dependency cycles and evaluates
// the expressions in topological order. Locals that still depend on unresolved
// upstreams remain cty.DynamicVal instead of being treated as cycles, while
// retaining any sensitivity marks from their known subexpressions.
func LocalExpressions(evalCtx *hcl.EvalContext, expressions map[string]string) error {
	if len(expressions) == 0 {
		return nil
	}
	if evalCtx == nil {
		return fmt.Errorf("evaluation context is required")
	}
	if evalCtx.Variables == nil {
		evalCtx.Variables = make(map[string]cty.Value)
	}

	localValues := make(map[string]cty.Value)
	var localMarks cty.ValueMarks
	if existing, ok := evalCtx.Variables["local"]; ok {
		if values, marks, objectOK := objectValues(existing); objectOK {
			maps.Copy(localValues, values)
			localMarks = marks
		}
	}

	names := sortedKeys(expressions)
	parsed := make(map[string]hclsyntax.Expression, len(expressions))
	dependencies := make(map[string][]string, len(expressions))
	dependents := make(map[string][]string, len(expressions))
	inDegree := make(map[string]int, len(expressions))
	for _, name := range names {
		expression, diagnostics := hclsyntax.ParseExpression(
			[]byte(expressions[name]), "saved-plan-local."+name, hcl.InitialPos,
		)
		if diagnostics.HasErrors() {
			return fmt.Errorf("parse local %q expression: %w", name, diagnostics)
		}
		parsed[name] = expression
		seen := make(map[string]struct{})
		for _, traversal := range expression.Variables() {
			dependency, ok := localDependency(traversal)
			if !ok {
				continue
			}
			if _, exists := expressions[dependency]; !exists {
				continue
			}
			if _, duplicate := seen[dependency]; duplicate {
				continue
			}
			seen[dependency] = struct{}{}
			dependencies[name] = append(dependencies[name], dependency)
			dependents[dependency] = append(dependents[dependency], name)
			inDegree[name]++
		}
	}

	ready := make([]string, 0, len(names))
	for _, name := range names {
		if inDegree[name] == 0 {
			ready = append(ready, name)
		}
	}
	order := make([]string, 0, len(names))
	for len(ready) > 0 {
		slices.Sort(ready)
		name := ready[0]
		ready = ready[1:]
		order = append(order, name)
		for _, dependent := range dependents[name] {
			inDegree[dependent]--
			if inDegree[dependent] == 0 {
				ready = append(ready, dependent)
			}
		}
	}
	if len(order) != len(names) {
		return fmt.Errorf("local dependency cycle: %s", strings.Join(findLocalCycle(names, dependencies, order), " -> "))
	}

	for _, name := range order {
		value, diagnostics := parsed[name].Value(evalCtx)
		if diagnostics.HasErrors() {
			return fmt.Errorf("evaluate local %q: %w", name, diagnostics)
		}
		if isNilValue(value) {
			value = cty.DynamicVal
		} else {
			unmarked, pathMarks := value.UnmarkDeepWithPaths()
			if !unmarked.IsWhollyKnown() {
				value = dynamicValueWithMarks(pathMarks)
			}
		}
		localValues[name] = value
		localObject := cty.ObjectVal(localValues)
		if len(localMarks) > 0 {
			localObject = localObject.WithMarks(localMarks)
		}
		evalCtx.Variables["local"] = localObject
	}
	return nil
}

func dynamicValueWithMarks(pathMarks []cty.PathValueMarks) cty.Value {
	marks := make(cty.ValueMarks)
	for _, pathMark := range pathMarks {
		for mark := range pathMark.Marks {
			marks[mark] = struct{}{}
		}
	}
	if len(marks) == 0 {
		return cty.DynamicVal
	}
	return cty.DynamicVal.WithMarks(marks)
}

func localDependency(traversal hcl.Traversal) (string, bool) {
	if len(traversal) < 2 {
		return "", false
	}
	root, ok := traversal[0].(hcl.TraverseRoot)
	if !ok || root.Name != "local" {
		return "", false
	}
	switch step := traversal[1].(type) {
	case hcl.TraverseAttr:
		return step.Name, true
	case hcl.TraverseIndex:
		key, _ := step.Key.Unmark()
		if key.IsKnown() && !key.IsNull() && key.Type().Equals(cty.String) {
			return key.AsString(), true
		}
	}
	return "", false
}

func findLocalCycle(names []string, dependencies map[string][]string, order []string) []string {
	resolved := make(map[string]struct{}, len(order))
	for _, name := range order {
		resolved[name] = struct{}{}
	}
	remaining := make(map[string]struct{}, len(names)-len(order))
	start := ""
	for _, name := range names {
		if _, done := resolved[name]; done {
			continue
		}
		remaining[name] = struct{}{}
		if start == "" {
			start = name
		}
	}
	if start == "" {
		// note: untested because len(order) != len(names) guarantees a remaining local.
		return nil
	}
	path := []string{start}
	seen := map[string]int{start: 0}
	current := start
	for {
		next := ""
		for _, dependency := range dependencies[current] {
			if _, ok := remaining[dependency]; ok {
				next = dependency
				break
			}
		}
		if next == "" {
			return path
		}
		if index, exists := seen[next]; exists {
			return append(path[index:], next)
		}
		seen[next] = len(path)
		path = append(path, next)
		current = next
	}
}

func mergeVarOverrides(contextValues map[string]cty.Value, overrides map[string]VarOverride) error {
	if len(overrides) == 0 {
		return nil
	}
	varValues := make(map[string]cty.Value)
	var marks cty.ValueMarks
	if existing, ok := contextValues["var"]; ok {
		if values, existingMarks, objectOK := objectValues(existing); objectOK {
			maps.Copy(varValues, values)
			marks = existingMarks
		}
	}
	for _, name := range sortedKeys(overrides) {
		override := overrides[name]
		if override.Value == cty.NilVal || override.Value.Type().Equals(cty.NilType) {
			return fmt.Errorf("variable override %q has no value", name)
		}
		value := override.Value
		if override.Sensitive {
			value = corespec.MarkSensitive(value)
		}
		varValues[name] = value
	}
	merged := cty.ObjectVal(varValues)
	if len(marks) > 0 {
		merged = merged.WithMarks(marks)
	}
	contextValues["var"] = merged
	return nil
}

func researchResultCompleted(result ResearchRuntimeResult) bool {
	// Context projection and S3 binding share this completion boundary so a
	// pending workspace-only entry keeps its unknown result and artifact state.
	return result.Result != nil || strings.TrimSpace(result.BlobRef) != ""
}

func injectResearchResults(evalCtx *hcl.EvalContext, planned *plan.Plan, snap RuntimeSnapshot) error {
	for _, key := range sortedKeys(snap.Research) {
		result := snap.Research[key]
		namespacePath, instanceKey, ok := researchNamespaceAddress(result.Address, result.Name, key, "static")
		if !ok {
			continue
		}
		node, found := findPlanNode(planned, result.Address)
		if !found && result.Address == "" {
			node, found = findPlanNode(planned, key)
		}
		declarations := staticArtifactDeclarations(evalCtx, node, found)
		if len(declarations) == 0 {
			declarations = projectedArtifactDeclarations(evalCtx.Variables, namespacePath, instanceKey)
		}
		updates := staticResearchUpdates(evalCtx.Variables, result, declarations, namespacePath, instanceKey)
		mergeContextPath(evalCtx.Variables, namespacePath, instanceKey, updates)
	}
	return nil
}

func staticResearchUpdates(
	contextValues map[string]cty.Value,
	result ResearchRuntimeResult,
	declarations []researchspec.Artifact,
	namespacePath []string,
	instanceKey *string,
) map[string]cty.Value {
	updates := make(map[string]cty.Value)
	if result.Path != "" {
		updates["path"] = cty.StringVal(result.Path)
	}
	existing, hasExisting := contextNodeAttributes(contextValues, namespacePath, instanceKey)
	completed := researchResultCompleted(result)
	if completed {
		updates["result"] = stringOrNull(result.Result)
		updates["artifact"] = artifactsRuntimeValue(result.Artifacts, result.Path, declarations)
		return updates
	}
	if _, exists := existing["result"]; !exists || !hasExisting {
		updates["result"] = cty.UnknownVal(cty.String)
	}
	if len(result.Artifacts) > 0 {
		updates["artifact"] = artifactsRuntimeValue(result.Artifacts, result.Path, declarations)
		return updates
	}
	if _, exists := existing["artifact"]; !exists || !hasExisting {
		if len(declarations) > 0 {
			updates["artifact"] = artifactsRuntimeValue(nil, result.Path, declarations)
		} else {
			updates["artifact"] = cty.DynamicVal
		}
	}
	return updates
}

func refreshDeferredStaticArtifacts(evalCtx *hcl.EvalContext, planned *plan.Plan, snap RuntimeSnapshot) error {
	for _, key := range sortedKeys(snap.Research) {
		result := snap.Research[key]
		if !researchResultCompleted(result) {
			continue
		}
		node, found := findPlanNode(planned, result.Address)
		if !found && result.Address == "" {
			node, found = findPlanNode(planned, key)
		}
		if !found {
			continue
		}
		decoded, err := modulespec.DecodeResearchPlan(node.Config)
		if err != nil || decoded.Expression == "" {
			continue
		}
		config, resolved := resolveDeferredResearchConfig(evalCtx, node.Address, decoded.Expression)
		if !resolved || len(config.Artifacts) == 0 {
			continue
		}
		namespacePath, instanceKey, ok := researchNamespaceAddress(result.Address, result.Name, key, "static")
		if !ok {
			continue
		}
		mergeContextPath(evalCtx.Variables, namespacePath, instanceKey, map[string]cty.Value{
			"artifact": artifactsRuntimeValue(result.Artifacts, result.Path, config.Artifacts),
		})
	}
	return nil
}

func injectDynamicResearchResults(evalCtx *hcl.EvalContext, planned *plan.Plan, snap RuntimeSnapshot) error {
	for _, key := range sortedKeys(snap.DynamicResearch) {
		result := snap.DynamicResearch[key]
		namespacePath, instanceKey, ok := researchNamespaceAddress(result.Address, result.Name, key, "dynamic")
		if !ok {
			continue
		}
		address := result.Address
		if strings.TrimSpace(address) == "" {
			address = key
		}
		tasks := projectDynamicTasks(evalCtx, planned, address, result)
		mergeContextPath(evalCtx.Variables, namespacePath, instanceKey, map[string]cty.Value{
			"tasks": tasks,
		})
	}
	return nil
}

func projectDynamicTasks(
	evalCtx *hcl.EvalContext,
	planned *plan.Plan,
	address string,
	result DynamicResearchRuntimeResult,
) cty.Value {
	var configs []researchspec.Config
	var taskValues []cty.Value
	if node, found := findPlanNode(planned, address); found {
		if decoded, err := modulespec.DecodeDynamicResearchPlan(node.Config); err == nil {
			if decoded.Expression != "" {
				if nodeCtx, ctxErr := contextWithBlockWorkingDirectory(evalCtx, address); ctxErr == nil {
					if value, evalErr := evaluateDeferredExpression(
						nodeCtx,
						decoded.Expression,
						"dynamic research "+address,
					); evalErr == nil && isWhollyKnown(value) {
						if safeConfigs, safeValues, decodeErr := decodeDynamicTasksSafe(value); decodeErr == nil {
							configs, taskValues = safeConfigs, safeValues
						}
					}
				}
			}
			if configs == nil && !isNilValue(decoded.Tasks) && isWhollyKnown(decoded.Tasks) {
				if safeConfigs, safeValues, decodeErr := decodeDynamicTasksSafe(decoded.Tasks); decodeErr == nil {
					configs, taskValues = safeConfigs, safeValues
				}
			}
		}
	}
	tasks := make([]cty.Value, len(result.Tasks))
	for index, task := range result.Tasks {
		baseTask := dynamicBaseTask(task, index)
		if index < len(taskValues) && isObjectValue(taskValues[index]) {
			baseTask = taskValues[index]
		}
		var declarations []researchspec.Artifact
		if index < len(configs) {
			declarations = configs[index].Artifacts
		}
		if len(declarations) == 0 {
			declarations = projectedArtifactDeclarationsFromTask(baseTask)
		}
		tasks[index] = researchspec.AppliedDynamicTaskValue(
			baseTask,
			dynamicTaskResultObject(task, declarations),
		)
	}
	if len(tasks) == 0 {
		return cty.EmptyTupleVal
	}
	return cty.TupleVal(tasks)
}

func dynamicTaskResultObject(task ResearchRuntimeResult, declarations []researchspec.Artifact) cty.Value {
	values := make(map[string]cty.Value)
	completed := researchResultCompleted(task)
	switch {
	case task.Result != nil:
		values["result"] = cty.StringVal(*task.Result)
	case completed:
		values["result"] = cty.NullVal(cty.String)
	default:
		values["result"] = cty.UnknownVal(cty.String)
	}
	if len(task.Artifacts) > 0 || completed {
		values["artifact"] = artifactsRuntimeValue(task.Artifacts, task.Path, declarations)
	} else if len(declarations) > 0 {
		values["artifact"] = artifactsRuntimeValue(nil, task.Path, declarations)
	}
	return cty.ObjectVal(values)
}

func dynamicBaseTask(task ResearchRuntimeResult, index int) cty.Value {
	return cty.ObjectVal(map[string]cty.Value{
		"address": cty.StringVal(task.Address),
		"name":    cty.StringVal(dynamicTaskName(task, index)),
		"path":    cty.StringVal(task.Path),
	})
}

func injectS3FolderResults(contextValues map[string]cty.Value, snap RuntimeSnapshot) error {
	for _, key := range sortedKeys(snap.S3Folders) {
		result := snap.S3Folders[key]
		namespacePath, instanceKey, ok := s3FolderContextAddress(result, key)
		if !ok {
			continue
		}
		root := result.Root
		if root == "" && result.Bucket != "" {
			root = "s3://" + result.Bucket
			if result.Prefix != "" {
				root += "/" + result.Prefix
			}
		}
		resultValue := cty.ObjectVal(map[string]cty.Value{
			"bucket":       cty.StringVal(result.Bucket),
			"prefix":       cty.StringVal(result.Prefix),
			"root":         cty.StringVal(root),
			"object_count": cty.NumberIntVal(int64(result.ObjectCount)),
		})
		mergeContextPath(contextValues, namespacePath, instanceKey, map[string]cty.Value{
			"result": resultValue,
		})
	}
	return nil
}

func staticArtifactDeclarations(evalCtx *hcl.EvalContext, node plan.NodeSpec, found bool) []researchspec.Artifact {
	if !found {
		return nil
	}
	decoded, err := modulespec.DecodeResearchPlan(node.Config)
	if err != nil {
		return nil
	}
	if decoded.Expression == "" {
		return decoded.Config.Artifacts
	}
	config, resolved := resolveDeferredResearchConfig(evalCtx, node.Address, decoded.Expression)
	if !resolved {
		return nil
	}
	return config.Artifacts
}

func resolveDeferredResearchConfig(evalCtx *hcl.EvalContext, address, expression string) (researchspec.Config, bool) {
	nodeCtx, err := contextWithBlockWorkingDirectory(evalCtx, address)
	if err != nil {
		return researchspec.Config{}, false
	}
	value, err := evaluateDeferredExpression(nodeCtx, expression, "research "+address)
	if err != nil || !isWhollyKnown(value) {
		return researchspec.Config{}, false
	}
	if err := validateSingleResearchConfigValue(value, "research "+address); err != nil {
		return researchspec.Config{}, false
	}
	config, err := researchspec.DecodeDynamicTask(value)
	if err != nil {
		return researchspec.Config{}, false
	}
	config, err = researchspec.ResolveArtifactReferences(config)
	if err != nil {
		return researchspec.Config{}, false
	}
	return config, true
}

func projectedArtifactDeclarations(
	contextValues map[string]cty.Value,
	namespacePath []string,
	instanceKey *string,
) []researchspec.Artifact {
	attrs, ok := contextNodeAttributes(contextValues, namespacePath, instanceKey)
	if !ok {
		return nil
	}
	return projectedArtifactDeclarationsFromValue(attrs["artifact"])
}

func projectedArtifactDeclarationsFromTask(task cty.Value) []researchspec.Artifact {
	attrs, _, ok := objectValues(task)
	if !ok {
		return nil
	}
	return projectedArtifactDeclarationsFromValue(attrs["artifact"])
}

func projectedArtifactDeclarationsFromValue(value cty.Value) []researchspec.Artifact {
	if isNilValue(value) {
		return nil
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() ||
		(!unmarked.Type().IsObjectType() && !unmarked.Type().IsMapType()) {
		return nil
	}
	entries := unmarked.AsValueMap()
	names := sortedKeys(entries)
	declarations := make([]researchspec.Artifact, 0, len(names))
	for _, name := range names {
		attrs, _, ok := objectValues(entries[name])
		if !ok {
			continue
		}
		artifactName := stringAttribute(attrs, "name", name)
		description := stringAttribute(attrs, "description", artifactName)
		artifactType := researchspec.ArtifactType(stringAttribute(
			attrs,
			"type",
			string(researchspec.ArtifactTypeFile),
		))
		if artifactType != researchspec.ArtifactTypeFile && artifactType != researchspec.ArtifactTypeDirectory {
			artifactType = researchspec.ArtifactTypeFile
		}
		declarations = append(declarations, researchspec.Artifact{
			Name:        artifactName,
			Type:        artifactType,
			Path:        stringAttribute(attrs, "path", ""),
			Description: description,
			Required:    boolAttribute(attrs, "required"),
			NonEmpty:    boolAttribute(attrs, "non_empty"),
		})
	}
	return declarations
}

func stringAttribute(attrs map[string]cty.Value, name, fallback string) string {
	value, ok := attrs[name]
	if !ok || isNilValue(value) {
		return fallback
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().Equals(cty.String) {
		return fallback
	}
	return unmarked.AsString()
}

func boolAttribute(attrs map[string]cty.Value, name string) bool {
	value, ok := attrs[name]
	if !ok || isNilValue(value) {
		return false
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().Equals(cty.Bool) {
		return false
	}
	return unmarked.True()
}

func artifactsRuntimeValue(
	states map[string]ArtifactRuntimeState,
	basePath string,
	declarations []researchspec.Artifact,
) cty.Value {
	declared := make(map[string]struct{}, len(declarations)+len(states))
	resolvedDeclarations := make([]researchspec.Artifact, 0, len(declarations)+len(states))
	for _, artifact := range declarations {
		declared[artifact.Name] = struct{}{}
		resolvedDeclarations = append(resolvedDeclarations, artifact)
	}
	for _, key := range sortedKeys(states) {
		state := states[key]
		name := state.Name
		if name == "" {
			name = key
		}
		if _, exists := declared[name]; exists {
			continue
		}
		declared[name] = struct{}{}
		resolvedDeclarations = append(resolvedDeclarations, researchspec.Artifact{
			Name:        name,
			Type:        researchspec.ArtifactTypeFile,
			Path:        state.RelPath,
			Description: name,
		})
	}
	resolvedPaths := make(map[string]string, len(states))
	ids := make(map[string]string, len(states))
	for _, key := range sortedKeys(states) {
		state := states[key]
		name := state.Name
		if name == "" {
			name = key
		}
		if state.ID != "" {
			ids[name] = state.ID
		}
		if state.RelPath != "" {
			resolvedPaths[name] = resolveArtifactPath(basePath, state.RelPath)
		}
	}
	return researchspec.ArtifactsValueWithIDs(resolvedDeclarations, resolvedPaths, ids)
}

func resolveArtifactPath(basePath, relPath string) string {
	rel := strings.ReplaceAll(relPath, `\`, "/")
	if path.IsAbs(rel) || hasDrivePrefix(rel) {
		return rel
	}
	base := strings.ReplaceAll(basePath, `\`, "/")
	if base == "" {
		return rel
	}
	return path.Join(base, rel)
}

func hasDrivePrefix(value string) bool {
	return len(value) >= 3 && value[1] == ':' && value[2] == '/'
}

func stringOrNull(value *string) cty.Value {
	if value == nil {
		return cty.NullVal(cty.String)
	}
	return cty.StringVal(*value)
}

func researchNamespaceAddress(address, name, key, defaultKind string) ([]string, *string, bool) {
	resolvedAddress := address
	if strings.TrimSpace(resolvedAddress) == "" {
		resolvedAddress = key
	}
	if namespacePath, instanceKey, ok := splitBlockResultAddress(resolvedAddress); ok {
		if index := slices.Index(namespacePath, "research"); index >= 0 && index+2 < len(namespacePath) {
			return namespacePath[index:], instanceKey, true
		}
	}
	kind, blockName := researchIdentityForEntry(address, name, key, defaultKind)
	if kind == "" || blockName == "" {
		return nil, nil, false
	}
	return []string{"research", kind, blockName}, nil, true
}

func s3FolderContextAddress(result S3FolderRuntimeResult, key string) ([]string, *string, bool) {
	address := result.Address
	if strings.TrimSpace(address) == "" {
		address = key
	}
	if namespacePath, instanceKey, ok := splitBlockResultAddress(address); ok {
		if index := slices.Index(namespacePath, "s3_folder"); index >= 0 && index+1 < len(namespacePath) {
			return namespacePath[index:], instanceKey, true
		}
	}
	name := s3FolderName(result, key)
	if name == "" {
		return nil, nil, false
	}
	return []string{"s3_folder", name}, nil, true
}

func splitBlockResultAddress(address string) ([]string, *string, bool) {
	var instanceKey *string
	if open := strings.LastIndexByte(address, '['); open >= 0 {
		if open == 0 || !strings.HasSuffix(address, "]") || open == len(address)-2 {
			return nil, nil, false
		}
		key := address[open+1 : len(address)-1]
		instanceKey = &key
		address = address[:open]
	}
	if strings.Contains(address, "]") {
		return nil, nil, false
	}
	namespacePath := strings.Split(address, ".")
	if slices.Contains(namespacePath, "") {
		return nil, nil, false
	}
	return namespacePath, instanceKey, true
}

func researchIdentityForEntry(address, name, key, defaultKind string) (string, string) {
	if address == "" {
		address = key
	}
	kind := ""
	blockName := ""
	parts := strings.Split(address, ".")
	for index := 0; index+2 < len(parts); index++ {
		if parts[index] == "research" {
			kind = parts[index+1]
			blockName = parts[index+2]
			break
		}
	}
	if kind == "" {
		kind = defaultKind
	}
	if name != "" {
		blockName = name
	}
	if blockName == "" && key != "" {
		blockName = key
	}
	if blockName == "" && len(parts) > 0 {
		blockName = parts[len(parts)-1]
	}
	return kind, blockName
}

func s3FolderName(result S3FolderRuntimeResult, key string) string {
	if result.Name != "" {
		return result.Name
	}
	for _, candidate := range []string{result.Address, key} {
		if name, ok := strings.CutPrefix(candidate, "s3_folder."); ok {
			return name
		}
		if candidate != "" {
			if _, name, ok := strings.CutLast(candidate, "."); ok {
				return name
			}
			return candidate
		}
	}
	return ""
}

func findPlanNode(planned *plan.Plan, address string) (plan.NodeSpec, bool) {
	if planned == nil {
		return plan.NodeSpec{}, false
	}
	for _, node := range planned.Nodes() {
		if node.Address == address {
			return node, true
		}
		if address != "" && node.Address != "" && strings.HasSuffix(address, "."+node.Address) {
			return node, true
		}
		if node.Module != nil && node.Module.Plan != nil {
			if found, ok := findPlanNode(node.Module.Plan, address); ok {
				return found, true
			}
		}
	}
	return plan.NodeSpec{}, false
}

func dynamicTaskName(task ResearchRuntimeResult, index int) string {
	if task.Name != "" {
		return task.Name
	}
	if task.Address != "" {
		return task.Address
	}
	return fmt.Sprintf("tasks[%d]", index)
}

func isObjectValue(value cty.Value) bool {
	if isNilValue(value) {
		return false
	}
	unmarked, _ := value.Unmark()
	return unmarked.IsKnown() && !unmarked.IsNull() && unmarked.Type().IsObjectType()
}

func objectValues(value cty.Value) (map[string]cty.Value, cty.ValueMarks, bool) {
	if isNilValue(value) {
		return nil, nil, false
	}
	unmarked, marks := value.Unmark()
	if !unmarked.IsKnown() || unmarked.IsNull() || !unmarked.Type().IsObjectType() {
		return nil, marks, false
	}
	return maps.Clone(unmarked.AsValueMap()), marks, true
}

func contextNodeAttributes(
	contextValues map[string]cty.Value,
	namespacePath []string,
	instanceKey *string,
) (map[string]cty.Value, bool) {
	if len(namespacePath) == 0 {
		return nil, false
	}
	current, exists := contextValues[namespacePath[0]]
	if !exists {
		return nil, false
	}
	for _, segment := range namespacePath[1:] {
		attrs, _, ok := objectValues(current)
		if !ok {
			return nil, false
		}
		current, exists = attrs[segment]
		if !exists {
			return nil, false
		}
	}
	attrs, _, ok := objectValues(current)
	if !ok {
		return nil, false
	}
	if instanceKey != nil {
		instance, exists := attrs[*instanceKey]
		if !exists {
			return nil, false
		}
		attrs, _, ok := objectValues(instance)
		return attrs, ok
	}
	return attrs, true
}

func mergeContextPath(
	contextValues map[string]cty.Value,
	namespacePath []string,
	instanceKey *string,
	updates map[string]cty.Value,
) {
	if len(namespacePath) == 0 {
		return
	}
	existing, exists := contextValues[namespacePath[0]]
	if len(namespacePath) == 1 {
		if instanceKey == nil {
			contextValues[namespacePath[0]] = mergeObjectValue(existing, exists, updates)
			return
		}
		instances, parentMarks, ok := objectValues(existing)
		if !ok || !exists {
			instances = make(map[string]cty.Value)
			parentMarks = nil
		}
		instance, hasInstance := instances[*instanceKey]
		instances[*instanceKey] = mergeObjectValue(instance, hasInstance, updates)
		merged := cty.ObjectVal(instances)
		if len(parentMarks) > 0 {
			merged = merged.WithMarks(parentMarks)
		}
		contextValues[namespacePath[0]] = merged
		return
	}
	children, parentMarks, ok := objectValues(existing)
	if !ok || !exists {
		children = make(map[string]cty.Value)
		parentMarks = nil
	}
	mergeContextPath(children, namespacePath[1:], instanceKey, updates)
	merged := cty.ObjectVal(children)
	if len(parentMarks) > 0 {
		merged = merged.WithMarks(parentMarks)
	}
	contextValues[namespacePath[0]] = merged
}

func mergeObjectValue(existing cty.Value, exists bool, updates map[string]cty.Value) cty.Value {
	values := make(map[string]cty.Value)
	var marks cty.ValueMarks
	if exists {
		if existingValues, existingMarks, ok := objectValues(existing); ok {
			values = existingValues
			marks = existingMarks
		} else if !isNilValue(existing) {
			_, marks = existing.Unmark()
		}
	}
	maps.Copy(values, updates)
	merged := cty.ObjectVal(values)
	if len(marks) > 0 {
		merged = merged.WithMarks(marks)
	}
	return merged
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
