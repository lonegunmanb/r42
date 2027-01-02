package applyeval_test

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/lonegunmanb/r42/internal/applyeval"
	"github.com/lonegunmanb/r42/internal/plan"
	s3spec "github.com/lonegunmanb/r42/internal/s3/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
	"go.uber.org/goleak"
)

func stringPtr(value string) *string {
	return &value
}

func researchSnapshotConfig(t *testing.T, payload map[string]any) cty.Value {
	t.Helper()
	encoded, err := json.Marshal(payload)
	require.NoError(t, err)
	return cty.ObjectVal(map[string]cty.Value{
		"model":   cty.StringVal("<dynamic>"),
		"payload": cty.StringVal(string(encoded)),
	})
}

func deferredResearchNode(t *testing.T, address, expression string) plan.NodeSpec {
	t.Helper()
	return plan.NodeSpec{
		Address: address,
		Kind:    "research",
		Config:  researchSnapshotConfig(t, map[string]any{"expression": expression}),
	}
}

func dynamicResearchNode(t *testing.T, address, expression string, serial bool) plan.NodeSpec {
	t.Helper()
	return plan.NodeSpec{
		Address: address,
		Kind:    "research",
		Config:  researchSnapshotConfig(t, map[string]any{"expression": expression, "serial": serial}),
	}
}

func evalContextForTest(t *testing.T, variables map[string]cty.Value) *hcl.EvalContext {
	t.Helper()
	if variables == nil {
		variables = map[string]cty.Value{}
	}
	return &hcl.EvalContext{
		Variables: variables,
		Functions: applyeval.PureFunctions("/runs/run-1"),
	}
}

func evaluateExpression(t *testing.T, expression string, evalCtx *hcl.EvalContext) (cty.Value, hcl.Diagnostics) {
	t.Helper()
	parsed, diagnostics := hclsyntax.ParseExpression([]byte(expression), "test.hcl", hcl.InitialPos)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	value, diagnostics := parsed.Value(evalCtx)
	return value, diagnostics
}

func TestBuildEvalContextInjectsCompletedResearchAndEvaluatesLocals(t *testing.T) {
	t.Parallel()

	staticNode := plan.NodeSpec{
		Address: "research.static.a",
		Kind:    "research",
		Config: researchSnapshotConfig(t, map[string]any{
			"model":         "test-model",
			"system_prompt": "hello",
			"artifacts": []map[string]any{{
				"Name": "report", "Type": "file", "Path": "report.md",
				"Description": "Report artifact", "Required": true, "NonEmpty": true,
			}},
		}),
	}
	planned, err := plan.NewWithContextAndLocals(
		"/config",
		[]plan.NodeSpec{staticNode},
		map[string]plan.OutputSpec{
			"topic": {
				Value:       cty.UnknownVal(cty.String),
				Description: "topic output",
				Expression:  "local.topic",
			},
		},
		map[string]cty.Value{
			"var":   cty.ObjectVal(map[string]cty.Value{"base": cty.StringVal("old")}),
			"local": cty.ObjectVal(map[string]cty.Value{"topic": cty.UnknownVal(cty.String)}),
		},
		map[string]string{"topic": "upper(research.static.a.result)", "topic2": "upper(local.topic)"},
	)
	require.NoError(t, err)

	snapshot := applyeval.RuntimeSnapshot{
		RunID:        "run-1",
		LogicalRunWD: "/runs/run-1",
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.a": {
				Address: "research.static.a",
				Name:    "a",
				Path:    "/runs/run-1/blocks/a",
				BlobRef: "blob-a",
				Result:  stringPtr("markets"),
				Artifacts: map[string]applyeval.ArtifactRuntimeState{
					"report": {
						ID:            "artifact-1",
						Name:          "report",
						RelPath:       "report.md",
						BlobRef:       "blob-report",
						ContentSHA256: "sha256-report",
					},
				},
			},
		},
		VarOverrides: map[string]applyeval.VarOverride{
			"base": {Value: cty.StringVal("new")},
		},
	}

	evalCtx, err := applyeval.BuildEvalContext(planned, snapshot)
	require.NoError(t, err)

	assert.Equal(t, "new", evalCtx.Variables["var"].GetAttr("base").AsString())
	research := evalCtx.Variables["research"].GetAttr("static").GetAttr("a")
	assert.Equal(t, "/runs/run-1/blocks/a", research.GetAttr("path").AsString())
	assert.Equal(t, "markets", research.GetAttr("result").AsString())
	artifact := research.GetAttr("artifact").Index(cty.StringVal("report"))
	assert.Equal(t, "artifact-1", artifact.GetAttr("id").AsString())
	assert.Equal(t, "report", artifact.GetAttr("name").AsString())
	assert.Equal(t, "/runs/run-1/blocks/a/report.md", artifact.GetAttr("path").AsString())
	assert.Equal(t, "Report artifact", artifact.GetAttr("description").AsString())
	assert.True(t, artifact.GetAttr("required").True())
	assert.True(t, artifact.GetAttr("non_empty").True())
	assert.Equal(t, "MARKETS", evalCtx.Variables["local"].GetAttr("topic").AsString())

	outputs, err := applyeval.EvalOutputs(evalCtx, planned)
	require.NoError(t, err)
	assert.Equal(t, "MARKETS", outputs["topic"].Value.AsString())
	assert.Equal(t, "topic output", outputs["topic"].Description)
	assert.False(t, outputs["topic"].Sensitive)
}

