package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/lonegunmanb/r42/internal/config"
	"github.com/lonegunmanb/r42/internal/plan"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/lonegunmanb/r42/internal/tool/document"
	"github.com/lonegunmanb/r42/internal/tool/external"
	"github.com/lonegunmanb/r42/internal/tool/gotool"
	toolspec "github.com/lonegunmanb/r42/internal/tool/spec"
	"github.com/lonegunmanb/r42/internal/tool/starlarktool"
	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/redact"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

const documentToolName = "r42_read_document"

var forbiddenDocumentFields = []string{
	"output", "use_docintel", "endpoint", "use_cu", "cu_endpoint", "cu_analyzer", "cu_file_types",
}

var allowedDocumentFields = map[string]struct{}{
	"filename": {}, "extension": {}, "mime_type": {}, "charset": {},
	"use_plugins": {}, "list_plugins": {}, "keep_data_uris": {},
	"version": {}, "help": {}, "stdin": {},
}

type documentRunner interface {
	Available() bool
	Invoke(context.Context, string, document.Input) (document.Result, error)
}

type starlarkRunner interface {
	Run(context.Context, starlarktool.WorkerRequest) (starlarktool.WorkerResponse, error)
}

func newGoToolAdapter(
	compiler *gotool.Compiler,
	definition plan.ToolSpec,
	workspace string,
	quota *toolCallQuota,
) (runtime.HostToolSpec, runtime.ToolHandler, error) {
	analysis, err := gotool.AnalyzeWithDependencies(definition.Source, definition.Dependencies)
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("analyze %s: %w", definition.Address, err)
	}
	input := toolspec.NewConstraint(analysis.InputType)
	schema, err := input.JSONSchema()
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("schema %s: %w", definition.Address, err)
	}
	schemaJSON, err := json.Marshal(schema)
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("encode schema %s: %w", definition.Address, err)
	}
	spec := runtime.HostToolSpec{
		Name:                 definition.ID,
		Description:          quota.describe(definition.ID, definition.Description),
		ParametersJSONSchema: schemaJSON,
	}
	handler := func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		value, validated, err := decodeAndValidateArgs(call.ArgumentsJSON, input)
		if err != nil {
			return toolOutputFailure(err.Error()), nil
		}
		if failure, ok := reserveQuota(quota, definition.ID); !ok {
			return failure, nil
		}
		if compiler == nil {
			quota.rollback(definition.ID)
			return toolOutputFailure("inline Go tool compiler is not configured"), nil
		}
		program, err := compiler.Compile(ctx, definition.Source, definition.Dependencies...)
		if err != nil {
			quota.rollback(definition.ID)
			return toolOutputFailure(err.Error()), err
		}
		response, err := program.Invoke(ctx, validated, workspace)
		if err != nil {
			quota.rollback(definition.ID)
			return toolOutputFailure(err.Error()), err
		}
		if !response.Accepted {
			quota.rollback(definition.ID)
		}
		var outputValue cty.Value
		if response.Output != nil {
			outputValue, err = ctyjson.Unmarshal(*response.Output, analysis.OutputType)
			if err != nil {
				quota.rollback(definition.ID)
				return toolOutputFailure(fmt.Sprintf("decode %s output: %v", definition.Address, err)), err
			}
		} else {
			outputValue = cty.NullVal(analysis.OutputType)
		}
		if err := evaluatePostconditions(definition.Postconditions, value, outputValue); err != nil {
			quota.rollback(definition.ID)
			return toolOutputFailure(err.Error()), err
		}
		wire := corespec.ToolResponse[json.RawMessage]{
			Accepted: response.Accepted, Output: response.Output, Issues: response.Issues,
		}
		encoded, err := json.Marshal(wire)
		if err != nil {
			return toolOutputFailure(err.Error()), err
		}
		return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: string(encoded)}, nil
	}
	return spec, handler, nil
}

