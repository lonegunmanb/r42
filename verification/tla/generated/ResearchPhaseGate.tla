---- MODULE ResearchPhaseGate ----
EXTENDS Naturals, Sequences, FiniteSets

PhaseModes == {"FULL", "COLLECTION_ONLY", "RESEARCH_ONLY"}
Verdicts == {"sufficient", "needs_more", "pass", "revise", "ALL_DOWNGRADED", "HAS_BLOCKER", "TRIAGE_FAIL_OPEN"}

MaxOutbox == 3
MaxCollectionRounds == 2
MaxDecisionEpoch == 2
MaxFinalQCRounds == 2
MaxProofBatchHorizon == 2
MaxProofCollectionHorizon == 2
MaxProofDecisionHorizon == 2
MaxProofFinalQCHorizon == 2
MaxProofResumedEpoch == 2
MaxSuspendedUnreviewedCount == 2
MaxUnreviewedCount == 2

ClampMaxCollectionRounds(v) == IF v <= MaxCollectionRounds THEN v ELSE MaxCollectionRounds
ClampMaxDecisionEpoch(v) == IF v <= MaxDecisionEpoch THEN v ELSE MaxDecisionEpoch
ClampMaxFinalQCRounds(v) == IF v <= MaxFinalQCRounds THEN v ELSE MaxFinalQCRounds
ClampMaxProofBatchHorizon(v) == IF v <= MaxProofBatchHorizon THEN v ELSE MaxProofBatchHorizon
ClampMaxProofCollectionHorizon(v) == IF v <= MaxProofCollectionHorizon THEN v ELSE MaxProofCollectionHorizon
ClampMaxProofDecisionHorizon(v) == IF v <= MaxProofDecisionHorizon THEN v ELSE MaxProofDecisionHorizon
ClampMaxProofFinalQCHorizon(v) == IF v <= MaxProofFinalQCHorizon THEN v ELSE MaxProofFinalQCHorizon
ClampMaxProofResumedEpoch(v) == IF v <= MaxProofResumedEpoch THEN v ELSE MaxProofResumedEpoch
ClampMaxSuspendedUnreviewedCount(v) == IF v <= MaxSuspendedUnreviewedCount THEN v ELSE MaxSuspendedUnreviewedCount
ClampMaxUnreviewedCount(v) == IF v <= MaxUnreviewedCount THEN v ELSE MaxUnreviewedCount

MessageSet == {}

ReminderSet == [name : {}, epoch : 0..MaxDecisionEpoch]

VARIABLES state, outbox, network, reminders, probes

vars == <<state, outbox, network, reminders, probes>>

StateSet == [phase : {"IDLE", "COLLECTION", "COLLECTION_QC", "RESEARCH", "FINAL_QC", "REVISE_TRIAGE", "WAITING_DECISION", "PAUSED", "COMPLETE", "FAILED"}, phase_mode : {"FULL", "COLLECTION_ONLY", "RESEARCH_ONLY"}, terminal_phase : {"NONE", "COMPLETE", "FAILED"}, terminal_reason : {"NONE", "FINAL_QC_BUDGET_EXHAUSTED", "CANCELLED"}, final_qc_enabled : BOOLEAN, revise_triage_enabled : BOOLEAN, checkpoint_pending : BOOLEAN, pause_pending : BOOLEAN, suspended_from_phase : {"NONE", "COLLECTION", "RESEARCH"}, paused_next_phase : {"NONE", "COLLECTION", "COLLECTION_QC", "RESEARCH", "FINAL_QC"}, collection_rounds : 0..MaxCollectionRounds, final_qc_rounds : 0..MaxFinalQCRounds, unreviewed_count : 0..MaxUnreviewedCount, suspended_unreviewed_count : 0..MaxSuspendedUnreviewedCount, suspended_checkpoint_pending : BOOLEAN, decision_epoch : 0..MaxDecisionEpoch, unresolved_collection_gaps : BOOLEAN, proof_collection_horizon : 0..MaxProofCollectionHorizon, proof_final_qc_horizon : 0..MaxProofFinalQCHorizon, proof_batch_horizon : 0..MaxProofBatchHorizon, proof_decision_horizon : 0..MaxProofDecisionHorizon, proof_resumed_epoch : 0..MaxProofResumedEpoch]

