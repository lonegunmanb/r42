package applyeval_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/lonegunmanb/r42/internal/applyeval"
	"github.com/lonegunmanb/r42/internal/plan"
	s3spec "github.com/lonegunmanb/r42/internal/s3/spec"
	corespec "github.com/lonegunmanb/r42/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

func expectedBlockWorkspace(runWD, address string) string {
	digest := sha256.Sum256([]byte(address))
	return fmt.Sprintf("%s/blocks/%s", runWD, hex.EncodeToString(digest[:]))
}

func mustPlan(t *testing.T, nodes []plan.NodeSpec, outputs map[string]plan.OutputSpec, contextValues map[string]cty.Value, locals map[string]string) *plan.Plan {
	t.Helper()
	planned, err := plan.NewWithContextAndLocals("/config", nodes, outputs, contextValues, locals)
	require.NoError(t, err)
	return planned
}

func roundTripPlan(t *testing.T, planned *plan.Plan) *plan.Plan {
	t.Helper()
	encoded, err := plan.Marshal(planned)
	require.NoError(t, err)
	restored, err := plan.Unmarshal(encoded)
	require.NoError(t, err)
	return restored
}

func dynamicResearchNodeWithTasks(t *testing.T, address, expression string, savedTasks cty.Value) plan.NodeSpec {
	t.Helper()
	payload := map[string]any{
		"expression": expression,
		"serial":     false,
	}
	if savedTasks != cty.NilVal && !savedTasks.Type().Equals(cty.NilType) {
		typeJSON, err := ctyjson.MarshalType(savedTasks.Type())
		require.NoError(t, err)
		valueJSON, err := ctyjson.Marshal(savedTasks, savedTasks.Type())
		require.NoError(t, err)
		payload["tasks"] = map[string]any{
			"type":  json.RawMessage(typeJSON),
			"value": json.RawMessage(valueJSON),
		}
	}
	return plan.NodeSpec{
		Address: address,
		Kind:    "research",
		Config:  researchSnapshotConfig(t, payload),
	}
}

func savedStaticTask(profile string) cty.Value {
	return cty.ObjectVal(map[string]cty.Value{
		"model":         cty.StringVal("m"),
		"profile":       cty.StringVal(profile),
		"system_prompt": cty.StringVal("saved prompt"),
		"prompt":        cty.StringVal("saved task"),
		"artifact":      cty.EmptyObjectVal,
		"retry":         cty.NullVal(cty.DynamicPseudoType),
		"qc":            cty.NullVal(cty.DynamicPseudoType),
	})
}

func knownString(t *testing.T, value cty.Value) string {
	t.Helper()
	unmarked, _ := value.UnmarkDeep()
	require.True(t, unmarked.IsKnown())
	require.False(t, unmarked.IsNull())
	require.True(t, unmarked.Type().Equals(cty.String))
	return unmarked.AsString()
}

func TestQC001DeferredResearchBindsBlockWorkingDirectoryPerNode(t *testing.T) {
	t.Parallel()

	planned := mustPlan(t, nil, nil, map[string]cty.Value{"local": cty.EmptyObjectVal}, nil)
	evalCtx, err := applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{LogicalRunWD: "/runs/run-1"})
	require.NoError(t, err)

	staticExpression := `{
		model         = "m"
		system_prompt = "${block_wd()}/report.md|${run_wd()}"
		artifact = {
			report = {
				type        = "file"
				path        = "${block_wd()}/report.md"
				description = "report"
			}
		}
		retry = null
		qc    = null
	}`
	staticPlan, err := applyeval.EvalReadyResearch(
		evalCtx,
		deferredResearchNode(t, "research.static.alpha", staticExpression),
		nil,
	)
	require.NoError(t, err)
	staticExpected := expectedBlockWorkspace("/runs/run-1", "research.static.alpha")
	assert.Equal(t, staticExpected+"/report.md|/runs/run-1", staticPlan.Config.SystemPrompt)
	require.Len(t, staticPlan.Config.Artifacts, 1)
	assert.Equal(t, staticExpected+"/report.md", staticPlan.Config.Artifacts[0].Path)

	dynamicExpression := `[{ model = "m", system_prompt = "${block_wd()}/report.md|${run_wd()}", prompt = "p", artifact = {}, retry = null, qc = null }]`
	dynamicPlan, err := applyeval.EvalDynamicResearch(
		evalCtx,
		dynamicResearchNode(t, "research.dynamic.beta", dynamicExpression, false),
		nil,
	)
	require.NoError(t, err)
	require.Len(t, dynamicPlan.Tasks, 1)
	dynamicExpected := expectedBlockWorkspace("/runs/run-1", "research.dynamic.beta")
	assert.Equal(t, dynamicExpected+"/report.md|/runs/run-1", dynamicPlan.Tasks[0].Plan.Config.SystemPrompt)
	assert.NotEqual(t, staticExpected, dynamicExpected)

	_, err = applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "logical run working directory")
}