func newExternalToolAdapter(
	definition plan.ToolSpec,
	secrets map[string]string,
	workspace string,
	stderr io.Writer,
	redactor *redact.Redactor,
	quota *toolCallQuota,
) (runtime.HostToolSpec, runtime.ToolHandler, error) {
	input, err := parseConstraint(definition.InputTypeExpression)
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("input type %s: %w", definition.Address, err)
	}
	output, err := parseConstraint(definition.OutputTypeExpression)
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("output type %s: %w", definition.Address, err)
	}
	schema, err := input.JSONSchema()
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("schema %s: %w", definition.Address, err)
	}
	schemaJSON, err := json.Marshal(schema)
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("encode schema %s: %w", definition.Address, err)
	}
	runner := external.NewRunner()
	env := sortedEnv(secrets)
	spec := runtime.HostToolSpec{
		Name:                 definition.ID,
		Description:          quota.describe(definition.ID, definition.Description),
		ParametersJSONSchema: schemaJSON,
	}
	handler := func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		value, _, err := decodeAndValidateArgs(call.ArgumentsJSON, input)
		if err != nil {
			return toolOutputFailure(err.Error()), nil
		}
		if failure, ok := reserveQuota(quota, definition.ID); !ok {
			return failure, nil
		}
		runConfig := external.Config{
			Program:    definition.Program,
			Workspace:  workspace,
			WorkingDir: definition.WorkingDir,
			Input:      input,
			Output:     output,
			Env:        env,
		}
		var stream io.WriteCloser
		if stderr != nil {
			stream = NewRedactingStreamWriter(stderr, redactor)
			runConfig.StderrWriter = stream
		}
		result, err := runner.Run(ctx, runConfig, value)
		if stream != nil {
			closeErr := stream.Close()
			if err == nil && closeErr != nil {
				err = closeErr
			}
		}
		if err != nil {
			quota.rollback(definition.ID)
			return toolOutputFailure(err.Error()), err
		}
		if !result.Accepted {
			quota.rollback(definition.ID)
		}
		var rawOutput *json.RawMessage
		if result.Output != nil {
			encodedOutput, encodeErr := ctyjson.Marshal(*result.Output, output.Type())
			if encodeErr != nil {
				quota.rollback(definition.ID)
				return toolOutputFailure(encodeErr.Error()), encodeErr
			}
			raw := json.RawMessage(encodedOutput)
			rawOutput = &raw
		}
		outputValue := cty.NullVal(output.Type())
		if result.Output != nil {
			outputValue = *result.Output
		}
		if err := evaluatePostconditions(definition.Postconditions, value, outputValue); err != nil {
			quota.rollback(definition.ID)
			return toolOutputFailure(err.Error()), err
		}
		wire := corespec.ToolResponse[json.RawMessage]{
			Accepted: result.Accepted, Output: rawOutput, Issues: result.Issues,
		}
		encoded, err := json.Marshal(wire)
		if err != nil {
			return toolOutputFailure(err.Error()), err
		}
		return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: string(encoded)}, nil
	}
	return spec, handler, nil
}