func TestEvalReadyResearchDeferredFiveStepPipelineAndToolValidation(t *testing.T) {
	t.Parallel()

	contextValues := map[string]cty.Value{
		"research": cty.ObjectVal(map[string]cty.Value{
			"static": cty.ObjectVal(map[string]cty.Value{
				"a": cty.ObjectVal(map[string]cty.Value{
					"result": cty.StringVal("markets"),
				}),
			}),
		}),
	}
	evalCtx := evalContextForTest(t, contextValues)
	validToolID := "tool_finish_11111111-1111-1111-1111-111111111111"
	tools := map[string]plan.ToolSpec{
		validToolID: {ID: validToolID, Address: "go_tool.finish", Kind: "go"},
	}

	expression := fmt.Sprintf(`{ model = "test-model", system_prompt = research.static.a.result, tool_ids = [%q], artifact = {}, retry = null, qc = null }`, validToolID)
	resolved, err := applyeval.EvalReadyResearch(evalCtx, deferredResearchNode(t, "research.static.deferred", expression), tools)
	require.NoError(t, err)
	assert.Equal(t, "test-model", resolved.Config.Model)
	assert.Equal(t, "markets", resolved.Config.SystemPrompt)
	assert.Equal(t, []string{validToolID}, resolved.Config.Policy.ToolIDs)

	missingID := "tool_missing_22222222-2222-2222-2222-222222222222"
	missingExpression := fmt.Sprintf(`{ model = "test-model", system_prompt = research.static.a.result, tool_ids = [%q], artifact = {}, retry = null, qc = null }`, missingID)
	_, err = applyeval.EvalReadyResearch(evalCtx, deferredResearchNode(t, "research.static.missing", missingExpression), tools)
	require.Error(t, err)
	assert.Contains(t, err.Error(), missingID)

	staticConfig := researchSnapshotConfig(t, map[string]any{
		"model":         "static-model",
		"system_prompt": "static prompt",
	})
	resolvedStatic, err := applyeval.EvalReadyResearch(evalCtx, plan.NodeSpec{
		Address: "research.static.ready",
		Kind:    "research",
		Config:  staticConfig,
	}, nil)
	require.NoError(t, err)
	assert.Equal(t, "static-model", resolvedStatic.Config.Model)
	assert.Equal(t, "static prompt", resolvedStatic.Config.SystemPrompt)
	assert.Empty(t, resolvedStatic.Expression)
}

func TestEvalDynamicResearchPreservesTaskOrderAndInjectsTuple(t *testing.T) {
	t.Parallel()

	expression := `[for i in range(0, 11) : { model = "test-model", system_prompt = "task-${i}", prompt = "prompt-${i}", artifact = {}, retry = null, qc = null }]`
	evalCtx := evalContextForTest(t, nil)
	materialized, err := applyeval.EvalDynamicResearch(
		evalCtx,
		dynamicResearchNode(t, "research.dynamic.followup", expression, false),
		nil,
	)
	require.NoError(t, err)
	assert.False(t, materialized.Serial)
	require.Len(t, materialized.Tasks, 11)

	taskTenPosition := -1
	taskTwoPosition := -1
	for index, task := range materialized.Tasks {
		assert.Equal(t, index, task.Index)
		assert.Equal(t, fmt.Sprintf("research.dynamic.followup.tasks[%d]", index), task.Address)
		assert.Equal(t, "test-model", task.Plan.Config.Model)
		assert.Equal(t, fmt.Sprintf("task-%d", index), task.Plan.Config.SystemPrompt)
		assert.Equal(t, "prompt-"+strconv.Itoa(index), task.TaskValue.GetAttr("prompt").AsString())
		switch task.Address {
		case "research.dynamic.followup.tasks[10]":
			taskTenPosition = index
		case "research.dynamic.followup.tasks[2]":
			taskTwoPosition = index
		}
	}
	assert.Greater(t, taskTenPosition, taskTwoPosition)

	serial, err := applyeval.EvalDynamicResearch(
		evalCtx,
		dynamicResearchNode(t, "research.dynamic.serial", expression, true),
		nil,
	)
	require.NoError(t, err)
	assert.True(t, serial.Serial)

	_, err = applyeval.EvalDynamicResearch(
		evalCtx,
		dynamicResearchNode(t, "research.dynamic.invalid", `{ model = "m", system_prompt = "p" }`, false),
		nil,
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "list")

	planned, err := plan.NewWithContextAndLocals(
		"/config",
		nil,
		map[string]plan.OutputSpec{
			"second": {Value: cty.UnknownVal(cty.String), Expression: "research.dynamic.followup.tasks[1].result"},
		},
		map[string]cty.Value{
			"research": cty.ObjectVal(map[string]cty.Value{
				"dynamic": cty.ObjectVal(map[string]cty.Value{
					"followup": cty.ObjectVal(map[string]cty.Value{
						"path":  cty.StringVal("/runs/run-1/blocks/followup"),
						"tasks": cty.DynamicVal,
					}),
				}),
			}),
		},
		map[string]string{
			"first": "research.dynamic.followup.tasks[0].result",
		},
	)
	require.NoError(t, err)

	snapshot := applyeval.RuntimeSnapshot{
		LogicalRunWD: "/runs/run-1",
		DynamicResearch: map[string]applyeval.DynamicResearchRuntimeResult{
			"research.dynamic.followup": {
				Address: "research.dynamic.followup",
				Name:    "followup",
				Tasks: []applyeval.ResearchRuntimeResult{
					{
						Address:   "research.dynamic.followup.tasks[0]",
						Name:      "task-0",
						Path:      "/runs/run-1/blocks/followup/0",
						BlobRef:   "blob-0",
						Result:    stringPtr("done-0"),
						Artifacts: map[string]applyeval.ArtifactRuntimeState{},
					},
					{
						Address: "research.dynamic.followup.tasks[1]",
						Name:    "task-1",
						Path:    "/runs/run-1/blocks/followup/1",
						BlobRef: "blob-1",
						Result:  stringPtr("done-1"),
						Artifacts: map[string]applyeval.ArtifactRuntimeState{
							"evidence": {ID: "artifact-2", Name: "evidence", RelPath: "evidence.json"},
						},
					},
				},
			},
		},
	}
	builtCtx, err := applyeval.BuildEvalContext(planned, snapshot)
	require.NoError(t, err)
	dynamicValue := builtCtx.Variables["research"].GetAttr("dynamic").GetAttr("followup")
	assert.Equal(t, "/runs/run-1/blocks/followup", dynamicValue.GetAttr("path").AsString())
	tasksValue := dynamicValue.GetAttr("tasks")
	require.Equal(t, 2, tasksValue.LengthInt())
	firstTask := tasksValue.Index(cty.NumberIntVal(0))
	assert.Equal(t, "done-0", firstTask.GetAttr("result").AsString())
	assert.Equal(t, "task-0", firstTask.GetAttr("name").AsString())
	secondTask := tasksValue.Index(cty.NumberIntVal(1))
	assert.Equal(t, "done-1", secondTask.GetAttr("result").AsString())
	assert.Equal(t, "artifact-2", secondTask.GetAttr("artifact").Index(cty.StringVal("evidence")).GetAttr("id").AsString())
	assert.Equal(t, "balanced", firstTask.GetAttr("final_qc_strictness").AsString())
	assert.Equal(t, "done-0", builtCtx.Variables["local"].GetAttr("first").AsString())

	outputs, err := applyeval.EvalOutputs(builtCtx, planned)
	require.NoError(t, err)
	assert.Equal(t, "done-1", outputs["second"].Value.AsString())
}