func TestQC002CompletedDynamicTasksKeepMaterializedAttributesAndOverrideValues(t *testing.T) {
	t.Parallel()

	upstreamExpression := `[
		for index, p in split(",", research.static.upstream.result) : {
			model         = "m"
			profile       = "${p}-${var.suffix}"
			system_prompt = "task-${index}"
			prompt        = "prompt-${index}"
			artifact      = {}
			retry         = null
			qc            = null
		}
	]`
	dynamicNode := dynamicResearchNode(t, "research.dynamic.followup", upstreamExpression, false)
	planned := mustPlan(
		t,
		[]plan.NodeSpec{dynamicNode},
		map[string]plan.OutputSpec{
			"second_profile": {Value: cty.UnknownVal(cty.String), Expression: `research.dynamic.followup.tasks[1].profile`},
			"second_result":  {Value: cty.UnknownVal(cty.String), Expression: `research.dynamic.followup.tasks[1].result`},
		},
		map[string]cty.Value{
			"var": cty.ObjectVal(map[string]cty.Value{"suffix": cty.StringVal("initial")}),
			"research": cty.ObjectVal(map[string]cty.Value{
				"static": cty.ObjectVal(map[string]cty.Value{
					"upstream": cty.ObjectVal(map[string]cty.Value{
						"path":   cty.StringVal("/runs/run-1/blocks/upstream"),
						"result": cty.UnknownVal(cty.String),
					}),
				}),
				"dynamic": cty.ObjectVal(map[string]cty.Value{
					"followup": cty.ObjectVal(map[string]cty.Value{
						"path":  cty.StringVal("/runs/run-1/blocks/followup"),
						"tasks": cty.DynamicVal,
					}),
				}),
			}),
		},
		nil,
	)
	roundtripped := roundTripPlan(t, planned)

	materializeSnapshot := applyeval.RuntimeSnapshot{
		RunID:        "run-1",
		LogicalRunWD: "/runs/run-1",
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.upstream": {
				Address: "research.static.upstream",
				Name:    "upstream",
				Path:    "/runs/run-1/blocks/upstream",
				BlobRef: "blob-upstream",
				Result:  stringPtr("fast,slow"),
			},
		},
		VarOverrides: map[string]applyeval.VarOverride{
			"suffix": {Value: cty.StringVal("secret"), Sensitive: true},
		},
	}
	materializeCtx, err := applyeval.BuildEvalContext(roundtripped, materializeSnapshot)
	require.NoError(t, err)
	materialized, err := applyeval.EvalDynamicResearch(materializeCtx, roundtripped.Nodes()[0], nil)
	require.NoError(t, err)
	require.Len(t, materialized.Tasks, 2)
	assert.Equal(t, "fast-secret", knownString(t, materialized.Tasks[0].TaskValue.GetAttr("profile")))
	assert.Equal(t, "slow-secret", knownString(t, materialized.Tasks[1].TaskValue.GetAttr("profile")))
	assert.True(t, materialized.Tasks[0].TaskValue.ContainsMarked())
	assert.True(t, materialized.Tasks[1].TaskValue.ContainsMarked())

	runtimeTasks := make([]applyeval.ResearchRuntimeResult, len(materialized.Tasks))
	for index, task := range materialized.Tasks {
		runtimeTasks[index] = applyeval.ResearchRuntimeResult{
			Address: task.Address,
			Name:    fmt.Sprintf("task-%d", index),
			Path:    fmt.Sprintf("/runs/run-1/blocks/followup/%d", index),
			BlobRef: fmt.Sprintf("blob-%d", index),
			Result:  stringPtr(fmt.Sprintf("done-%d", index)),
		}
	}
	snapshot := materializeSnapshot
	snapshot.DynamicResearch = map[string]applyeval.DynamicResearchRuntimeResult{
		"research.dynamic.followup": {
			Address: "research.dynamic.followup",
			Name:    "followup",
			Tasks:   runtimeTasks,
		},
	}
	evalCtx, err := applyeval.BuildEvalContext(roundtripped, snapshot)
	require.NoError(t, err)

	tasks := evalCtx.Variables["research"].GetAttr("dynamic").GetAttr("followup").GetAttr("tasks")
	require.Equal(t, 2, tasks.LengthInt())
	first := tasks.Index(cty.NumberIntVal(0))
	second := tasks.Index(cty.NumberIntVal(1))
	assert.Equal(t, "fast-secret", knownString(t, first.GetAttr("profile")))
	assert.Equal(t, "slow-secret", knownString(t, second.GetAttr("profile")))
	assert.Equal(t, "done-0", knownString(t, first.GetAttr("result")))
	assert.Equal(t, "done-1", knownString(t, second.GetAttr("result")))
	assert.True(t, first.ContainsMarked(), "materialized task sensitivity must be retained")
	assert.True(t, second.ContainsMarked(), "materialized task sensitivity must be retained")

	outputs, err := applyeval.EvalOutputs(evalCtx, roundtripped)
	require.NoError(t, err)
	assert.Equal(t, "slow-secret", knownString(t, outputs["second_profile"].Value))
	assert.Equal(t, "done-1", knownString(t, outputs["second_result"].Value))
	assert.True(t, outputs["second_profile"].Sensitive)

	knownNode := dynamicResearchNodeWithTasks(
		t,
		"research.dynamic.known",
		`[{ model = "m", profile = var.suffix, system_prompt = "p", prompt = "q", artifact = {}, retry = null, qc = null }]`,
		cty.TupleVal([]cty.Value{savedStaticTask("stale")}),
	)
	knownPlan := roundTripPlan(t, mustPlan(
		t,
		[]plan.NodeSpec{knownNode},
		nil,
		map[string]cty.Value{
			"var": cty.ObjectVal(map[string]cty.Value{"suffix": cty.StringVal("initial")}),
			"research": cty.ObjectVal(map[string]cty.Value{
				"dynamic": cty.ObjectVal(map[string]cty.Value{
					"known": cty.ObjectVal(map[string]cty.Value{
						"path":  cty.StringVal("/runs/run-1/blocks/known"),
						"tasks": cty.DynamicVal,
					}),
				}),
			}),
		},
		nil,
	))
	knownSnapshot := applyeval.RuntimeSnapshot{
		RunID:        "run-1",
		LogicalRunWD: "/runs/run-1",
		DynamicResearch: map[string]applyeval.DynamicResearchRuntimeResult{
			"research.dynamic.known": {
				Address: "research.dynamic.known",
				Name:    "known",
				Tasks: []applyeval.ResearchRuntimeResult{{
					Address: "research.dynamic.known.tasks[0]",
					Name:    "task-0",
					Path:    "/runs/run-1/blocks/known/0",
					BlobRef: "blob-known",
					Result:  stringPtr("known-result"),
				}},
			},
		},
		VarOverrides: map[string]applyeval.VarOverride{
			"suffix": {Value: cty.StringVal("fresh")},
		},
	}
	knownCtx, err := applyeval.BuildEvalContext(knownPlan, knownSnapshot)
	require.NoError(t, err)
	knownTask := knownCtx.Variables["research"].GetAttr("dynamic").GetAttr("known").GetAttr("tasks").Index(cty.NumberIntVal(0))
	assert.Equal(t, "fresh", knownTask.GetAttr("profile").AsString())
	assert.Equal(t, "known-result", knownTask.GetAttr("result").AsString())
}