TypeOK ==
  /\ state \in StateSet
  /\ outbox \in Seq(MessageSet)
  /\ network \subseteq MessageSet
  /\ reminders \subseteq ReminderSet
  /\ probes = {}

Init ==
  /\ state = [phase |-> "IDLE", phase_mode |-> "FULL", terminal_phase |-> "NONE", terminal_reason |-> "NONE", final_qc_enabled |-> FALSE, revise_triage_enabled |-> FALSE, checkpoint_pending |-> FALSE, pause_pending |-> FALSE, suspended_from_phase |-> "NONE", paused_next_phase |-> "NONE", collection_rounds |-> 0, final_qc_rounds |-> 0, unreviewed_count |-> 0, suspended_unreviewed_count |-> 0, suspended_checkpoint_pending |-> FALSE, decision_epoch |-> 0, unresolved_collection_gaps |-> FALSE, proof_collection_horizon |-> 0, proof_final_qc_horizon |-> 0, proof_batch_horizon |-> 0, proof_decision_horizon |-> 0, proof_resumed_epoch |-> 0]
  /\ outbox = <<>>
  /\ network = {}
  /\ reminders = {}
  /\ probes = {}

CanonicalizeState(raw, nextProbes, nextReminders) ==
  raw

Start ==
  \/ \E req_phase_mode \in PhaseModes :
     \E req_final_qc_enabled \in BOOLEAN :
     \E req_revise_triage_enabled \in BOOLEAN :
     /\ ((state.phase = "IDLE") /\ (state.terminal_phase = "NONE"))
     /\ (req_phase_mode = "FULL")
     /\ state' = CanonicalizeState([state EXCEPT !.final_qc_enabled = req_final_qc_enabled, !.phase = "COLLECTION", !.phase_mode = req_phase_mode, !.proof_batch_horizon = ClampMaxProofBatchHorizon(2147483647), !.proof_collection_horizon = ClampMaxProofCollectionHorizon(2147483647), !.proof_decision_horizon = ClampMaxProofDecisionHorizon(2147483647), !.proof_final_qc_horizon = ClampMaxProofFinalQCHorizon(2147483647), !.revise_triage_enabled = req_revise_triage_enabled], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_phase_mode \in PhaseModes :
     \E req_final_qc_enabled \in BOOLEAN :
     \E req_revise_triage_enabled \in BOOLEAN :
     /\ ((state.phase = "IDLE") /\ (state.terminal_phase = "NONE"))
     /\ (req_phase_mode = "COLLECTION_ONLY")
     /\ state' = CanonicalizeState([state EXCEPT !.final_qc_enabled = req_final_qc_enabled, !.phase = "COLLECTION", !.phase_mode = req_phase_mode, !.proof_batch_horizon = ClampMaxProofBatchHorizon(2147483647), !.proof_collection_horizon = ClampMaxProofCollectionHorizon(2147483647), !.proof_decision_horizon = ClampMaxProofDecisionHorizon(2147483647), !.proof_final_qc_horizon = ClampMaxProofFinalQCHorizon(2147483647), !.revise_triage_enabled = req_revise_triage_enabled], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_phase_mode \in PhaseModes :
     \E req_final_qc_enabled \in BOOLEAN :
     \E req_revise_triage_enabled \in BOOLEAN :
     /\ ((state.phase = "IDLE") /\ (state.terminal_phase = "NONE"))
     /\ (req_phase_mode = "RESEARCH_ONLY")
     /\ state' = CanonicalizeState([state EXCEPT !.final_qc_enabled = req_final_qc_enabled, !.phase = "RESEARCH", !.phase_mode = req_phase_mode, !.proof_batch_horizon = ClampMaxProofBatchHorizon(2147483647), !.proof_collection_horizon = ClampMaxProofCollectionHorizon(2147483647), !.proof_decision_horizon = ClampMaxProofDecisionHorizon(2147483647), !.proof_final_qc_horizon = ClampMaxProofFinalQCHorizon(2147483647), !.revise_triage_enabled = req_revise_triage_enabled], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_phase_mode \in PhaseModes :
     \E req_final_qc_enabled \in BOOLEAN :
     \E req_revise_triage_enabled \in BOOLEAN :
     /\ ((state.phase = "IDLE") /\ (state.terminal_phase = "NONE"))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