func TestEvalReadyS3FolderBindsPrefixAndUpstreamBlob(t *testing.T) {
	t.Parallel()

	provider := s3spec.ProviderConfig{Region: "us-east-1", Endpoint: "https://s3.example.test"}
	folder := s3spec.FolderConfig{
		Bucket:            "reports",
		Source:            "/runs/run-42/blocks/a",
		Prefix:            "base",
		UseRunIDSubfolder: true,
		Exclude:           []string{"**/*.tmp"},
	}
	encoded, err := s3spec.EncodeFolderPlan(provider, folder)
	require.NoError(t, err)
	node := plan.NodeSpec{Address: "s3_folder.upload", Kind: "s3_folder", Config: encoded}

	snapshot := applyeval.RuntimeSnapshot{
		RunID: "run-42",
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.a": {
				Address: "research.static.a",
				Name:    "a",
				Path:    "/runs/run-42/blocks/a",
				BlobRef: "blob-upstream",
			},
		},
	}
	materialized, err := applyeval.EvalReadyS3Folder(node, snapshot)
	require.NoError(t, err)
	assert.Equal(t, provider, materialized.Provider)
	assert.Equal(t, "reports", materialized.Bucket)
	assert.Equal(t, "/runs/run-42/blocks/a", materialized.Source)
	assert.Equal(t, "base/run-42", materialized.Prefix)
	assert.Equal(t, []string{"**/*.tmp"}, materialized.Exclude)
	assert.Equal(t, "blob-upstream", materialized.UpstreamBlobRef)

	snapshot.Research["research.static.a"] = applyeval.ResearchRuntimeResult{
		Address: "research.static.a",
		Name:    "a",
		Path:    "/runs/run-42/blocks/a",
	}
	_, err = applyeval.EvalReadyS3Folder(node, snapshot)
	require.ErrorIs(t, err, applyeval.ErrUnresolvedUpstream)

	snapshot.Research = nil
	snapshot.DynamicResearch = map[string]applyeval.DynamicResearchRuntimeResult{
		"research.dynamic.followup": {
			Address: "research.dynamic.followup",
			Name:    "followup",
			Tasks: []applyeval.ResearchRuntimeResult{{
				Address: "research.dynamic.followup.tasks[0]",
				Path:    "/runs/run-42/blocks/dynamic/0",
				BlobRef: "blob-dynamic",
			}},
		},
	}
	folder.Source = "/runs/run-42/blocks/dynamic/0"
	encoded, err = s3spec.EncodeFolderPlan(provider, folder)
	require.NoError(t, err)
	node.Config = encoded
	materialized, err = applyeval.EvalReadyS3Folder(node, snapshot)
	require.NoError(t, err)
	assert.Equal(t, "blob-dynamic", materialized.UpstreamBlobRef)

	folder.UseRunIDSubfolder = false
	folder.Source = "/runs/run-42/unrelated"
	encoded, err = s3spec.EncodeFolderPlan(provider, folder)
	require.NoError(t, err)
	node.Config = encoded
	materialized, err = applyeval.EvalReadyS3Folder(node, snapshot)
	require.NoError(t, err)
	assert.Equal(t, "base", materialized.Prefix)
	assert.Empty(t, materialized.UpstreamBlobRef)
}