func TestQC003PendingUpstreamKeepsResultUnknownAcrossConsumers(t *testing.T) {
	t.Parallel()

	deferredNode := deferredResearchNode(
		t,
		"research.static.dependent",
		`{ model = "m", system_prompt = research.static.upstream.result, artifact = {}, retry = null, qc = null }`,
	)
	planned := mustPlan(
		t,
		[]plan.NodeSpec{deferredNode},
		nil,
		map[string]cty.Value{
			"research": cty.ObjectVal(map[string]cty.Value{
				"static": cty.ObjectVal(map[string]cty.Value{
					"upstream": cty.ObjectVal(map[string]cty.Value{
						"path":   cty.StringVal("/runs/r/blocks/up"),
						"result": cty.UnknownVal(cty.String),
					}),
				}),
			}),
		},
		map[string]string{
			"topic": `"prefix-${research.static.upstream.result}"`,
		},
	)

	provider := s3spec.ProviderConfig{Region: "us-east-1"}
	folderConfig, err := s3spec.EncodeFolderPlan(provider, s3spec.FolderConfig{
		Bucket: "reports",
		Source: "/runs/r/blocks/up",
	})
	require.NoError(t, err)
	s3Node := plan.NodeSpec{Address: "s3_folder.upload", Kind: "s3_folder", Config: folderConfig}

	pendingSnapshot := applyeval.RuntimeSnapshot{
		RunID:        "r",
		LogicalRunWD: "/runs/r",
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.upstream": {
				Address: "research.static.upstream",
				Name:    "upstream",
				Path:    "/runs/r/blocks/up",
			},
		},
	}
	evalCtx, err := applyeval.BuildEvalContext(planned, pendingSnapshot)
	require.NoError(t, err)
	topic := evalCtx.Variables["local"].GetAttr("topic")
	assert.True(t, topic.RawEquals(cty.DynamicVal), "pending upstream must keep dependent local dynamic")
	assert.False(t, topic.IsWhollyKnown())

	_, err = applyeval.EvalReadyResearch(evalCtx, deferredNode, nil)
	require.ErrorIs(t, err, applyeval.ErrUnresolvedUpstream)

	_, err = applyeval.EvalReadyS3Folder(s3Node, pendingSnapshot)
	require.ErrorIs(t, err, applyeval.ErrUnresolvedUpstream)

	completedSnapshot := pendingSnapshot
	completedSnapshot.Research = map[string]applyeval.ResearchRuntimeResult{
		"research.static.upstream": {
			Address: "research.static.upstream",
			Name:    "upstream",
			Path:    "/runs/r/blocks/up",
			BlobRef: "blob-up",
			Result:  stringPtr("done"),
		},
	}
	evalCtx, err = applyeval.BuildEvalContext(planned, completedSnapshot)
	require.NoError(t, err)
	assert.Equal(t, "prefix-done", evalCtx.Variables["local"].GetAttr("topic").AsString())

	resolved, err := applyeval.EvalReadyResearch(evalCtx, deferredNode, nil)
	require.NoError(t, err)
	assert.Equal(t, "done", resolved.Config.SystemPrompt)

	s3Result, err := applyeval.EvalReadyS3Folder(s3Node, completedSnapshot)
	require.NoError(t, err)
	assert.Equal(t, "blob-up", s3Result.UpstreamBlobRef)
}

