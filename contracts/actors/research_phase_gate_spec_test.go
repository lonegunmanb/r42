package actors_test

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/contracts/actors"
	"github.com/lonegunmanb/r42/internal/phasegate/gen"
)

func TestResearchPhaseGateSpec_ActionsWired(t *testing.T) {
	t.Parallel()

	type directive struct {
		req  string
		resp string
	}
	file, err := parser.ParseFile(token.NewFileSet(), "research_phase_gate_spec.go", nil, parser.ParseComments)
	require.NoError(t, err)
	directives := map[string]directive{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Doc == nil {
			continue
		}
		for _, comment := range fn.Doc.List {
			if !strings.HasPrefix(comment.Text, "//sofa:rpc ") {
				continue
			}
			current := directive{}
			method := ""
			for field := range strings.FieldsSeq(strings.TrimPrefix(comment.Text, "//sofa:rpc ")) {
				key, value, found := strings.Cut(field, "=")
				require.Truef(t, found, "malformed sofa:rpc directive field %q", field)
				switch key {
				case "method":
					method = value
				case "req":
					current.req = value
				case "resp":
					current.resp = value
				}
			}
			require.NotEmpty(t, method, "sofa:rpc directive missing method: %s", comment.Text)
			require.NotEmpty(t, current.req, "sofa:rpc directive %s missing req", method)
			require.NotEmpty(t, current.resp, "sofa:rpc directive %s missing resp", method)
			_, duplicate := directives[method]
			require.Falsef(t, duplicate, "duplicate sofa:rpc directive for %s", method)
			directives[method] = current
		}
	}
	require.NotEmpty(t, directives)

	actorType := reflect.TypeFor[*phasegate.ResearchPhaseGateActor]()
	contextType := reflect.TypeFor[context.Context]()
	errorType := reflect.TypeFor[error]()
	wired := map[string]bool{}
	for index := 0; index < actorType.NumMethod(); index++ {
		method := actorType.Method(index)
		if method.Type.NumIn() != 3 || method.Type.In(1) != contextType ||
			method.Type.NumOut() != 2 || method.Type.Out(1) != errorType {
			continue
		}
		wired[method.Name] = true
		expected, ok := directives[method.Name]
		require.Truef(t, ok, "generated actor action %s has no sofa:rpc directive", method.Name)
		assert.Equal(t, expected.req, method.Type.In(2).Name(), "action %s request type", method.Name)
		assert.Equal(t, expected.resp, method.Type.Out(0).Name(), "action %s response type", method.Name)
	}
	for method := range directives {
		assert.Truef(t, wired[method], "sofa:rpc action %s is not wired on the generated actor", method)
	}
}

func TestResearchPhaseGateSpec_DecisionEpochProgressInvariant(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		ctrl actors.ResearchPhaseGateCtrl
		want bool
	}{
		{
			name: "initial epoch has no resume witness",
			ctrl: actors.ResearchPhaseGateCtrl{},
			want: true,
		},
		{
			name: "second decision resumed after prior epoch",
			ctrl: actors.ResearchPhaseGateCtrl{DecisionEpoch: 2, ProofResumedEpoch: 1},
			want: true,
		},
		{
			name: "stale previous epoch accepted for next decision rejected",
			ctrl: actors.ResearchPhaseGateCtrl{DecisionEpoch: 2, ProofResumedEpoch: 0},
			want: false,
		},
		{
			name: "saturated epoch reuse rejected",
			ctrl: actors.ResearchPhaseGateCtrl{DecisionEpoch: 2, ProofResumedEpoch: 2},
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, actors.Inv_DecisionEpochProgress(&tc.ctrl))
		})
	}
}