func TestBuildEvalContextInjectsS3FolderResult(t *testing.T) {
	t.Parallel()

	planned, err := plan.NewWithContextAndLocals(
		"/config",
		nil,
		map[string]plan.OutputSpec{
			"s3_count": {Value: cty.UnknownVal(cty.Number), Expression: "s3_folder.upload.result.object_count"},
		},
		map[string]cty.Value{
			"s3_folder": cty.ObjectVal(map[string]cty.Value{
				"upload": cty.ObjectVal(map[string]cty.Value{
					"address": cty.StringVal("s3_folder.upload"),
					"kind":    cty.StringVal("s3_folder"),
					"bucket":  cty.StringVal("reports"),
					"prefix":  cty.StringVal("base/run-42"),
					"result":  cty.DynamicVal,
				}),
			}),
		},
		map[string]string{"s3root": "s3_folder.upload.result.root"},
	)
	require.NoError(t, err)

	snapshot := applyeval.RuntimeSnapshot{
		LogicalRunWD: "/runs/run-42",
		S3Folders: map[string]applyeval.S3FolderRuntimeResult{
			"s3_folder.upload": {
				Address:     "s3_folder.upload",
				Name:        "upload",
				Bucket:      "reports",
				Prefix:      "base/run-42",
				Root:        "s3://reports/base/run-42",
				ObjectCount: 7,
			},
		},
	}
	evalCtx, err := applyeval.BuildEvalContext(planned, snapshot)
	require.NoError(t, err)
	assert.Equal(t, "s3://reports/base/run-42", evalCtx.Variables["local"].GetAttr("s3root").AsString())
	result := evalCtx.Variables["s3_folder"].GetAttr("upload").GetAttr("result")
	assert.Equal(t, "reports", result.GetAttr("bucket").AsString())
	assert.Equal(t, "base/run-42", result.GetAttr("prefix").AsString())
	assert.Equal(t, "s3://reports/base/run-42", result.GetAttr("root").AsString())
	objectCount, _ := result.GetAttr("object_count").AsBigFloat().Int64()
	assert.Equal(t, int64(7), objectCount)

	outputs, err := applyeval.EvalOutputs(evalCtx, planned)
	require.NoError(t, err)
	assert.Equal(t, "7", outputs["s3_count"].Value.AsBigFloat().Text('f', 0))

	snapshot.S3Folders["s3_folder.upload"] = applyeval.S3FolderRuntimeResult{
		Address: "s3_folder.upload", Name: "upload", Bucket: "reports", Prefix: "base/run-42", ObjectCount: 0,
	}
	evalCtx, err = applyeval.BuildEvalContext(planned, snapshot)
	require.NoError(t, err)
	assert.Equal(t, "s3://reports/base/run-42", evalCtx.Variables["s3_folder"].GetAttr("upload").GetAttr("result").GetAttr("root").AsString())
}

func TestEvalOutputsPreservesSensitiveMarks(t *testing.T) {
	t.Parallel()

	plannedOutput := corespec.MarkSensitive(cty.ObjectVal(map[string]cty.Value{
		"token": cty.StringVal("planned-secret"),
	}))
	planned, err := plan.NewWithContextAndLocals(
		"/config",
		nil,
		map[string]plan.OutputSpec{
			"combined": {
				Value:       cty.UnknownVal(cty.String),
				Description: "combined secret",
				Expression:  `"${local.secret}-suffix"`,
			},
			"nested": {
				Value:      cty.DynamicVal,
				Expression: "{ secret = local.secret, count = 2 }",
			},
			"planned": {
				Value:       plannedOutput,
				Description: "already marked",
			},
			"redacted": {
				Value:      corespec.MarkSensitive(cty.UnknownVal(cty.String)),
				Expression: `"public-value"`,
			},
		},
		map[string]cty.Value{
			"var": cty.ObjectVal(map[string]cty.Value{"token": cty.StringVal("plain")}),
		},
		map[string]string{"secret": `"${var.token}-local"`},
	)
	require.NoError(t, err)

	snapshot := applyeval.RuntimeSnapshot{
		LogicalRunWD: "/runs/run-1",
		VarOverrides: map[string]applyeval.VarOverride{
			"token": {Value: cty.StringVal("secret-value"), Sensitive: true},
		},
	}
	evalCtx, err := applyeval.BuildEvalContext(planned, snapshot)
	require.NoError(t, err)
	assert.True(t, evalCtx.Variables["local"].GetAttr("secret").ContainsMarked())

	outputs, err := applyeval.EvalOutputs(evalCtx, planned)
	require.NoError(t, err)

	combined := outputs["combined"]
	assert.True(t, combined.Sensitive)
	assert.True(t, combined.Value.ContainsMarked())
	assert.True(t, corespec.IsSensitive(combined.Value))
	unmarkedCombined, _ := combined.Value.Unmark()
	assert.Equal(t, "secret-value-local-suffix", unmarkedCombined.AsString())
	assert.Equal(t, "combined secret", combined.Description)

	nested := outputs["nested"]
	assert.True(t, nested.Sensitive)
	assert.True(t, nested.Value.ContainsMarked())
	assert.True(t, corespec.IsSensitive(nested.Value))
	assert.True(t, nested.Value.GetAttr("secret").ContainsMarked())

	plannedOut := outputs["planned"]
	assert.True(t, plannedOut.Sensitive)
	assert.True(t, plannedOut.Value.ContainsMarked())
	assert.True(t, plannedOut.Value.RawEquals(plannedOutput))

	redacted := outputs["redacted"]
	assert.True(t, redacted.Sensitive)
	assert.True(t, redacted.Value.ContainsMarked())
}