RegisterEvidence ==
  \/ /\ ((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending))
     /\ (((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending)) /\ (((((state.unreviewed_count + 1) < state.proof_batch_horizon)) \/ (state.proof_batch_horizon > 2))))
     /\ state' = CanonicalizeState([state EXCEPT !.unreviewed_count = ClampMaxUnreviewedCount((state.unreviewed_count + 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending))
     /\ (((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending)) /\ (((((state.unreviewed_count + 1) >= state.proof_batch_horizon)) \/ (state.proof_batch_horizon > 2))))
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = TRUE, !.unreviewed_count = ClampMaxUnreviewedCount((state.unreviewed_count + 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

AcceptCollectionCheckpoint ==
  \/ /\ ((state.phase = "COLLECTION") /\ state.checkpoint_pending)
     /\ ((state.phase = "COLLECTION") /\ state.checkpoint_pending)
     /\ state.pause_pending
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.pause_pending = FALSE, !.paused_next_phase = "COLLECTION", !.phase = "PAUSED", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((state.phase = "COLLECTION") /\ state.checkpoint_pending)
     /\ ((state.phase = "COLLECTION") /\ state.checkpoint_pending)
     /\ ~(state.pause_pending)
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((state.phase = "COLLECTION") /\ state.checkpoint_pending)
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

CompleteCollection ==
  \/ /\ ((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending))
     /\ ((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending))
     /\ state.pause_pending
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.pause_pending = FALSE, !.paused_next_phase = "COLLECTION_QC", !.phase = "PAUSED", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending))
     /\ ((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending))
     /\ ~(state.pause_pending)
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.phase = "COLLECTION_QC", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((state.phase = "COLLECTION") /\ ~(state.checkpoint_pending))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