func TestQC004NullDynamicTasksReturnValidationErrorWithoutPanic(t *testing.T) {
	t.Parallel()

	expression := `research.static.upstream.result == "null" ? null : [{ model = "m", system_prompt = "p", artifact = {}, retry = null, qc = null }]`
	node := dynamicResearchNode(t, "research.dynamic.conditional", expression, false)

	contextValues := map[string]cty.Value{
		"research": cty.ObjectVal(map[string]cty.Value{
			"static": cty.ObjectVal(map[string]cty.Value{
				"upstream": cty.ObjectVal(map[string]cty.Value{
					"path":   cty.StringVal("/runs/r/blocks/up"),
					"result": cty.UnknownVal(cty.String),
				}),
			}),
		}),
	}
	planned := mustPlan(t, nil, nil, contextValues, nil)
	evalCtx, err := applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{LogicalRunWD: "/runs/r"})
	require.NoError(t, err)

	_, err = applyeval.EvalDynamicResearch(evalCtx, node, nil)
	require.ErrorIs(t, err, applyeval.ErrUnresolvedUpstream)

	evalCtx, err = applyeval.BuildEvalContext(planned, applyeval.RuntimeSnapshot{
		LogicalRunWD: "/runs/r",
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.upstream": {
				Address: "research.static.upstream",
				Name:    "upstream",
				Path:    "/runs/r/blocks/up",
				BlobRef: "blob-up",
				Result:  stringPtr("null"),
			},
		},
	})
	require.NoError(t, err)

	var evalErr error
	require.NotPanics(t, func() {
		_, evalErr = applyeval.EvalDynamicResearch(evalCtx, node, nil)
	})
	require.Error(t, evalErr)
	require.NotErrorIs(t, evalErr, applyeval.ErrUnresolvedUpstream)

	nullElementExpression := `[{ model = "m", system_prompt = "p", artifact = {}, retry = null, qc = null }, null]`
	nullElementNode := dynamicResearchNode(t, "research.dynamic.null_element", nullElementExpression, false)
	require.NotPanics(t, func() {
		_, evalErr = applyeval.EvalDynamicResearch(evalCtx, nullElementNode, nil)
	})
	require.Error(t, evalErr)
	require.NotErrorIs(t, evalErr, applyeval.ErrUnresolvedUpstream)

	nullStatic := deferredResearchNode(t, "research.static.null", `null`)
	require.NotPanics(t, func() {
		_, evalErr = applyeval.EvalReadyResearch(evalCtx, nullStatic, nil)
	})
	require.Error(t, evalErr)
}