//nolint:paralleltest // Probe 5 measures elapsed time and verifies goroutine leaks, so the probes run serially.
func TestApplyEval_Adversarial(t *testing.T) {
	// Probe 5 is a timing and goroutine-leak check; keep it non-parallel.
	t.Run("probe 1 unresolved upstream and dynamic local", func(t *testing.T) { //nolint:paralleltest // Serial goleak probe.
		planned, err := plan.NewWithContextAndLocals(
			"/config",
			nil,
			nil,
			map[string]cty.Value{
				"research": cty.ObjectVal(map[string]cty.Value{
					"static": cty.ObjectVal(map[string]cty.Value{
						"a": cty.ObjectVal(map[string]cty.Value{
							"path":   cty.StringVal("/runs/run-1/blocks/a"),
							"result": cty.UnknownVal(cty.String),
						}),
					}),
				}),
			},
			map[string]string{"topic": "upper(research.static.a.result)", "topic2": "upper(local.topic)"},
		)
		require.NoError(t, err)

		evalCtx, err := applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{
			LogicalRunWD: "/runs/run-1",
		})
		require.NoError(t, err)
		local := evalCtx.Variables["local"].GetAttr("topic")
		assert.True(t, local.RawEquals(cty.DynamicVal))
		assert.False(t, local.IsWhollyKnown())
		localTwo := evalCtx.Variables["local"].GetAttr("topic2")
		assert.True(t, localTwo.RawEquals(cty.DynamicVal))
		assert.False(t, localTwo.IsWhollyKnown())

		_, err = applyeval.EvalReadyResearch(
			evalCtx,
			deferredResearchNode(t, "research.static.deferred",
				`{ model = "m", system_prompt = research.static.a.result, artifact = {}, retry = null, qc = null }`),
			nil,
		)
		require.ErrorIs(t, err, applyeval.ErrUnresolvedUpstream)
		assert.Equal(t, applyeval.ErrUnresolvedUpstream, err)

		_, err = applyeval.EvalDynamicResearch(
			evalCtx,
			dynamicResearchNode(t, "research.dynamic.deferred",
				`[for x in [research.static.a.result] : { model = "m", system_prompt = x, artifact = {}, retry = null, qc = null }]`,
				false),
			nil,
		)
		require.ErrorIs(t, err, applyeval.ErrUnresolvedUpstream)
		assert.Equal(t, applyeval.ErrUnresolvedUpstream, err)
	})

	t.Run("probe 2 local cycle detection", func(t *testing.T) { //nolint:paralleltest // Serial goleak probe.
		planned, err := plan.NewWithContextAndLocals(
			"/config",
			nil,
			nil,
			map[string]cty.Value{"local": cty.EmptyObjectVal},
			map[string]string{"a": "local.b", "b": "local.a"},
		)
		require.NoError(t, err)
		_, err = applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{LogicalRunWD: "/runs/run-1"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cycle")

		err = applyeval.LocalExpressions(
			&hcl.EvalContext{Variables: map[string]cty.Value{}},
			map[string]string{"a": "local.a"},
		)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cycle")
	})

	t.Run("probe 3 impure functions are rejected", func(t *testing.T) { //nolint:paralleltest // Serial goleak probe.
		funcs := applyeval.PureFunctions("/logical/run")
		for _, forbidden := range []string{
			"file", "fileexists", "fileset", "filebase64", "filemd5", "filesha1", "filesha256", "filesha512",
			"templatefile", "abspath", "pathexpand", "timestamp", "cwd", "local_timestamp", "env", "vault",
			"consul_key", "uuid", "uuidv4", "bcrypt",
		} {
			_, exists := funcs[forbidden]
			assert.False(t, exists, "function %q must be excluded", forbidden)
		}
		for _, required := range []string{
			"upper", "one", "tool_name", "jsondecodewithtype", "artifact", "run_wd", "block_wd",
		} {
			_, exists := funcs[required]
			assert.True(t, exists, "function %q must be available", required)
		}
		evalCtx := &hcl.EvalContext{Variables: map[string]cty.Value{}, Functions: funcs}
		for _, expression := range []string{
			`file("/etc/passwd")`, `cwd()`, `local_timestamp()`, `timestamp()`, `env("PATH")`,
			`fileexists("x")`, `templatefile("a", {})`, `abspath(".")`, `pathexpand("~")`,
		} {
			_, diagnostics := evaluateExpression(t, expression, evalCtx)
			assert.True(t, diagnostics.HasErrors(), "expression %q must be rejected", expression)
		}
		value, diagnostics := evaluateExpression(t, `upper("abc")`, evalCtx)
		require.False(t, diagnostics.HasErrors(), diagnostics.Error())
		assert.Equal(t, "ABC", value.AsString())

		value, diagnostics = evaluateExpression(t, `run_wd()`, evalCtx)
		require.False(t, diagnostics.HasErrors(), diagnostics.Error())
		assert.Equal(t, "/logical/run", value.AsString())
		value, diagnostics = evaluateExpression(t, `block_wd()`, evalCtx)
		require.False(t, diagnostics.HasErrors(), diagnostics.Error())
		assert.Equal(t, "/logical/run", value.AsString())

		value, diagnostics = evaluateExpression(t, `artifact("report")`, evalCtx)
		require.False(t, diagnostics.HasErrors(), diagnostics.Error())
		assert.Equal(t, "report", value.GetAttr("name").AsString())
		value, diagnostics = evaluateExpression(t, `one([42])`, evalCtx)
		require.False(t, diagnostics.HasErrors(), diagnostics.Error())
		assert.Equal(t, "42", value.AsBigFloat().Text('f', 0))

		emptyFuncs := &hcl.EvalContext{Variables: map[string]cty.Value{}, Functions: applyeval.PureFunctions("")}
		_, diagnostics = evaluateExpression(t, `run_wd()`, emptyFuncs)
		assert.True(t, diagnostics.HasErrors())
		_, diagnostics = evaluateExpression(t, `block_wd()`, emptyFuncs)
		assert.True(t, diagnostics.HasErrors())
	})

	t.Run("probe 4 sensitive var override reaches output", func(t *testing.T) { //nolint:paralleltest // Serial goleak probe.
		planned, err := plan.NewWithContextAndLocals(
			"/config",
			nil,
			map[string]plan.OutputSpec{
				"secret": {Value: cty.UnknownVal(cty.String), Expression: `"${local.secret}-suffix"`},
			},
			map[string]cty.Value{
				"var": cty.ObjectVal(map[string]cty.Value{"token": cty.StringVal("plain")}),
			},
			map[string]string{"secret": `"${var.token}-local"`},
		)
		require.NoError(t, err)
		evalCtx, err := applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{
			LogicalRunWD: "/runs/run-1",
			VarOverrides: map[string]applyeval.VarOverride{
				"token": {Value: cty.StringVal("secret-value"), Sensitive: true},
			},
		})
		require.NoError(t, err)
		outputs, err := applyeval.EvalOutputs(evalCtx, planned)
		require.NoError(t, err)
		assert.True(t, outputs["secret"].Sensitive)
		assert.True(t, outputs["secret"].Value.ContainsMarked())
		assert.True(t, corespec.IsSensitive(outputs["secret"].Value))
	})

	t.Run("probe 5 fifty nodes and twenty locals stay within budget", func(t *testing.T) { //nolint:paralleltest // Timed serial goleak probe.
		nodes := make([]plan.NodeSpec, 0, 50)
		research := make(map[string]applyeval.ResearchRuntimeResult, 50)
		for index := range 50 {
			address := fmt.Sprintf("research.static.n%d", index)
			nodes = append(nodes, plan.NodeSpec{Address: address, Kind: "research", Config: cty.EmptyObjectVal})
			research[address] = applyeval.ResearchRuntimeResult{
				Address: address,
				Name:    fmt.Sprintf("n%d", index),
				Path:    fmt.Sprintf("/runs/run-1/blocks/n%d", index),
				BlobRef: fmt.Sprintf("blob-%d", index),
				Result:  stringPtr(fmt.Sprintf("value-%d", index)),
			}
		}
		locals := make(map[string]string, 20)
		locals["l0"] = `"seed"`
		for index := 1; index < 20; index++ {
			locals[fmt.Sprintf("l%d", index)] = fmt.Sprintf(`"${local.l%d}-%d"`, index-1, index)
		}
		planned, err := plan.NewWithContextAndLocals(
			"/config",
			nodes,
			map[string]plan.OutputSpec{
				"summary": {Value: cty.UnknownVal(cty.String), Expression: "local.l19"},
			},
			map[string]cty.Value{"local": cty.EmptyObjectVal},
			locals,
		)
		require.NoError(t, err)
		snapshot := applyeval.RuntimeSnapshot{
			RunID:        "run-1",
			LogicalRunWD: "/runs/run-1",
			Research:     research,
		}

		started := time.Now()
		evalCtx, err := applyeval.BuildEvalContext(planned, snapshot)
		require.NoError(t, err)
		outputs, err := applyeval.EvalOutputs(evalCtx, planned)
		require.NoError(t, err)
		elapsed := time.Since(started)
		assert.Equal(t, "seed-1-2-3-4-5-6-7-8-9-10-11-12-13-14-15-16-17-18-19", outputs["summary"].Value.AsString())
		assert.Less(t, elapsed, 200*time.Millisecond)
	})
	goleak.VerifyNone(t)
}