func TestResearchPhaseGateSpec_Invariants(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		check func(*actors.ResearchPhaseGateCtrl) bool
		ctrl  actors.ResearchPhaseGateCtrl
		want  bool
	}{
		{
			name:  "checkpoint pending allowed in collection",
			check: actors.Inv_CheckpointPendingOnlyInCollection,
			ctrl:  actors.ResearchPhaseGateCtrl{Phase: "COLLECTION", CheckpointPending: true},
			want:  true,
		},
		{
			name:  "checkpoint pending rejected in research",
			check: actors.Inv_CheckpointPendingOnlyInCollection,
			ctrl:  actors.ResearchPhaseGateCtrl{Phase: "RESEARCH", CheckpointPending: true},
			want:  false,
		},
		{
			name:  "collection budget at limit",
			check: actors.Inv_CollectionBudgetRespected,
			ctrl:  actors.ResearchPhaseGateCtrl{PhaseMode: "FULL", CollectionRounds: 2, ProofCollectionHorizon: 2},
			want:  true,
		},
		{
			name:  "collection budget overflow rejected",
			check: actors.Inv_CollectionBudgetRespected,
			ctrl:  actors.ResearchPhaseGateCtrl{PhaseMode: "FULL", CollectionRounds: 3, ProofCollectionHorizon: 2},
			want:  false,
		},
		{
			name:  "research only consumes no collection rounds",
			check: actors.Inv_CollectionBudgetRespected,
			ctrl:  actors.ResearchPhaseGateCtrl{PhaseMode: "RESEARCH_ONLY", CollectionRounds: 1},
			want:  false,
		},
		{
			name:  "final qc budget at limit",
			check: actors.Inv_FinalQCBudgetRespected,
			ctrl:  actors.ResearchPhaseGateCtrl{FinalQCEnabled: true, FinalQCRounds: 2, ProofFinalQCHorizon: 2},
			want:  true,
		},
		{
			name:  "final qc budget overflow rejected",
			check: actors.Inv_FinalQCBudgetRespected,
			ctrl:  actors.ResearchPhaseGateCtrl{FinalQCEnabled: true, FinalQCRounds: 3, ProofFinalQCHorizon: 2},
			want:  false,
		},
		{
			name:  "disabled final qc consumes no rounds",
			check: actors.Inv_FinalQCBudgetRespected,
			ctrl:  actors.ResearchPhaseGateCtrl{FinalQCEnabled: false, FinalQCRounds: 1},
			want:  false,
		},
		{
			name:  "clean terminal witness holds",
			check: actors.Inv_TerminalImmutable,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:              "COMPLETE",
				TerminalPhase:      "COMPLETE",
				TerminalReason:     "NONE",
				SuspendedFromPhase: "NONE",
				PausedNextPhase:    "NONE",
			},
			want: true,
		},
		{
			name:  "collection proof budget retry below horizon holds",
			check: actors.Inv_CollectionProofBudget,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:                  "COLLECTION",
				CollectionRounds:       1,
				ProofCollectionHorizon: 2,
			},
			want: true,
		},
		{
			name:  "collection proof budget retry at horizon rejected",
			check: actors.Inv_CollectionProofBudget,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:                  "COLLECTION",
				CollectionRounds:       2,
				ProofCollectionHorizon: 2,
			},
			want: false,
		},
		{
			name:  "collection exhaustion at proof horizon preserves gaps",
			check: actors.Inv_CollectionProofBudget,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:                    "RESEARCH",
				CollectionRounds:         2,
				ProofCollectionHorizon:   2,
				UnresolvedCollectionGaps: true,
			},
			want: true,
		},
		{
			name:  "premature collection exhaustion rejected",
			check: actors.Inv_CollectionProofBudget,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:                    "RESEARCH",
				CollectionRounds:         1,
				ProofCollectionHorizon:   2,
				UnresolvedCollectionGaps: true,
			},
			want: false,
		},
		{
			name:  "final qc proof budget retry below horizon holds",
			check: actors.Inv_FinalQCProofBudget,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:               "RESEARCH",
				FinalQCRounds:       1,
				ProofFinalQCHorizon: 2,
			},
			want: true,
		},
		{
			name:  "final qc proof budget retry at horizon rejected",
			check: actors.Inv_FinalQCProofBudget,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:               "RESEARCH",
				FinalQCRounds:       2,
				ProofFinalQCHorizon: 2,
			},
			want: false,
		},
		{
			name:  "final qc exhaustion at proof horizon holds",
			check: actors.Inv_FinalQCProofBudget,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:               "FAILED",
				FinalQCRounds:       2,
				ProofFinalQCHorizon: 2,
				TerminalReason:      "FINAL_QC_BUDGET_EXHAUSTED",
			},
			want: true,
		},
		{
			name:  "premature final qc exhaustion rejected",
			check: actors.Inv_FinalQCProofBudget,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:               "FAILED",
				FinalQCRounds:       1,
				ProofFinalQCHorizon: 2,
				TerminalReason:      "FINAL_QC_BUDGET_EXHAUSTED",
			},
			want: false,
		},
		{
			name:  "batch boundary locks at proof batch horizon",
			check: actors.Inv_BatchCheckpointAtProofBoundary,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:             "COLLECTION",
				ProofBatchHorizon: 2,
				UnreviewedCount:   2,
				CheckpointPending: true,
			},
			want: true,
		},
		{
			name:  "second registration unlocked rejected",
			check: actors.Inv_BatchCheckpointAtProofBoundary,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:             "COLLECTION",
				ProofBatchHorizon: 2,
				UnreviewedCount:   2,
				CheckpointPending: false,
			},
			want: false,
		},
		{
			name:  "waiting decision below proof epoch horizon holds",
			check: actors.Inv_WaitingDecisionBelowProofHorizon,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:                "WAITING_DECISION",
				DecisionEpoch:        1,
				ProofDecisionHorizon: 2,
			},
			want: true,
		},
		{
			name:  "waiting decision at saturated epoch rejected",
			check: actors.Inv_WaitingDecisionBelowProofHorizon,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:                "WAITING_DECISION",
				DecisionEpoch:        2,
				ProofDecisionHorizon: 2,
			},
			want: false,
		},
		{
			name:  "live collection transients cleared while waiting",
			check: actors.Inv_CollectionTransientsOnlyInCollection,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:              "WAITING_DECISION",
				SuspendedFromPhase: "COLLECTION",
			},
			want: true,
		},
		{
			name:  "live collection transients leak rejected",
			check: actors.Inv_CollectionTransientsOnlyInCollection,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:           "WAITING_DECISION",
				UnreviewedCount: 1,
			},
			want: false,
		},
		{
			name:  "terminal reason hygiene complete holds",
			check: actors.Inv_TerminalReasonHygiene,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:          "COMPLETE",
				TerminalPhase:  "COMPLETE",
				TerminalReason: "NONE",
			},
			want: true,
		},
		{
			name:  "terminal reason hygiene failed exhausted holds",
			check: actors.Inv_TerminalReasonHygiene,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:          "FAILED",
				TerminalPhase:  "FAILED",
				TerminalReason: "FINAL_QC_BUDGET_EXHAUSTED",
			},
			want: true,
		},
		{
			name:  "terminal reason hygiene mismatch rejected",
			check: actors.Inv_TerminalReasonHygiene,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:          "COMPLETE",
				TerminalPhase:  "COMPLETE",
				TerminalReason: "CANCELLED",
			},
			want: false,
		},
		{
			name:  "terminal phase mismatch rejected",
			check: actors.Inv_TerminalImmutable,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:              "RESEARCH",
				TerminalPhase:      "COMPLETE",
				SuspendedFromPhase: "NONE",
				PausedNextPhase:    "NONE",
			},
			want: false,
		},
		{
			name:  "terminal pause pending rejected",
			check: actors.Inv_TerminalImmutable,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:              "COMPLETE",
				TerminalPhase:      "COMPLETE",
				PausePending:       true,
				SuspendedFromPhase: "NONE",
				PausedNextPhase:    "NONE",
			},
			want: false,
		},
		{
			name:  "triage requires enabled final qc round",
			check: actors.Inv_TriageOnlyFromFinalQC,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:               "REVISE_TRIAGE",
				ReviseTriageEnabled: true,
				FinalQCEnabled:      true,
				FinalQCRounds:       1,
			},
			want: true,
		},
		{
			name:  "triage without revise triage enabled rejected",
			check: actors.Inv_TriageOnlyFromFinalQC,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:          "REVISE_TRIAGE",
				FinalQCEnabled: true,
				FinalQCRounds:  1,
			},
			want: false,
		},
		{
			name:  "waiting decision with suspension witness holds",
			check: actors.Inv_SuspensionHygiene,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:              "WAITING_DECISION",
				SuspendedFromPhase: "COLLECTION",
				PausedNextPhase:    "NONE",
			},
			want: true,
		},
		{
			name:  "waiting decision without suspension witness rejected",
			check: actors.Inv_SuspensionHygiene,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:              "WAITING_DECISION",
				SuspendedFromPhase: "NONE",
			},
			want: false,
		},
		{
			name:  "paused with next phase holds",
			check: actors.Inv_SuspensionHygiene,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:              "PAUSED",
				PausedNextPhase:    "RESEARCH",
				SuspendedFromPhase: "NONE",
			},
			want: true,
		},
		{
			name:  "paused without next phase rejected",
			check: actors.Inv_SuspensionHygiene,
			ctrl: actors.ResearchPhaseGateCtrl{
				Phase:              "PAUSED",
				PausedNextPhase:    "NONE",
				SuspendedFromPhase: "NONE",
			},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.check(&tc.ctrl))
		})
	}
}