func newStarlarkAdapter(
	settings researchspec.StarlarkConfig,
	runner starlarkRunner,
	quota *toolCallQuota,
) (runtime.HostToolSpec, runtime.ToolHandler, error) {
	if settings == (researchspec.StarlarkConfig{}) {
		settings = researchspec.DefaultStarlarkConfig()
	}
	input := toolspec.NewConstraint(cty.Object(map[string]cty.Type{
		"code": cty.String, "data_json": cty.String,
	}))
	schema, err := input.JSONSchema()
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("schema %s: %w", researchspec.StarlarkToolName, err)
	}
	schemaJSON, err := json.Marshal(schema)
	if err != nil {
		return runtime.HostToolSpec{}, nil, fmt.Errorf("encode schema %s: %w", researchspec.StarlarkToolName, err)
	}
	description := quota.describe(researchspec.StarlarkToolName, settings.Description+starlarktool.UsageContract)
	spec := runtime.HostToolSpec{
		Name:                 researchspec.StarlarkToolName,
		Description:          description,
		ParametersJSONSchema: schemaJSON,
	}
	handler := func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		value, _, err := decodeAndValidateArgs(call.ArgumentsJSON, input)
		if err != nil {
			return toolOutputFailure(err.Error()), nil
		}
		if failure, ok := reserveQuota(quota, researchspec.StarlarkToolName); !ok {
			return failure, nil
		}
		fields := value.AsValueMap()
		request := starlarktool.WorkerRequest{
			Code:     fields["code"].AsString(),
			DataJSON: fields["data_json"].AsString(),
			Config: starlarktool.Config{
				MaxSteps:       settings.MaxSteps,
				MaxSourceBytes: settings.MaxSourceBytes,
				MaxDataBytes:   settings.MaxDataBytes,
				MaxResultBytes: settings.MaxResultBytes,
				MaxStdoutBytes: settings.MaxStdoutBytes,
			},
			TimeoutNanos: int64(settings.Timeout),
			MemoryLimit:  int64(settings.MemoryLimit),
		}
		if runner == nil {
			quota.rollback(researchspec.StarlarkToolName)
			return toolOutputFailure("starlark worker runner is not configured"), nil
		}
		response, runErr := runner.Run(ctx, request)
		if runErr != nil {
			quota.rollback(researchspec.StarlarkToolName)
			return toolOutputFailure(runErr.Error()), runErr
		}
		if response.Error != nil {
			quota.rollback(researchspec.StarlarkToolName)
			wire := corespec.ToolResponse[starlarktool.Result]{
				Issues: []corespec.Issue{starlarkToolIssue(*response.Error)},
			}
			encoded, err := json.Marshal(wire)
			if err != nil {
				return toolOutputFailure(err.Error()), err
			}
			return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: string(encoded)}, nil
		}
		if response.Result == nil {
			quota.rollback(researchspec.StarlarkToolName)
			return toolOutputFailure("starlark worker exited without a result or error"), nil
		}
		wire := corespec.ToolResponse[starlarktool.Result]{Accepted: true, Output: response.Result}
		encoded, err := json.Marshal(wire)
		if err != nil {
			return toolOutputFailure(err.Error()), err
		}
		return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: string(encoded)}, nil
	}
	return spec, handler, nil
}

func newDocumentAdapter(
	runner documentRunner,
	workspace string,
	quota *toolCallQuota,
) (runtime.HostToolSpec, runtime.ToolHandler, error) {
	schemaJSON, err := readDocumentSchema()
	if err != nil {
		return runtime.HostToolSpec{}, nil, err
	}
	description := "Convert documents in many formats to Markdown: PDF, Word (DOCX), Excel (XLSX/XLS), " +
		"PowerPoint (PPTX), HTML, CSV, JSON, XML, text, ZIP archives, and other formats supported by the installed " +
		"MarkItDown and its optional dependencies. Use this to extract readable source material from documents, " +
		"especially binary PDF and Office files that plain-text readers cannot interpret. Returns complete Markdown " +
		"in content. This host tool is read-only and closed-world: it never writes workspace output files and never " +
		"calls cloud Document Intelligence or Content Understanding endpoints. Input filenames must be relative to " +
		"the current workspace."
	spec := runtime.HostToolSpec{
		Name:                 documentToolName,
		Description:          quota.describe(documentToolName, description),
		ParametersJSONSchema: schemaJSON,
	}
	handler := func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		input, err := parseReadDocumentArguments(call.ArgumentsJSON)
		if err != nil {
			return toolOutputFailure(err.Error()), nil
		}
		if runner == nil || !runner.Available() {
			return toolOutputFailure("r42_read_document requires the markitdown executable, but markitdown is not available on the host"), nil
		}
		if failure, ok := reserveQuota(quota, documentToolName); !ok {
			return failure, nil
		}
		result, err := runner.Invoke(ctx, workspace, input)
		if err != nil {
			quota.rollback(documentToolName)
			failure := toolOutputFailure(err.Error())
			if ctx.Err() != nil {
				return failure, err
			}
			return failure, nil
		}
		encoded, err := json.Marshal(document.Result{Content: result.Content})
		if err != nil {
			quota.rollback(documentToolName)
			return toolOutputFailure(err.Error()), err
		}
		return runtime.ToolOutput{ResultType: runtime.HostToolResultSuccess, TextResultForLLM: string(encoded)}, nil
	}
	return spec, handler, nil
}