func BenchmarkApplyEval(b *testing.B) {
	nodes := make([]plan.NodeSpec, 0, 50)
	research := make(map[string]applyeval.ResearchRuntimeResult, 50)
	for index := range 50 {
		address := fmt.Sprintf("research.static.n%d", index)
		nodes = append(nodes, plan.NodeSpec{Address: address, Kind: "research", Config: cty.EmptyObjectVal})
		research[address] = applyeval.ResearchRuntimeResult{
			Address: address,
			Name:    fmt.Sprintf("n%d", index),
			Path:    fmt.Sprintf("/runs/run-1/blocks/n%d", index),
			BlobRef: fmt.Sprintf("blob-%d", index),
			Result:  stringPtr(fmt.Sprintf("value-%d", index)),
		}
	}
	locals := make(map[string]string, 20)
	locals["l0"] = `"seed"`
	for index := 1; index < 20; index++ {
		locals[fmt.Sprintf("l%d", index)] = fmt.Sprintf(`"${local.l%d}-%d"`, index-1, index)
	}
	planned, err := plan.NewWithContextAndLocals(
		"/config",
		nodes,
		map[string]plan.OutputSpec{
			"summary": {Value: cty.UnknownVal(cty.String), Expression: "local.l19"},
		},
		map[string]cty.Value{"local": cty.EmptyObjectVal},
		locals,
	)
	if err != nil {
		b.Fatalf("build plan: %v", err)
	}
	snapshot := applyeval.RuntimeSnapshot{
		RunID:        "run-1",
		LogicalRunWD: "/runs/run-1",
		Research:     research,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		evalCtx, buildErr := applyeval.BuildEvalContext(planned, snapshot)
		if buildErr != nil {
			b.Fatalf("build eval context: %v", buildErr)
		}
		if _, evalErr := applyeval.EvalOutputs(evalCtx, planned); evalErr != nil {
			b.Fatalf("evaluate outputs: %v", evalErr)
		}
	}
}

