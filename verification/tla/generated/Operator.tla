---- MODULE Operator ----
EXTENDS Naturals, Sequences, FiniteSets

RunStates == {"RUNNING", "PAUSED", "SUCCEEDED", "FAILED"}
Runs == {"r1", "r2"}

MaxOutbox == 3
MaxEpoch == 3
MaxGlobalEpoch == 3
MaxIndexRev == 3
MaxIntentEpoch == 3
MaxRev == 3

ClampMaxGlobalEpoch(v) == IF v <= MaxGlobalEpoch THEN v ELSE MaxGlobalEpoch
ClampMaxIndexRev(v) == IF v <= MaxIndexRev THEN v ELSE MaxIndexRev
ClampMaxIntentEpoch(v) == IF v <= MaxIntentEpoch THEN v ELSE MaxIntentEpoch

MessageSet == {}

ReminderSet == [name : {}, epoch : 0..MaxEpoch]

VARIABLES state, outbox, network, reminders, probes

vars == <<state, outbox, network, reminders, probes>>

StateSet == [global_mode : {"NONE", "PAUSED", "ESTOP"}, global_epoch : 0..MaxGlobalEpoch, run_index : [Runs -> {"NONE", "QUEUED", "RUNNING", "PAUSED", "SUCCEEDED", "FAILED"}], index_rev : [Runs -> 0..MaxIndexRev], pending_intent : [Runs -> {"NONE", "PAUSE", "ESTOP", "RESUME"}], intent_epoch : [Runs -> 0..MaxIntentEpoch], terminal_outcome : [Runs -> {"NONE", "SUCCEEDED", "FAILED"}], admission_under_lock : BOOLEAN]

TypeOK ==
  /\ state \in StateSet
  /\ outbox \in Seq(MessageSet)
  /\ network \subseteq MessageSet
  /\ reminders \subseteq ReminderSet
  /\ probes = {}

Init ==
  /\ state = [global_mode |-> "NONE", global_epoch |-> 0, run_index |-> [k \in Runs |-> "NONE"], index_rev |-> [k \in Runs |-> 0], pending_intent |-> [k \in Runs |-> "NONE"], intent_epoch |-> [k \in Runs |-> 0], terminal_outcome |-> [k \in Runs |-> "NONE"], admission_under_lock |-> FALSE]
  /\ outbox = <<>>
  /\ network = {}
  /\ reminders = {}
  /\ probes = {}

CanonicalizeState(raw, nextProbes, nextReminders) ==
  raw