func TestQC005ForEachInstancesProjectIntoExistingNamespace(t *testing.T) {
	t.Parallel()

	eastNode := plan.NodeSpec{Address: "research.static.job[east]", Kind: "research", Config: cty.EmptyObjectVal}
	westNode := plan.NodeSpec{Address: "research.static.job[west]", Kind: "research", Config: cty.EmptyObjectVal}
	planned := mustPlan(
		t,
		[]plan.NodeSpec{eastNode, westNode},
		map[string]plan.OutputSpec{
			"west": {Value: cty.UnknownVal(cty.String), Expression: `research.static.job["west"].result`},
			"east": {Value: cty.UnknownVal(cty.String), Expression: `research.static.job["east"].result`},
		},
		map[string]cty.Value{
			"research": cty.ObjectVal(map[string]cty.Value{
				"static": cty.ObjectVal(map[string]cty.Value{
					"job": cty.ObjectVal(map[string]cty.Value{
						"east": cty.ObjectVal(map[string]cty.Value{
							"path":   cty.StringVal("/runs/r/blocks/east"),
							"result": cty.UnknownVal(cty.String),
						}),
						"west": cty.ObjectVal(map[string]cty.Value{
							"path":   cty.StringVal("/runs/r/blocks/west"),
							"result": cty.UnknownVal(cty.String),
						}),
					}),
				}),
			}),
		},
		nil,
	)

	westSnapshot := applyeval.RuntimeSnapshot{
		RunID:        "r",
		LogicalRunWD: "/runs/r",
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.job[west]": {
				Address: "research.static.job[west]",
				Name:    "job",
				Path:    "/runs/r/blocks/west",
				BlobRef: "blob-west",
				Result:  stringPtr("west-done"),
			},
		},
	}
	evalCtx, err := applyeval.BuildEvalContext(planned, westSnapshot)
	require.NoError(t, err)
	westValue, diags := evaluateExpression(t, `research.static.job["west"].result`, evalCtx)
	require.False(t, diags.HasErrors(), diags.Error())
	assert.Equal(t, "west-done", westValue.AsString())
	eastValue, diags := evaluateExpression(t, `research.static.job["east"].result`, evalCtx)
	require.False(t, diags.HasErrors(), diags.Error())
	assert.False(t, eastValue.IsWhollyKnown())

	bothSnapshot := westSnapshot
	bothSnapshot.Research = map[string]applyeval.ResearchRuntimeResult{
		"research.static.job[east]": {
			Address: "research.static.job[east]",
			Name:    "job",
			Path:    "/runs/r/blocks/east",
			BlobRef: "blob-east",
			Result:  stringPtr("east-done"),
		},
		"research.static.job[west]": westSnapshot.Research["research.static.job[west]"],
	}
	evalCtx, err = applyeval.BuildEvalContext(planned, bothSnapshot)
	require.NoError(t, err)
	westValue, diags = evaluateExpression(t, `research.static.job["west"].result`, evalCtx)
	require.False(t, diags.HasErrors(), diags.Error())
	assert.Equal(t, "west-done", westValue.AsString())
	eastValue, diags = evaluateExpression(t, `research.static.job["east"].result`, evalCtx)
	require.False(t, diags.HasErrors(), diags.Error())
	assert.Equal(t, "east-done", eastValue.AsString())

	outputs, err := applyeval.EvalOutputs(evalCtx, planned)
	require.NoError(t, err)
	assert.Equal(t, "west-done", outputs["west"].Value.AsString())
	assert.Equal(t, "east-done", outputs["east"].Value.AsString())

	s3Planned := mustPlan(
		t,
		nil,
		map[string]plan.OutputSpec{
			"current": {Value: cty.UnknownVal(cty.Number), Expression: `s3_folder.runs["current"].result.object_count`},
		},
		map[string]cty.Value{
			"s3_folder": cty.ObjectVal(map[string]cty.Value{
				"runs": cty.ObjectVal(map[string]cty.Value{
					"current": cty.ObjectVal(map[string]cty.Value{
						"address": cty.StringVal("s3_folder.runs[current]"),
						"result":  cty.DynamicVal,
					}),
					"other": cty.ObjectVal(map[string]cty.Value{
						"address": cty.StringVal("s3_folder.runs[other]"),
						"result":  cty.DynamicVal,
					}),
				}),
			}),
		},
		nil,
	)
	s3Ctx, err := applyeval.BuildEvalContext(s3Planned, applyeval.RuntimeSnapshot{
		RunID:        "r",
		LogicalRunWD: "/runs/r",
		S3Folders: map[string]applyeval.S3FolderRuntimeResult{
			"s3_folder.runs[current]": {
				Address:     "s3_folder.runs[current]",
				Name:        "runs",
				Bucket:      "reports",
				Prefix:      "base/r",
				ObjectCount: 3,
			},
		},
	})
	require.NoError(t, err)
	current := s3Ctx.Variables["s3_folder"].GetAttr("runs").GetAttr("current").GetAttr("result")
	other := s3Ctx.Variables["s3_folder"].GetAttr("runs").GetAttr("other").GetAttr("result")
	assert.Equal(t, int64(3), func() int64 { value, _ := current.GetAttr("object_count").AsBigFloat().Int64(); return value }())
	assert.False(t, other.IsWhollyKnown())
}