func TestPureFunctionsKeepsToolNameAndJSONDecode(t *testing.T) {
	t.Parallel()

	funcs := applyeval.PureFunctions("/runs/run-1")
	evalCtx := &hcl.EvalContext{Variables: map[string]cty.Value{}, Functions: funcs}
	value, diagnostics := evaluateExpression(t, `tool_name({ address = "go_tool.finish", kind = "go" })`, evalCtx)
	require.False(t, diagnostics.HasErrors(), diagnostics.Error())
	assert.Equal(t, "go_tool_finish", value.AsString())

	_, ok := funcs["jsondecodewithtype"]
	assert.True(t, ok)
	assert.NotContains(t, funcs, "cwd")
	assert.NotContains(t, funcs, "local_timestamp")
}

func TestEvalReadyResearchResolvesArtifactReferences(t *testing.T) {
	t.Parallel()

	evalCtx := evalContextForTest(t, nil)
	expression := `{ model = "m", system_prompt = "${artifact("report").path}", artifact = {}, retry = null, qc = null }`
	_, err := applyeval.EvalReadyResearch(evalCtx, deferredResearchNode(t, "research.static.ref", expression), nil)
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "artifact") || strings.Contains(err.Error(), "report"))
}

func TestEvalReadyResearchRejectsParseAndEvaluationErrors(t *testing.T) {
	t.Parallel()

	evalCtx := evalContextForTest(t, nil)
	_, err := applyeval.EvalReadyResearch(evalCtx, deferredResearchNode(t, "research.static.bad", `{`), nil)
	require.Error(t, err)

	_, err = applyeval.EvalReadyResearch(evalCtx, deferredResearchNode(t, "research.static.bad2", `missing.value`), nil)
	require.Error(t, err)

	_, err = applyeval.EvalDynamicResearch(evalCtx, dynamicResearchNode(t, "research.dynamic.bad", `[`, false), nil)
	require.Error(t, err)
}

func TestBuildEvalContextRejectsNilPlanAndInvalidOverrides(t *testing.T) {
	t.Parallel()

	_, err := applyeval.BuildEvalContext(nil, applyeval.RuntimeSnapshot{})
	require.Error(t, err)

	planned, err := plan.NewWithContextAndLocals(
		"/config",
		nil,
		nil,
		map[string]cty.Value{
			"var":       cty.StringVal("not-an-object"),
			"research":  cty.DynamicVal,
			"s3_folder": cty.DynamicVal,
		},
		nil,
	)
	require.NoError(t, err)
	evalCtx, err := applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{
		LogicalRunWD: "/runs/run-1",
		VarOverrides: map[string]applyeval.VarOverride{
			"token": {Value: cty.StringVal("value")},
		},
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.a": {
				Address: "research.static.a",
				Name:    "a",
				Path:    "/runs/run-1/blocks/a",
			},
		},
		S3Folders: map[string]applyeval.S3FolderRuntimeResult{
			"s3_folder.upload": {
				Address: "s3_folder.upload",
				Name:    "upload",
				Bucket:  "reports",
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "value", evalCtx.Variables["var"].GetAttr("token").AsString())
	assert.Equal(t, "/runs/run-1/blocks/a", evalCtx.Variables["research"].GetAttr("static").GetAttr("a").GetAttr("path").AsString())
	assert.Equal(t, "reports", evalCtx.Variables["s3_folder"].GetAttr("upload").GetAttr("result").GetAttr("bucket").AsString())

	_, err = applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{
		VarOverrides: map[string]applyeval.VarOverride{
			"broken": {},
		},
	})
	require.Error(t, err)

	err = applyeval.LocalExpressions(nil, map[string]string{"a": `"value"`})
	require.Error(t, err)
	require.NoError(t, applyeval.LocalExpressions(&hcl.EvalContext{}, nil))
}