AdmitRun ==
  \/ \E req_run_id \in Runs :
     /\ (state.global_mode = "NONE")
     /\ (state.index_rev[req_run_id] = 0)
     /\ (state.global_mode # "NONE")
     /\ state' = CanonicalizeState([state EXCEPT !.admission_under_lock = TRUE, !.index_rev = [state.index_rev EXCEPT ![req_run_id] = ClampMaxIndexRev(1)], !.run_index = [state.run_index EXCEPT ![req_run_id] = "QUEUED"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_run_id \in Runs :
     /\ (state.global_mode = "NONE")
     /\ (state.index_rev[req_run_id] = 0)
     /\ ~((state.global_mode # "NONE"))
     /\ state' = CanonicalizeState([state EXCEPT !.index_rev = [state.index_rev EXCEPT ![req_run_id] = ClampMaxIndexRev(1)], !.run_index = [state.run_index EXCEPT ![req_run_id] = "QUEUED"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

TriggerGlobalPause ==
  \/ /\ (state.global_mode = "NONE")
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

TriggerGlobalEStop ==
  \/ /\ (state.global_mode # "ESTOP")
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

TriggerGlobalResume ==
  \/ /\ (state.global_mode # "NONE")
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ReconcileRunIntent ==
  \/ \E req_run_id \in Runs :
     /\ (state.index_rev[req_run_id] >= 1)
     /\ ((state.run_index[req_run_id] # "SUCCEEDED") /\ (state.run_index[req_run_id] # "FAILED"))
     /\ (state.intent_epoch[req_run_id] < state.global_epoch)
     /\ (state.global_mode = "PAUSED")
     /\ state' = CanonicalizeState([state EXCEPT !.intent_epoch = [state.intent_epoch EXCEPT ![req_run_id] = ClampMaxIntentEpoch(state.global_epoch)], !.pending_intent = [state.pending_intent EXCEPT ![req_run_id] = "PAUSE"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_run_id \in Runs :
     /\ (state.index_rev[req_run_id] >= 1)
     /\ ((state.run_index[req_run_id] # "SUCCEEDED") /\ (state.run_index[req_run_id] # "FAILED"))
     /\ (state.intent_epoch[req_run_id] < state.global_epoch)
     /\ ~((state.global_mode = "PAUSED"))
     /\ (state.global_mode = "ESTOP")
     /\ state' = CanonicalizeState([state EXCEPT !.intent_epoch = [state.intent_epoch EXCEPT ![req_run_id] = ClampMaxIntentEpoch(state.global_epoch)], !.pending_intent = [state.pending_intent EXCEPT ![req_run_id] = "ESTOP"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_run_id \in Runs :
     /\ (state.index_rev[req_run_id] >= 1)
     /\ ((state.run_index[req_run_id] # "SUCCEEDED") /\ (state.run_index[req_run_id] # "FAILED"))
     /\ (state.intent_epoch[req_run_id] < state.global_epoch)
     /\ ~((state.global_mode = "PAUSED"))
     /\ ~((state.global_mode = "ESTOP"))
     /\ state' = CanonicalizeState([state EXCEPT !.intent_epoch = [state.intent_epoch EXCEPT ![req_run_id] = ClampMaxIntentEpoch(state.global_epoch)], !.pending_intent = [state.pending_intent EXCEPT ![req_run_id] = "RESUME"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ReportRunStatus ==
  \/ \E req_run_id \in Runs :
     \E req_rev \in 0..MaxRev :
     \E req_run_state \in RunStates :
     /\ (state.index_rev[req_run_id] >= 1)
     /\ ((state.run_index[req_run_id] # "SUCCEEDED") /\ (state.run_index[req_run_id] # "FAILED"))
     /\ (req_rev > state.index_rev[req_run_id])
     /\ (((((req_run_state = "RUNNING") \/ (req_run_state = "PAUSED")) \/ (req_run_state = "PAUSING")) \/ (req_run_state = "SUCCEEDED")) \/ (req_run_state = "FAILED"))
     /\ (req_run_state = "PAUSING")
     /\ ((req_run_state = "SUCCEEDED") \/ (req_run_state = "FAILED"))
     /\ state' = CanonicalizeState([state EXCEPT !.index_rev = [state.index_rev EXCEPT ![req_run_id] = ClampMaxIndexRev(req_rev)], !.pending_intent = [state.pending_intent EXCEPT ![req_run_id] = "NONE"], !.run_index = [state.run_index EXCEPT ![req_run_id] = "PAUSED"], !.terminal_outcome = [state.terminal_outcome EXCEPT ![req_run_id] = req_run_state]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_run_id \in Runs :
     \E req_rev \in 0..MaxRev :
     \E req_run_state \in RunStates :
     /\ (state.index_rev[req_run_id] >= 1)
     /\ ((state.run_index[req_run_id] # "SUCCEEDED") /\ (state.run_index[req_run_id] # "FAILED"))
     /\ (req_rev > state.index_rev[req_run_id])
     /\ (((((req_run_state = "RUNNING") \/ (req_run_state = "PAUSED")) \/ (req_run_state = "PAUSING")) \/ (req_run_state = "SUCCEEDED")) \/ (req_run_state = "FAILED"))
     /\ (req_run_state = "PAUSING")
     /\ ~(((req_run_state = "SUCCEEDED") \/ (req_run_state = "FAILED")))
     /\ state' = CanonicalizeState([state EXCEPT !.index_rev = [state.index_rev EXCEPT ![req_run_id] = ClampMaxIndexRev(req_rev)], !.run_index = [state.run_index EXCEPT ![req_run_id] = "PAUSED"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_run_id \in Runs :
     \E req_rev \in 0..MaxRev :
     \E req_run_state \in RunStates :
     /\ (state.index_rev[req_run_id] >= 1)
     /\ ((state.run_index[req_run_id] # "SUCCEEDED") /\ (state.run_index[req_run_id] # "FAILED"))
     /\ (req_rev > state.index_rev[req_run_id])
     /\ (((((req_run_state = "RUNNING") \/ (req_run_state = "PAUSED")) \/ (req_run_state = "PAUSING")) \/ (req_run_state = "SUCCEEDED")) \/ (req_run_state = "FAILED"))
     /\ ~((req_run_state = "PAUSING"))
     /\ ((req_run_state = "SUCCEEDED") \/ (req_run_state = "FAILED"))
     /\ state' = CanonicalizeState([state EXCEPT !.index_rev = [state.index_rev EXCEPT ![req_run_id] = ClampMaxIndexRev(req_rev)], !.pending_intent = [state.pending_intent EXCEPT ![req_run_id] = "NONE"], !.run_index = [state.run_index EXCEPT ![req_run_id] = req_run_state], !.terminal_outcome = [state.terminal_outcome EXCEPT ![req_run_id] = req_run_state]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_run_id \in Runs :
     \E req_rev \in 0..MaxRev :
     \E req_run_state \in RunStates :
     /\ (state.index_rev[req_run_id] >= 1)
     /\ ((state.run_index[req_run_id] # "SUCCEEDED") /\ (state.run_index[req_run_id] # "FAILED"))
     /\ (req_rev > state.index_rev[req_run_id])
     /\ (((((req_run_state = "RUNNING") \/ (req_run_state = "PAUSED")) \/ (req_run_state = "PAUSING")) \/ (req_run_state = "SUCCEEDED")) \/ (req_run_state = "FAILED"))
     /\ ~((req_run_state = "PAUSING"))
     /\ ~(((req_run_state = "SUCCEEDED") \/ (req_run_state = "FAILED")))
     /\ state' = CanonicalizeState([state EXCEPT !.index_rev = [state.index_rev EXCEPT ![req_run_id] = ClampMaxIndexRev(req_rev)], !.run_index = [state.run_index EXCEPT ![req_run_id] = req_run_state]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

AckRunIntent ==
  \/ \E req_run_id \in Runs :
     \E req_epoch \in 0..MaxEpoch :
     /\ (((state.pending_intent[req_run_id] # "") /\ (state.pending_intent[req_run_id] # "NONE")) /\ (req_epoch = state.intent_epoch[req_run_id]))
     /\ state' = CanonicalizeState([state EXCEPT !.pending_intent = [state.pending_intent EXCEPT ![req_run_id] = "NONE"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ListRuns ==
  \/ /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

GetGlobalState ==
  \/ /\ state' = CanonicalizeState(state, probes, reminders)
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
  \/ AdmitRun
  \/ TriggerGlobalPause
  \/ TriggerGlobalEStop
  \/ TriggerGlobalResume
  \/ ReconcileRunIntent
  \/ ReportRunStatus
  \/ AckRunIntent
  \/ ListRuns
  \/ GetGlobalState
  \/ PublishHeadOutbox
  \/ \E m \in network : SettleNetworkMsg(m)
  \/ RetryHeadOutbox


Spec == Init /\ [][Next]_vars

Inv_NoAdmissionUnderLock == ~(state.admission_under_lock)

Inv_IntentEpochBoundedByGlobal == (\A qKey1 \in Runs : ((state.intent_epoch[qKey1] <= state.global_epoch)))

Inv_TerminalRunNeverTargeted == (\A qKey2 \in Runs : (((((state.run_index[qKey2] = "SUCCEEDED") \/ (state.run_index[qKey2] = "FAILED"))) => (((state.pending_intent[qKey2] = "") \/ (state.pending_intent[qKey2] = "NONE"))))))

Inv_TerminalOutcomeImmutable == (\A qKey3 \in Runs : (((((state.terminal_outcome[qKey3] # "") /\ (state.terminal_outcome[qKey3] # "NONE"))) => ((state.run_index[qKey3] = state.terminal_outcome[qKey3])))))

Inv_ActiveRunHasPositiveRev == (\A qKey4 \in Runs : (((((state.run_index[qKey4] # "") /\ (state.run_index[qKey4] # "NONE"))) => ((state.index_rev[qKey4] >= 1)))))

====