func readDocumentSchema() ([]byte, error) {
	properties := map[string]any{
		"filename":       map[string]any{"type": "string", "description": "Positional input filename relative to workspace; omit to read stdin"},
		"extension":      map[string]any{"type": "string", "description": "File extension hint"},
		"mime_type":      map[string]any{"type": "string", "description": "MIME type hint"},
		"charset":        map[string]any{"type": "string", "description": "Input character encoding hint"},
		"use_plugins":    map[string]any{"type": "boolean", "description": "Enable installed local third-party plugins"},
		"list_plugins":   map[string]any{"type": "boolean", "description": "List installed plugins and exit"},
		"keep_data_uris": map[string]any{"type": "boolean", "description": "Preserve embedded data URIs"},
		"version":        map[string]any{"type": "boolean", "description": "Return the installed CLI version and exit"},
		"help":           map[string]any{"type": "boolean", "description": "Return installed CLI help and exit"},
		"stdin":          map[string]any{"type": "string", "description": "Optional text supplied to CLI stdin when filename is omitted"},
	}
	return json.Marshal(map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	})
}

func parseReadDocumentArguments(raw []byte) (document.Input, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return document.Input{}, fmt.Errorf("invalid r42_read_document arguments: %w", err)
	}
	if object == nil {
		return document.Input{}, errors.New("invalid r42_read_document arguments: expected one JSON object")
	}
	for _, forbidden := range forbiddenDocumentFields {
		if _, present := object[forbidden]; present {
			return document.Input{}, fmt.Errorf("r42_read_document does not allow %q: document conversion is read-only and closed-world", forbidden)
		}
	}
	for key := range object {
		if _, allowed := allowedDocumentFields[key]; !allowed {
			return document.Input{}, fmt.Errorf("r42_read_document does not allow unknown field %q", key)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	var parsed struct {
		Filename     string `json:"filename"`
		Extension    string `json:"extension"`
		MIMEType     string `json:"mime_type"`
		Charset      string `json:"charset"`
		UsePlugins   bool   `json:"use_plugins"`
		ListPlugins  bool   `json:"list_plugins"`
		KeepDataURIs bool   `json:"keep_data_uris"`
		Version      bool   `json:"version"`
		Help         bool   `json:"help"`
		Stdin        string `json:"stdin"`
	}
	if err := decoder.Decode(&parsed); err != nil {
		return document.Input{}, fmt.Errorf("invalid r42_read_document arguments: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return document.Input{}, errors.New("invalid r42_read_document arguments: expected exactly one JSON object")
	}
	return document.Input{
		Filename: parsed.Filename, Extension: parsed.Extension, MIMEType: parsed.MIMEType,
		Charset: parsed.Charset, UsePlugins: parsed.UsePlugins, ListPlugins: parsed.ListPlugins,
		KeepDataURIs: parsed.KeepDataURIs, Version: parsed.Version, Help: parsed.Help, Stdin: parsed.Stdin,
	}, nil
}

func decodeAndValidateArgs(arguments []byte, constraint toolspec.Constraint) (cty.Value, []byte, error) {
	trimmed := bytes.TrimSpace(arguments)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	value, err := ctyjson.Unmarshal(trimmed, constraint.Type())
	if err != nil {
		return cty.NilVal, nil, fmt.Errorf("decode arguments: %w", err)
	}
	value, err = constraint.Apply(value)
	if err != nil {
		return cty.NilVal, nil, fmt.Errorf("validate arguments: %w", err)
	}
	encoded, err := ctyjson.Marshal(value, constraint.Type())
	if err != nil {
		return cty.NilVal, nil, fmt.Errorf("encode validated arguments: %w", err)
	}
	return value, encoded, nil
}

func parseConstraint(source string) (toolspec.Constraint, error) {
	expression, diagnostics := hclsyntax.ParseExpression([]byte(source), "saved-tool-type", hcl.InitialPos)
	if diagnostics.HasErrors() {
		return toolspec.Constraint{}, diagnostics
	}
	typeValue, defaults, diagnostics := typeexpr.TypeConstraintWithDefaults(expression)
	if diagnostics.HasErrors() {
		return toolspec.Constraint{}, diagnostics
	}
	if err := corespec.ValidateType(typeValue); err != nil {
		return toolspec.Constraint{}, err
	}
	return toolspec.NewConstraintWithDefaults(typeValue, defaults), nil
}

func evaluatePostconditions(conditions []corespec.Condition, input, output cty.Value) error {
	if len(conditions) == 0 {
		return nil
	}
	for _, condition := range conditions {
		if _, err := condition.Evaluate(map[string]cty.Value{"input": input, "output": output}, nil); err != nil {
			return err
		}
	}
	return nil
}

func starlarkToolIssue(workerError starlarktool.WorkerError) corespec.Issue {
	message := boundedDiagnostic(workerError.Message, 4_096)
	if stdout := boundedDiagnostic(workerError.Stdout, 2_048); stdout != "" {
		message += "\nstdout tail:\n" + stdout
	}
	repairHint := "Repair the Starlark source or input JSON, then call the calculator again."
	switch workerError.Code {
	case "starlark_step_limit", "starlark_timeout", "starlark_output_limit":
		repairHint = "Reduce the calculation size or output, then call the calculator again."
	case "starlark_data_json":
		repairHint = "Provide one valid JSON value in data_json, then call the calculator again."
	}
	return corespec.Issue{Code: workerError.Code, Message: message, RepairHint: &repairHint}
}

func boundedDiagnostic(value string, limit int) string {
	value = strings.TrimSpace(value)
	if len(value) <= limit {
		return value
	}
	return strings.ToValidUTF8(value[len(value)-limit:], "\uFFFD")
}

func sortedEnv(secrets map[string]string) []string {
	if len(secrets) == 0 {
		return nil
	}
	keys := make([]string, 0, len(secrets))
	for key := range secrets {
		if strings.TrimSpace(key) == "" {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+secrets[key])
	}
	return env
}

func toolOutputFailure(message string) runtime.ToolOutput {
	return runtime.ToolOutput{
		ResultType:       runtime.HostToolResultFailure,
		TextResultForLLM: message,
		HandlerError:     message,
	}
}

func reserveQuota(quota *toolCallQuota, toolName string) (runtime.ToolOutput, bool) {
	if err := quota.reserve(toolName); err != nil {
		return toolOutputFailure(err.Error()), false
	}
	return runtime.ToolOutput{}, true
}

type toolCallQuota struct {
	mu     sync.Mutex
	limits map[string]int
	used   map[string]int
}

func newToolCallQuota(limits map[string]int) *toolCallQuota {
	return &toolCallQuota{limits: maps.Clone(limits), used: make(map[string]int)}
}

func (q *toolCallQuota) reserve(toolName string) error {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	limit, configured := q.limits[toolName]
	if !configured {
		return nil
	}
	if q.used[toolName] >= limit {
		return fmt.Errorf(
			"tool %q per-session call quota exhausted (limit %d successful calls); "+
				"this quota will not reset during this session; do not call this tool again; "+
				"continue with existing results or another available tool",
			toolName, limit,
		)
	}
	q.used[toolName]++
	return nil
}

func (q *toolCallQuota) rollback(toolName string) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, configured := q.limits[toolName]; configured && q.used[toolName] > 0 {
		q.used[toolName]--
	}
}

func (q *toolCallQuota) describe(toolName, description string) string {
	if q == nil {
		return description
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	limit, configured := q.limits[toolName]
	if !configured {
		return description
	}
	return description + "\n\nr42 per-session call quota: at most " + strconv.Itoa(limit) + " accepted calls. " +
		"Invalid arguments, execution errors, and accepted=false responses do not consume this quota. " +
		"Once exhausted, this quota will not reset during this session; do not call this tool again."
}

func addressKind(definition plan.ToolSpec) config.AddressKind {
	return config.AddressKind(definition.Kind)
}