func TestBuildEvalContextHandlesArtifactPathFallbacks(t *testing.T) {
	t.Parallel()

	planned, err := plan.NewWithContextAndLocals(
		"/config",
		nil,
		nil,
		map[string]cty.Value{
			"var": cty.ObjectVal(map[string]cty.Value{
				"keep": cty.StringVal("kept"),
				"base": cty.StringVal("old"),
			}),
		},
		nil,
	)
	require.NoError(t, err)
	evalCtx, err := applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{
		LogicalRunWD: "/runs/run-1",
		VarOverrides: map[string]applyeval.VarOverride{
			"base": {Value: cty.StringVal("new")},
		},
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.a": {
				Address: "research.static.a",
				Name:    "a",
				Path:    "/runs/run-1/blocks/a",
				Artifacts: map[string]applyeval.ArtifactRuntimeState{
					"abs": {ID: "id-abs", RelPath: "D:/reports/abs.md"},
					"rel": {Name: "rel", RelPath: "rel.md"},
				},
			},
			"research.static.b": {
				Address: "research.static.b",
				Name:    "b",
				Artifacts: map[string]applyeval.ArtifactRuntimeState{
					"bare": {Name: "bare", RelPath: "bare.md"},
				},
			},
		},
	})
	require.NoError(t, err)
	varValue := evalCtx.Variables["var"]
	assert.Equal(t, "kept", varValue.GetAttr("keep").AsString())
	assert.Equal(t, "new", varValue.GetAttr("base").AsString())

	artifactsA := evalCtx.Variables["research"].GetAttr("static").GetAttr("a").GetAttr("artifact")
	absArtifact := artifactsA.Index(cty.StringVal("abs"))
	assert.Equal(t, "id-abs", absArtifact.GetAttr("id").AsString())
	assert.Equal(t, "abs", absArtifact.GetAttr("name").AsString())
	assert.Equal(t, "D:/reports/abs.md", absArtifact.GetAttr("path").AsString())
	assert.Equal(t, "/runs/run-1/blocks/a/rel.md", artifactsA.Index(cty.StringVal("rel")).GetAttr("path").AsString())

	artifactsB := evalCtx.Variables["research"].GetAttr("static").GetAttr("b").GetAttr("artifact")
	assert.Equal(t, "bare.md", artifactsB.Index(cty.StringVal("bare")).GetAttr("path").AsString())
}

func TestEvalDynamicResearchValidatesTasksAndTools(t *testing.T) {
	t.Parallel()

	evalCtx := evalContextForTest(t, nil)
	missingToolID := "tool_missing_33333333-3333-3333-3333-333333333333"
	expression := fmt.Sprintf(`[for i in range(0, 2) : { model = "m", system_prompt = "task-${i}", tool_ids = [%q], artifact = {}, retry = null, qc = null }]`, missingToolID)
	_, err := applyeval.EvalDynamicResearch(evalCtx, dynamicResearchNode(t, "research.dynamic.tools", expression, false), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), missingToolID)

	artifactExpression := `[{ model = "m", system_prompt = "${artifact("missing").path}", artifact = {}, retry = null, qc = null }]`
	_, err = applyeval.EvalDynamicResearch(evalCtx, dynamicResearchNode(t, "research.dynamic.artifacts", artifactExpression, false), nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing")
}

func TestEvalReadyS3FolderRejectsUnresolvedDynamicUpstream(t *testing.T) {
	t.Parallel()

	provider := s3spec.ProviderConfig{Region: "us-east-1"}
	encoded, err := s3spec.EncodeFolderPlan(provider, s3spec.FolderConfig{
		Bucket: "reports",
		Source: "/runs/run-1/blocks/dynamic/0",
	})
	require.NoError(t, err)
	_, err = applyeval.EvalReadyS3Folder(plan.NodeSpec{
		Address: "s3_folder.upload",
		Kind:    "s3_folder",
		Config:  encoded,
	}, applyeval.RuntimeSnapshot{
		RunID: "run-1",
		DynamicResearch: map[string]applyeval.DynamicResearchRuntimeResult{
			"research.dynamic.followup": {
				Address: "research.dynamic.followup",
				Name:    "followup",
				Tasks: []applyeval.ResearchRuntimeResult{{
					Address: "research.dynamic.followup.tasks[0]",
					Path:    "/runs/run-1/blocks/dynamic/0",
				}},
			},
		},
	})
	require.ErrorIs(t, err, applyeval.ErrUnresolvedUpstream)
}

func TestEvalOutputsRejectsNilPlanAndExpressionErrors(t *testing.T) {
	t.Parallel()

	_, err := applyeval.EvalOutputs(evalContextForTest(t, nil), nil)
	require.Error(t, err)

	planned, err := plan.NewWithContextAndLocals(
		"/config",
		nil,
		map[string]plan.OutputSpec{
			"parse_error": {Value: cty.DynamicVal, Expression: `{`},
			"eval_error":  {Value: cty.DynamicVal, Expression: `missing.value`},
			"empty":       {},
		},
		nil,
		nil,
	)
	require.NoError(t, err)
	_, err = applyeval.EvalOutputs(evalContextForTest(t, nil), planned)
	require.Error(t, err)

	planned, err = plan.NewWithContextAndLocals(
		"/config",
		nil,
		map[string]plan.OutputSpec{
			"eval_error": {Value: cty.DynamicVal, Expression: `missing.value`},
		},
		nil,
		nil,
	)
	require.NoError(t, err)
	_, err = applyeval.EvalOutputs(evalContextForTest(t, nil), planned)
	require.Error(t, err)

	planned, err = plan.NewWithContextAndLocals(
		"/config",
		nil,
		map[string]plan.OutputSpec{
			"empty": {},
		},
		nil,
		nil,
	)
	require.NoError(t, err)
	outputs, err := applyeval.EvalOutputs(nil, planned)
	require.NoError(t, err)
	assert.False(t, outputs["empty"].Sensitive)
	assert.True(t, outputs["empty"].Value.Type().Equals(cty.NilType))

	planned, err = plan.NewWithContextAndLocals(
		"/config",
		nil,
		map[string]plan.OutputSpec{
			"deferred": {Value: cty.DynamicVal, Expression: `"value"`},
		},
		nil,
		nil,
	)
	require.NoError(t, err)
	_, err = applyeval.EvalOutputs(nil, planned)
	require.Error(t, err)
}