func TestQC006CompletedDeferredStaticResearchPublishesDeclaredArtifactMetadata(t *testing.T) {
	t.Parallel()

	address := "research.static.collect"
	upstreamAddress := "research.static.upstream"
	upstreamNode := plan.NodeSpec{
		Address: upstreamAddress,
		Kind:    "research",
		Config: researchSnapshotConfig(t, map[string]any{
			"model":         "m",
			"system_prompt": "upstream",
		}),
	}
	expression := `{
		model         = "m"
		system_prompt = "collect ${research.static.upstream.result}"
		artifact = {
			bundle = {
				type        = "directory"
				path        = "${block_wd()}/sources"
				description = "Sources"
				required    = true
				non_empty   = true
			}
		}
		retry = null
		qc    = null
	}`
	node := deferredResearchNode(t, address, expression)
	planned := mustPlan(t, []plan.NodeSpec{node, upstreamNode}, nil, map[string]cty.Value{
		"research": cty.ObjectVal(map[string]cty.Value{
			"static": cty.ObjectVal(map[string]cty.Value{
				"collect": cty.ObjectVal(map[string]cty.Value{
					"path":     cty.StringVal(expectedBlockWorkspace("/runs/r", address)),
					"artifact": cty.EmptyObjectVal,
					"result":   cty.UnknownVal(cty.String),
				}),
				"upstream": cty.ObjectVal(map[string]cty.Value{
					"path":   cty.StringVal("/runs/r/blocks/up"),
					"result": cty.UnknownVal(cty.String),
				}),
			}),
		}),
	}, nil)
	roundtripped := roundTripPlan(t, planned)

	workspace := expectedBlockWorkspace("/runs/r", address)
	evalCtx, err := applyeval.BuildEvalContext(roundtripped, applyeval.RuntimeSnapshot{
		RunID:        "r",
		LogicalRunWD: "/runs/r",
		Research: map[string]applyeval.ResearchRuntimeResult{
			upstreamAddress: {
				Address: upstreamAddress,
				Name:    "upstream",
				Path:    "/runs/r/blocks/up",
				BlobRef: "blob-up",
				Result:  stringPtr("sources"),
			},
			address: {
				Address: address,
				Name:    "collect",
				Path:    workspace,
				BlobRef: "blob-collect",
				Result:  stringPtr("collected"),
				Artifacts: map[string]applyeval.ArtifactRuntimeState{
					"bundle": {
						ID:            "artifact-bundle",
						Name:          "bundle",
						RelPath:       "sources",
						BlobRef:       "blob-bundle",
						ContentSHA256: "sha-bundle",
					},
				},
			},
		},
	})
	require.NoError(t, err)

	artifacts := evalCtx.Variables["research"].GetAttr("static").GetAttr("collect").GetAttr("artifact")
	bundle := artifacts.Index(cty.StringVal("bundle"))
	assert.Equal(t, "directory", bundle.GetAttr("type").AsString())
	assert.Equal(t, "Sources", bundle.GetAttr("description").AsString())
	assert.True(t, bundle.GetAttr("required").True())
	assert.True(t, bundle.GetAttr("non_empty").True())
	assert.Equal(t, "artifact-bundle", bundle.GetAttr("id").AsString())
	assert.Equal(t, workspace+"/sources", bundle.GetAttr("path").AsString())
}