SubmitCollectionQC ==
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ (((req_verdict = "sufficient") /\ (state.phase_mode = "FULL")) /\ (((((state.collection_rounds + 1) <= state.proof_collection_horizon)) \/ (state.proof_collection_horizon > 2))))
     /\ state.pause_pending
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.collection_rounds = ClampMaxCollectionRounds((state.collection_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = "RESEARCH", !.phase = "PAUSED", !.unresolved_collection_gaps = FALSE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ (((req_verdict = "sufficient") /\ (state.phase_mode = "FULL")) /\ (((((state.collection_rounds + 1) <= state.proof_collection_horizon)) \/ (state.proof_collection_horizon > 2))))
     /\ ~(state.pause_pending)
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.collection_rounds = ClampMaxCollectionRounds((state.collection_rounds + 1)), !.phase = "RESEARCH", !.unresolved_collection_gaps = FALSE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ (((req_verdict = "sufficient") /\ (state.phase_mode = "COLLECTION_ONLY")) /\ (((((state.collection_rounds + 1) <= state.proof_collection_horizon)) \/ (state.proof_collection_horizon > 2))))
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.collection_rounds = ClampMaxCollectionRounds((state.collection_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = "COMPLETE", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = "COMPLETE", !.terminal_reason = "NONE", !.unresolved_collection_gaps = FALSE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ ((req_verdict = "needs_more") /\ (((((state.collection_rounds + 1) < state.proof_collection_horizon)) \/ (state.proof_collection_horizon > 2))))
     /\ state.pause_pending
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.collection_rounds = ClampMaxCollectionRounds((state.collection_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = "COLLECTION", !.phase = "PAUSED", !.unresolved_collection_gaps = FALSE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ ((req_verdict = "needs_more") /\ (((((state.collection_rounds + 1) < state.proof_collection_horizon)) \/ (state.proof_collection_horizon > 2))))
     /\ ~(state.pause_pending)
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.collection_rounds = ClampMaxCollectionRounds((state.collection_rounds + 1)), !.phase = "COLLECTION", !.unresolved_collection_gaps = FALSE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ (((req_verdict = "needs_more") /\ (state.phase_mode = "FULL")) /\ (((((state.collection_rounds + 1) >= state.proof_collection_horizon)) \/ (state.proof_collection_horizon > 2))))
     /\ state.pause_pending
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.collection_rounds = ClampMaxCollectionRounds((state.collection_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = "RESEARCH", !.phase = "PAUSED", !.unresolved_collection_gaps = TRUE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ (((req_verdict = "needs_more") /\ (state.phase_mode = "FULL")) /\ (((((state.collection_rounds + 1) >= state.proof_collection_horizon)) \/ (state.proof_collection_horizon > 2))))
     /\ ~(state.pause_pending)
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.collection_rounds = ClampMaxCollectionRounds((state.collection_rounds + 1)), !.phase = "RESEARCH", !.unresolved_collection_gaps = TRUE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ (((req_verdict = "needs_more") /\ (state.phase_mode = "COLLECTION_ONLY")) /\ (((((state.collection_rounds + 1) >= state.proof_collection_horizon)) \/ (state.proof_collection_horizon > 2))))
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.collection_rounds = ClampMaxCollectionRounds((state.collection_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = "COMPLETE", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = "COMPLETE", !.terminal_reason = "NONE", !.unresolved_collection_gaps = TRUE, !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ ((state.phase = "COLLECTION_QC") /\ (state.phase_mode # "RESEARCH_ONLY"))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

CompleteResearch ==
  \/ /\ (state.phase = "RESEARCH")
     /\ state.final_qc_enabled
     /\ state.pause_pending
     /\ state' = CanonicalizeState([state EXCEPT !.pause_pending = FALSE, !.paused_next_phase = "FINAL_QC", !.phase = "PAUSED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.phase = "RESEARCH")
     /\ state.final_qc_enabled
     /\ ~(state.pause_pending)
     /\ state' = CanonicalizeState([state EXCEPT !.phase = "FINAL_QC"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.phase = "RESEARCH")
     /\ ~(state.final_qc_enabled)
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = "COMPLETE", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = "COMPLETE", !.terminal_reason = "NONE", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.phase = "RESEARCH")
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

SubmitFinalQC ==
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "FINAL_QC") /\ state.final_qc_enabled) /\ ((((state.final_qc_rounds < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ (req_verdict = "pass")
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.final_qc_rounds = ClampMaxFinalQCRounds((state.final_qc_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = "COMPLETE", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = "COMPLETE", !.terminal_reason = "NONE", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "FINAL_QC") /\ state.final_qc_enabled) /\ ((((state.final_qc_rounds < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ ((req_verdict = "revise") /\ state.revise_triage_enabled)
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.final_qc_rounds = ClampMaxFinalQCRounds((state.final_qc_rounds + 1)), !.phase = "REVISE_TRIAGE", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "FINAL_QC") /\ state.final_qc_enabled) /\ ((((state.final_qc_rounds < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ (((req_verdict = "revise") /\ ~(state.revise_triage_enabled)) /\ (((((state.final_qc_rounds + 1) < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ state.pause_pending
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.final_qc_rounds = ClampMaxFinalQCRounds((state.final_qc_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = "RESEARCH", !.phase = "PAUSED", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "FINAL_QC") /\ state.final_qc_enabled) /\ ((((state.final_qc_rounds < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ (((req_verdict = "revise") /\ ~(state.revise_triage_enabled)) /\ (((((state.final_qc_rounds + 1) < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ ~(state.pause_pending)
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.final_qc_rounds = ClampMaxFinalQCRounds((state.final_qc_rounds + 1)), !.phase = "RESEARCH", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "FINAL_QC") /\ state.final_qc_enabled) /\ ((((state.final_qc_rounds < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ (((req_verdict = "revise") /\ ~(state.revise_triage_enabled)) /\ (((((state.final_qc_rounds + 1) >= state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.final_qc_rounds = ClampMaxFinalQCRounds((state.final_qc_rounds + 1)), !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = "FAILED", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = "FAILED", !.terminal_reason = "FINAL_QC_BUDGET_EXHAUSTED", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "FINAL_QC") /\ state.final_qc_enabled) /\ ((((state.final_qc_rounds < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

SubmitTriage ==
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "REVISE_TRIAGE") /\ state.revise_triage_enabled) /\ state.final_qc_enabled)
     /\ (req_verdict = "ALL_DOWNGRADED")
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = "COMPLETE", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = "COMPLETE", !.terminal_reason = "NONE", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "REVISE_TRIAGE") /\ state.revise_triage_enabled) /\ state.final_qc_enabled)
     /\ ((((req_verdict = "HAS_BLOCKER") \/ (req_verdict = "TRIAGE_FAIL_OPEN"))) /\ ((((state.final_qc_rounds < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ state.pause_pending
     /\ state' = CanonicalizeState([state EXCEPT !.pause_pending = FALSE, !.paused_next_phase = "RESEARCH", !.phase = "PAUSED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "REVISE_TRIAGE") /\ state.revise_triage_enabled) /\ state.final_qc_enabled)
     /\ ((((req_verdict = "HAS_BLOCKER") \/ (req_verdict = "TRIAGE_FAIL_OPEN"))) /\ ((((state.final_qc_rounds < state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ ~(state.pause_pending)
     /\ state' = CanonicalizeState([state EXCEPT !.phase = "RESEARCH"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "REVISE_TRIAGE") /\ state.revise_triage_enabled) /\ state.final_qc_enabled)
     /\ ((((req_verdict = "HAS_BLOCKER") \/ (req_verdict = "TRIAGE_FAIL_OPEN"))) /\ ((((state.final_qc_rounds >= state.proof_final_qc_horizon)) \/ (state.proof_final_qc_horizon > 2))))
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = "FAILED", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = "FAILED", !.terminal_reason = "FINAL_QC_BUDGET_EXHAUSTED", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_verdict \in Verdicts :
     /\ (((state.phase = "REVISE_TRIAGE") /\ state.revise_triage_enabled) /\ state.final_qc_enabled)
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

RequestDecision ==
  \/ /\ ((((state.phase = "COLLECTION") \/ (state.phase = "RESEARCH"))) /\ ((((state.decision_epoch < state.proof_decision_horizon)) \/ (state.proof_decision_horizon > 2))))
     /\ ((state.phase = "COLLECTION") \/ (state.phase = "RESEARCH"))
     /\ (state.phase = "COLLECTION")
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.phase = "WAITING_DECISION", !.suspended_checkpoint_pending = state.checkpoint_pending, !.suspended_from_phase = state.phase, !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(state.unreviewed_count), !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((((state.phase = "COLLECTION") \/ (state.phase = "RESEARCH"))) /\ ((((state.decision_epoch < state.proof_decision_horizon)) \/ (state.proof_decision_horizon > 2))))
     /\ ((state.phase = "COLLECTION") \/ (state.phase = "RESEARCH"))
     /\ ~((state.phase = "COLLECTION"))
     /\ state' = CanonicalizeState([state EXCEPT !.phase = "WAITING_DECISION", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = state.phase, !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((((state.phase = "COLLECTION") \/ (state.phase = "RESEARCH"))) /\ ((((state.decision_epoch < state.proof_decision_horizon)) \/ (state.proof_decision_horizon > 2))))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ResumeFromDecision ==
  \/ \E req_decision_epoch \in 0..MaxDecisionEpoch :
     /\ ((state.phase = "WAITING_DECISION") /\ (state.suspended_from_phase # "NONE"))
     /\ (req_decision_epoch = state.decision_epoch)
     /\ (state.suspended_from_phase = "COLLECTION")
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = state.suspended_checkpoint_pending, !.decision_epoch = ClampMaxDecisionEpoch((state.decision_epoch + 1)), !.phase = state.suspended_from_phase, !.proof_resumed_epoch = ClampMaxProofResumedEpoch(req_decision_epoch), !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.unreviewed_count = ClampMaxUnreviewedCount(state.suspended_unreviewed_count)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_decision_epoch \in 0..MaxDecisionEpoch :
     /\ ((state.phase = "WAITING_DECISION") /\ (state.suspended_from_phase # "NONE"))
     /\ (req_decision_epoch = state.decision_epoch)
     /\ ~((state.suspended_from_phase = "COLLECTION"))
     /\ state' = CanonicalizeState([state EXCEPT !.decision_epoch = ClampMaxDecisionEpoch((state.decision_epoch + 1)), !.phase = state.suspended_from_phase, !.proof_resumed_epoch = ClampMaxProofResumedEpoch(req_decision_epoch), !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_decision_epoch \in 0..MaxDecisionEpoch :
     /\ ((state.phase = "WAITING_DECISION") /\ (state.suspended_from_phase # "NONE"))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

RequestPause ==
  \/ /\ (((((((state.phase = "COLLECTION") \/ (state.phase = "COLLECTION_QC")) \/ (state.phase = "RESEARCH")) \/ (state.phase = "FINAL_QC")) \/ (state.phase = "REVISE_TRIAGE")) \/ (state.phase = "WAITING_DECISION")) \/ (state.phase = "PAUSED"))
     /\ (state.phase # "PAUSED")
     /\ state' = CanonicalizeState([state EXCEPT !.pause_pending = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (((((((state.phase = "COLLECTION") \/ (state.phase = "COLLECTION_QC")) \/ (state.phase = "RESEARCH")) \/ (state.phase = "FINAL_QC")) \/ (state.phase = "REVISE_TRIAGE")) \/ (state.phase = "WAITING_DECISION")) \/ (state.phase = "PAUSED"))
     /\ ~((state.phase # "PAUSED"))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (((((((state.phase = "COLLECTION") \/ (state.phase = "COLLECTION_QC")) \/ (state.phase = "RESEARCH")) \/ (state.phase = "FINAL_QC")) \/ (state.phase = "REVISE_TRIAGE")) \/ (state.phase = "WAITING_DECISION")) \/ (state.phase = "PAUSED"))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ResumeFromPause ==
  \/ /\ ((state.phase = "PAUSED") /\ (state.paused_next_phase # "NONE"))
     /\ ((state.phase = "PAUSED") /\ (state.paused_next_phase # "NONE"))
     /\ state' = CanonicalizeState([state EXCEPT !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = state.paused_next_phase], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((state.phase = "PAUSED") /\ (state.paused_next_phase # "NONE"))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

Cancel ==
  \/ /\ (((state.terminal_phase = "NONE") /\ (state.phase # "COMPLETE")) /\ (state.phase # "FAILED"))
     /\ state' = CanonicalizeState([state EXCEPT !.checkpoint_pending = FALSE, !.pause_pending = FALSE, !.paused_next_phase = "NONE", !.phase = "FAILED", !.suspended_checkpoint_pending = FALSE, !.suspended_from_phase = "NONE", !.suspended_unreviewed_count = ClampMaxSuspendedUnreviewedCount(0), !.terminal_phase = "FAILED", !.terminal_reason = "CANCELLED", !.unreviewed_count = ClampMaxUnreviewedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (((state.terminal_phase = "NONE") /\ (state.phase # "COMPLETE")) /\ (state.phase # "FAILED"))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

PublishHeadOutbox ==
  /\ Len(outbox) > 0
  /\ Head(outbox) \notin network
  /\ network' = network \cup {Head(outbox)}
  /\ UNCHANGED outbox
  /\ UNCHANGED state
  /\ UNCHANGED reminders
  /\ UNCHANGED probes

SettleNetworkMsg(m) ==
  /\ m \in network
  /\ network' = network \ {m}
  /\ \/ (Len(outbox) > 0 /\ Head(outbox) = m) /\ outbox' = Tail(outbox)
     \/ (Len(outbox) = 0 \/ Head(outbox) # m) /\ outbox' = outbox
  /\ UNCHANGED state
  /\ UNCHANGED reminders
  /\ UNCHANGED probes

RetryHeadOutbox ==
  /\ Len(outbox) > 0
  /\ Head(outbox) \in network
  /\ network' = {Head(outbox)}
  /\ UNCHANGED outbox
  /\ UNCHANGED state
  /\ UNCHANGED reminders
  /\ UNCHANGED probes

Next ==
  \/ Start
  \/ RegisterEvidence
  \/ AcceptCollectionCheckpoint
  \/ CompleteCollection
  \/ SubmitCollectionQC
  \/ CompleteResearch
  \/ SubmitFinalQC
  \/ SubmitTriage
  \/ RequestDecision
  \/ ResumeFromDecision
  \/ RequestPause
  \/ ResumeFromPause
  \/ Cancel
  \/ PublishHeadOutbox
  \/ \E m \in network : SettleNetworkMsg(m)
  \/ RetryHeadOutbox


Spec == Init /\ [][Next]_vars

Inv_CheckpointPendingOnlyInCollection == ((state.checkpoint_pending) => ((((state.phase = "COLLECTION") \/ (state.phase = "WAITING_DECISION")) \/ (state.phase = "PAUSED"))))

Inv_CollectionBudgetRespected == ((state.collection_rounds <= state.proof_collection_horizon) /\ (((state.phase_mode = "RESEARCH_ONLY")) => ((state.collection_rounds = 0))))

Inv_CollectionProofBudget == ((((((state.phase = "COLLECTION") \/ (state.phase = "COLLECTION_QC")) \/ (((state.phase = "PAUSED") /\ (((state.paused_next_phase = "COLLECTION") \/ (state.paused_next_phase = "COLLECTION_QC"))))))) => ((state.collection_rounds < state.proof_collection_horizon))) /\ ((((state.proof_collection_horizon = 2) /\ state.unresolved_collection_gaps)) => ((state.collection_rounds = state.proof_collection_horizon))))

Inv_CollectionTransientsOnlyInCollection == (((state.phase # "COLLECTION")) => (((state.unreviewed_count = 0) /\ ~(state.checkpoint_pending))))

Inv_FinalQCBudgetRespected == ((state.final_qc_rounds <= state.proof_final_qc_horizon) /\ ((~(state.final_qc_enabled)) => ((state.final_qc_rounds = 0))))

Inv_FinalQCProofBudget == ((((((state.phase = "RESEARCH") \/ (state.phase = "FINAL_QC")) \/ (((state.phase = "PAUSED") /\ (((state.paused_next_phase = "RESEARCH") \/ (state.paused_next_phase = "FINAL_QC"))))))) => ((state.final_qc_rounds < state.proof_final_qc_horizon))) /\ ((((state.proof_final_qc_horizon = 2) /\ (state.terminal_reason = "FINAL_QC_BUDGET_EXHAUSTED"))) => ((state.final_qc_rounds = state.proof_final_qc_horizon))))

Inv_BatchCheckpointAtProofBoundary == (((state.proof_batch_horizon = 2)) => (((state.unreviewed_count <= state.proof_batch_horizon) /\ ((state.checkpoint_pending = ((state.unreviewed_count = state.proof_batch_horizon)))))))

Inv_WaitingDecisionBelowProofHorizon == (((state.phase = "WAITING_DECISION")) => ((state.decision_epoch < state.proof_decision_horizon)))

Inv_DecisionEpochProgress == ((state.decision_epoch = 0) \/ ((state.proof_resumed_epoch + 1) = state.decision_epoch))

Inv_TerminalImmutable == (((state.terminal_phase # "NONE")) => (((((state.phase = state.terminal_phase) /\ ~(state.pause_pending)) /\ (state.suspended_from_phase = "NONE")) /\ (state.paused_next_phase = "NONE"))))

Inv_TerminalReasonHygiene == (((((state.terminal_phase = "COMPLETE")) => ((state.terminal_reason = "NONE"))) /\ (((state.terminal_phase = "FAILED")) => ((state.terminal_reason # "NONE")))) /\ (((state.terminal_phase = "NONE")) => ((state.terminal_reason = "NONE"))))

Inv_TriageOnlyFromFinalQC == (((state.phase = "REVISE_TRIAGE")) => (((state.revise_triage_enabled /\ state.final_qc_enabled) /\ (state.final_qc_rounds >= 1))))

Inv_SuspensionHygiene == ((((state.phase = "WAITING_DECISION")) = ((state.suspended_from_phase # "NONE"))) /\ (((state.phase = "PAUSED")) = ((state.paused_next_phase # "NONE"))))

====