func TestQC007S3FolderMatchesRunRelativeSourceAgainstAbsoluteRuntimePath(t *testing.T) {
	t.Parallel()

	provider := s3spec.ProviderConfig{Region: "us-east-1"}
	folder, err := s3spec.EncodeFolderPlan(provider, s3spec.FolderConfig{
		Bucket: "reports",
		Source: "blocks/a",
	})
	require.NoError(t, err)
	node := plan.NodeSpec{Address: "s3_folder.upload", Kind: "s3_folder", Config: folder}

	pending := applyeval.RuntimeSnapshot{
		RunID:        "r",
		LogicalRunWD: "/runs/r",
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.a": {
				Address: "research.static.a",
				Name:    "a",
				Path:    "/runs/r/blocks/a",
			},
		},
	}
	_, err = applyeval.EvalReadyS3Folder(node, pending)
	require.ErrorIs(t, err, applyeval.ErrUnresolvedUpstream)

	completed := pending
	completed.Research = map[string]applyeval.ResearchRuntimeResult{
		"research.static.a": {
			Address: "research.static.a",
			Name:    "a",
			Path:    "/runs/r/blocks/a",
			BlobRef: "blob-a",
		},
	}
	materialized, err := applyeval.EvalReadyS3Folder(node, completed)
	require.NoError(t, err)
	assert.Equal(t, "blob-a", materialized.UpstreamBlobRef)
	assert.Equal(t, "blocks/a", materialized.Source)

	unrelated, err := s3spec.EncodeFolderPlan(provider, s3spec.FolderConfig{
		Bucket: "reports",
		Source: "blocks/other",
	})
	require.NoError(t, err)
	unrelatedNode := plan.NodeSpec{Address: "s3_folder.other", Kind: "s3_folder", Config: unrelated}
	unrelatedResult, err := applyeval.EvalReadyS3Folder(unrelatedNode, completed)
	require.NoError(t, err)
	assert.Empty(t, unrelatedResult.UpstreamBlobRef)
}

func TestQC009SavedPlanRoundTripPreservesContextAndSensitivePaths(t *testing.T) {
	t.Parallel()

	planned := mustPlan(
		t,
		nil,
		map[string]plan.OutputSpec{
			"marked": {Value: cty.DynamicVal, Expression: "local.marked"},
			"plain":  {Value: cty.DynamicVal, Expression: "local.plain"},
		},
		map[string]cty.Value{
			"var": cty.ObjectVal(map[string]cty.Value{
				"marked": corespec.MarkSensitive(cty.StringVal("planned-secret")),
				"plain":  cty.StringVal("planned-public"),
			}),
			"local": cty.EmptyObjectVal,
		},
		map[string]string{
			"marked": "var.marked",
			"plain":  "var.plain",
		},
	)
	restored := roundTripPlan(t, planned)
	restoredVars := restored.Context()["var"]
	assert.True(t, restoredVars.GetAttr("marked").ContainsMarked())
	assert.False(t, restoredVars.GetAttr("plain").ContainsMarked())

	evalCtx, err := applyeval.BuildEvalContext(restored, applyeval.RuntimeSnapshot{LogicalRunWD: "/runs/r"})
	require.NoError(t, err)
	outputs, err := applyeval.EvalOutputs(evalCtx, restored)
	require.NoError(t, err)
	assert.True(t, outputs["marked"].Sensitive)
	assert.True(t, outputs["marked"].Value.ContainsMarked())
	assert.Equal(t, "planned-secret", knownString(t, outputs["marked"].Value))
	assert.False(t, outputs["plain"].Sensitive)
	assert.Equal(t, "planned-public", outputs["plain"].Value.AsString())
}

func TestQC010UnresolvedLocalPreservesSensitivityMarks(t *testing.T) {
	t.Parallel()

	planned := mustPlan(
		t,
		nil,
		map[string]plan.OutputSpec{
			"payload": {Value: cty.DynamicVal, Expression: "local.payload"},
			"secret":  {Value: cty.DynamicVal, Expression: "local.secret_local"},
		},
		map[string]cty.Value{
			"var": cty.ObjectVal(map[string]cty.Value{"secret": cty.StringVal("plain")}),
			"research": cty.ObjectVal(map[string]cty.Value{
				"static": cty.ObjectVal(map[string]cty.Value{
					"a": cty.ObjectVal(map[string]cty.Value{
						"path":   cty.StringVal("/runs/r/blocks/a"),
						"result": cty.UnknownVal(cty.String),
					}),
				}),
			}),
		},
		map[string]string{
			"secret_local": `"${var.secret}-local"`,
			"payload":      `{ secret = local.secret_local, topic = research.static.a.result }`,
		},
	)

	pendingSnapshot := applyeval.RuntimeSnapshot{
		RunID:        "r",
		LogicalRunWD: "/runs/r",
		Research: map[string]applyeval.ResearchRuntimeResult{
			"research.static.a": {
				Address: "research.static.a",
				Name:    "a",
				Path:    "/runs/r/blocks/a",
			},
		},
		VarOverrides: map[string]applyeval.VarOverride{
			"secret": {Value: cty.StringVal("shh"), Sensitive: true},
		},
	}
	evalCtx, err := applyeval.BuildEvalContext(planned, pendingSnapshot)
	require.NoError(t, err)
	payloadLocal := evalCtx.Variables["local"].GetAttr("payload")
	assert.False(t, payloadLocal.IsWhollyKnown())
	assert.True(t, payloadLocal.ContainsMarked(), "collapsed local must retain sensitivity marks")
	assert.True(t, evalCtx.Variables["local"].GetAttr("secret_local").ContainsMarked())

	outputs, err := applyeval.EvalOutputs(evalCtx, planned)
	require.NoError(t, err)
	assert.True(t, outputs["payload"].Sensitive)
	assert.True(t, outputs["payload"].Value.ContainsMarked())

	completedSnapshot := pendingSnapshot
	completedSnapshot.Research = map[string]applyeval.ResearchRuntimeResult{
		"research.static.a": {
			Address: "research.static.a",
			Name:    "a",
			Path:    "/runs/r/blocks/a",
			BlobRef: "blob-a",
			Result:  stringPtr("done"),
		},
	}
	evalCtx, err = applyeval.BuildEvalContext(planned, completedSnapshot)
	require.NoError(t, err)
	outputs, err = applyeval.EvalOutputs(evalCtx, planned)
	require.NoError(t, err)
	assert.True(t, outputs["payload"].Sensitive)
	assert.True(t, outputs["payload"].Value.ContainsMarked())
	assert.True(t, outputs["payload"].Value.GetAttr("secret").ContainsMarked())
	assert.Equal(t, "done", outputs["payload"].Value.GetAttr("topic").AsString())
	assert.Equal(t, "shh-local", knownString(t, outputs["secret"].Value))
	assert.True(t, outputs["secret"].Sensitive)
}
