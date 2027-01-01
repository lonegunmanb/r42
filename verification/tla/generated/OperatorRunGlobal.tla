---- MODULE OperatorRunGlobal ----
EXTENDS Naturals, Sequences, FiniteSets

Runs == {"r1", "r2"}

MaxOutbox == 3
MaxAppliedEpoch == 3
MaxCrashCount == 1
MaxEpoch == 2
MaxGlobalEpoch == 3
MaxOpIndexRev == 6
MaxQueuedResumeEpoch == 3

ClampMaxAppliedEpoch(v) == IF v <= MaxAppliedEpoch THEN v ELSE MaxAppliedEpoch
ClampMaxCrashCount(v) == IF v <= MaxCrashCount THEN v ELSE MaxCrashCount
ClampMaxGlobalEpoch(v) == IF v <= MaxGlobalEpoch THEN v ELSE MaxGlobalEpoch
ClampMaxOpIndexRev(v) == IF v <= MaxOpIndexRev THEN v ELSE MaxOpIndexRev
ClampMaxQueuedResumeEpoch(v) == IF v <= MaxQueuedResumeEpoch THEN v ELSE MaxQueuedResumeEpoch

MessageSet == {}

ReminderSet == [name : {"operator-reconcile"}, epoch : 0..MaxEpoch]

VARIABLES state, outbox, network, reminders, probes

vars == <<state, outbox, network, reminders, probes>>

StateSet == [global_mode : {"NONE", "PAUSED", "ESTOP"}, global_epoch : 0..MaxGlobalEpoch, pending_intent : [Runs -> {"NONE", "PAUSE", "ESTOP", "RESUME"}], op_index : [Runs -> {"NONE", "QUEUED", "RUNNING", "PAUSING", "PAUSED", "SUCCEEDED", "FAILED"}], op_index_rev : [Runs -> 0..MaxOpIndexRev], index_settled : [Runs -> BOOLEAN], run_status : [Runs -> {"QUEUED", "RUNNING", "PAUSING", "PAUSED", "SUCCEEDED", "FAILED"}], pause_source : [Runs -> {"NONE", "MANUAL", "GLOBAL", "ESTOP"}], applied_epoch : [Runs -> 0..MaxAppliedEpoch], queued_resume_epoch : [Runs -> 0..MaxQueuedResumeEpoch], terminal_outcome : [Runs -> {"NONE", "SUCCEEDED", "FAILED"}], op_to_run_cmd : [Runs -> {"NONE", "PAUSE1", "PAUSE3", "ESTOP1", "ESTOP2", "ESTOP3", "RESUME2"}], prior_cmd : [Runs -> {"NONE", "PAUSE1", "PAUSE3", "ESTOP1", "ESTOP2", "ESTOP3", "RESUME2"}], outbox_report : [Runs -> {"NONE", "RUNNING1", "PAUSING2", "PAUSED3", "RUNNING4", "PAUSED5", "PAUSING5", "PAUSED6", "SUCCEEDED6", "FAILED6"}], prior_outbox : [Runs -> {"NONE", "PAUSING2", "PAUSING5"}], crash_count : 0..MaxCrashCount, admission_violation : {"NONE", "LOCKED"}, stale_replay_violation : {"NONE", "STALE"}]

TypeOK ==
  /\ state \in StateSet
  /\ outbox \in Seq(MessageSet)
  /\ network \subseteq MessageSet
  /\ reminders \subseteq ReminderSet
  /\ probes = {}

Init ==
  /\ state = [global_mode |-> "NONE", global_epoch |-> 0, pending_intent |-> [k \in Runs |-> "NONE"], op_index |-> [k \in Runs |-> "NONE"], op_index_rev |-> [k \in Runs |-> 0], index_settled |-> [k \in Runs |-> FALSE], run_status |-> [k \in Runs |-> "QUEUED"], pause_source |-> [k \in Runs |-> "NONE"], applied_epoch |-> [k \in Runs |-> 0], queued_resume_epoch |-> [k \in Runs |-> 0], terminal_outcome |-> [k \in Runs |-> "NONE"], op_to_run_cmd |-> [k \in Runs |-> "NONE"], prior_cmd |-> [k \in Runs |-> "NONE"], outbox_report |-> [k \in Runs |-> "NONE"], prior_outbox |-> [k \in Runs |-> "NONE"], crash_count |-> 0, admission_violation |-> "NONE", stale_replay_violation |-> "NONE"]
  /\ outbox = <<>>
  /\ network = {}
  /\ reminders = {}
  /\ probes = {}

CanonicalizeState(raw, nextProbes, nextReminders) ==
  raw

OperatorAdmitRun ==
  \/ \E req_run \in Runs :
     /\ (state.global_mode = "NONE")
     /\ (state.op_index[req_run] = "NONE")
     /\ (state.run_status[req_run] = "QUEUED")
     /\ (state.global_mode # "NONE")
     /\ state' = CanonicalizeState([state EXCEPT !.admission_violation = "LOCKED", !.op_index = [state.op_index EXCEPT ![req_run] = "QUEUED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_run \in Runs :
     /\ (state.global_mode = "NONE")
     /\ (state.op_index[req_run] = "NONE")
     /\ (state.run_status[req_run] = "QUEUED")
     /\ ~((state.global_mode # "NONE"))
     /\ state' = CanonicalizeState([state EXCEPT !.op_index = [state.op_index EXCEPT ![req_run] = "QUEUED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

RunStartDispatch ==
  \/ \E req_run \in Runs :
     /\ (state.global_mode = "NONE")
     /\ (state.op_index[req_run] = "QUEUED")
     /\ (state.run_status[req_run] = "QUEUED")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT ![req_run] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT ![req_run] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT ![req_run] = "RUNNING1"], !.pause_source = [state.pause_source EXCEPT ![req_run] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT ![req_run] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT ![req_run] = "NONE"], !.prior_outbox = [state.prior_outbox EXCEPT ![req_run] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT ![req_run] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT ![req_run] = "RUNNING"], !.terminal_outcome = [state.terminal_outcome EXCEPT ![req_run] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

GlobalPause ==
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "PAUSE1"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "PAUSE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "PAUSE3"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "PAUSE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE1"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "PAUSE"] EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE1"] EXCEPT !["r2"] = "PAUSE1"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "PAUSE"] EXCEPT !["r2"] = "PAUSE"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE1"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE1"] EXCEPT !["r2"] = "PAUSE3"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "PAUSE"] EXCEPT !["r2"] = "PAUSE"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE1"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE3"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "PAUSE"] EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE3"] EXCEPT !["r2"] = "PAUSE1"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "PAUSE"] EXCEPT !["r2"] = "PAUSE"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE3"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "NONE")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "PAUSED", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE3"] EXCEPT !["r2"] = "PAUSE3"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "PAUSE"] EXCEPT !["r2"] = "PAUSE"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE3"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

GlobalEStop ==
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "ESTOP1"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "ESTOP2"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "ESTOP3"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP1"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP1"] EXCEPT !["r2"] = "ESTOP1"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP1"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP1"] EXCEPT !["r2"] = "ESTOP2"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP1"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP1"] EXCEPT !["r2"] = "ESTOP3"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP1"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2)
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP2"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2)
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP2"] EXCEPT !["r2"] = "ESTOP1"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP2"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2)
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP2"] EXCEPT !["r2"] = "ESTOP2"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP2"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2)
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP2"] EXCEPT !["r2"] = "ESTOP3"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP2"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2))
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP3"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP3"] EXCEPT !["r2"] = "ESTOP1"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP3"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ (ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2)
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP3"] EXCEPT !["r2"] = "ESTOP2"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP3"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode # "ESTOP")
     /\ (state.global_epoch < 3)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 1))
     /\ ~((ClampMaxGlobalEpoch((state.global_epoch + 1)) = 2))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "ESTOP", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP3"] EXCEPT !["r2"] = "ESTOP3"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "ESTOP"] EXCEPT !["r2"] = "ESTOP"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP3"]["r2"]], !.queued_resume_epoch = [[state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)] EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

GlobalResume ==
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ((state.run_status["r2"] = "PAUSED") \/ (state.run_status["r2"] = "PAUSING"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "RESUME2"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "RESUME"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"]["r2"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ (((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~(((state.run_status["r2"] = "PAUSED") \/ (state.run_status["r2"] = "PAUSING")))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ((state.run_status["r1"] = "PAUSED") \/ (state.run_status["r1"] = "PAUSING"))
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "RESUME2"] EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "RESUME"] EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ((state.run_status["r1"] = "PAUSED") \/ (state.run_status["r1"] = "PAUSING"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ((state.run_status["r2"] = "PAUSED") \/ (state.run_status["r2"] = "PAUSING"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "RESUME2"] EXCEPT !["r2"] = "RESUME2"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "RESUME"] EXCEPT !["r2"] = "RESUME"], !.prior_cmd = [[state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]] EXCEPT !["r2"] = [state.op_to_run_cmd EXCEPT !["r1"] = "RESUME2"]["r2"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ((state.run_status["r1"] = "PAUSED") \/ (state.run_status["r1"] = "PAUSING"))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~(((state.run_status["r2"] = "PAUSED") \/ (state.run_status["r2"] = "PAUSING")))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "RESUME2"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "RESUME"] EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~(((state.run_status["r1"] = "PAUSED") \/ (state.run_status["r1"] = "PAUSING")))
     /\ (((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~(((state.run_status["r1"] = "PAUSED") \/ (state.run_status["r1"] = "PAUSING")))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ((state.run_status["r2"] = "PAUSED") \/ (state.run_status["r2"] = "PAUSING"))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "RESUME2"], !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "RESUME"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.global_mode = "PAUSED")
     /\ (state.global_epoch = 1)
     /\ ~((((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")) \/ (state.run_status["r1"] = "QUEUED")))
     /\ ~(((state.run_status["r1"] = "PAUSED") \/ (state.run_status["r1"] = "PAUSING")))
     /\ ~((((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")) \/ (state.run_status["r2"] = "QUEUED")))
     /\ ~(((state.run_status["r2"] = "PAUSED") \/ (state.run_status["r2"] = "PAUSING")))
     /\ state' = CanonicalizeState([state EXCEPT !.global_epoch = ClampMaxGlobalEpoch((state.global_epoch + 1)), !.global_mode = "NONE", !.pending_intent = [[state.pending_intent EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

RunFinishTerminal ==
  \/ \E req_run \in Runs :
     /\ (state.run_status[req_run] = "RUNNING")
     /\ (state.global_epoch = 0)
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT ![req_run] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT ![req_run] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT ![req_run] = "SUCCEEDED6"], !.pause_source = [state.pause_source EXCEPT ![req_run] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT ![req_run] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT ![req_run] = "NONE"], !.prior_outbox = [state.prior_outbox EXCEPT ![req_run] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT ![req_run] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT ![req_run] = "SUCCEEDED"], !.terminal_outcome = [state.terminal_outcome EXCEPT ![req_run] = "SUCCEEDED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_run \in Runs :
     /\ (state.run_status[req_run] = "RUNNING")
     /\ ~((state.global_epoch = 0))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT ![req_run] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT ![req_run] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT ![req_run] = "FAILED6"], !.pause_source = [state.pause_source EXCEPT ![req_run] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT ![req_run] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT ![req_run] = "NONE"], !.prior_outbox = [state.prior_outbox EXCEPT ![req_run] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT ![req_run] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT ![req_run] = "FAILED"], !.terminal_outcome = [state.terminal_outcome EXCEPT ![req_run] = "FAILED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

CrashRestart ==
  \/ /\ (state.crash_count < 1)
     /\ state' = CanonicalizeState([state EXCEPT !.crash_count = ClampMaxCrashCount((state.crash_count + 1)), !.op_to_run_cmd = [[state.op_to_run_cmd EXCEPT !["r1"] = "NONE"] EXCEPT !["r2"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

DeliverOpToRunCmdR1 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED"))
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ (state.op_to_run_cmd["r1"] = "RESUME2")
     /\ (state.run_status["r1"] = "PAUSED")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "RUNNING4"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "RUNNING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ (state.op_to_run_cmd["r1"] = "RESUME2")
     /\ ~((state.run_status["r1"] = "PAUSED"))
     /\ (state.run_status["r1"] = "PAUSING")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch((state.global_epoch + 1))]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ (state.op_to_run_cmd["r1"] = "RESUME2")
     /\ ~((state.run_status["r1"] = "PAUSED"))
     /\ ~((state.run_status["r1"] = "PAUSING"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ (((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3"))
     /\ (state.run_status["r1"] # "QUEUED")
     /\ ((state.outbox_report["r1"] = "RUNNING4") \/ (state.outbox_report["r1"] = "PAUSING5"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSED5"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "ESTOP"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ (((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3"))
     /\ (state.run_status["r1"] # "QUEUED")
     /\ ~(((state.outbox_report["r1"] = "RUNNING4") \/ (state.outbox_report["r1"] = "PAUSING5")))
     /\ ((state.outbox_report["r1"] = "PAUSING2") \/ (state.outbox_report["r1"] = "PAUSED3"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSED3"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "ESTOP"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ (((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3"))
     /\ (state.run_status["r1"] # "QUEUED")
     /\ ~(((state.outbox_report["r1"] = "RUNNING4") \/ (state.outbox_report["r1"] = "PAUSING5")))
     /\ ~(((state.outbox_report["r1"] = "PAUSING2") \/ (state.outbox_report["r1"] = "PAUSED3")))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "ESTOP"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ (((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3"))
     /\ ~((state.run_status["r1"] # "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3")))
     /\ (state.run_status["r1"] = "RUNNING")
     /\ (state.outbox_report["r1"] = "RUNNING4")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSING5"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3")))
     /\ (state.run_status["r1"] = "RUNNING")
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSING2"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3")))
     /\ ~((state.run_status["r1"] = "RUNNING"))
     /\ (state.run_status["r1"] = "PAUSING")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3")))
     /\ ~((state.run_status["r1"] = "RUNNING"))
     /\ ~((state.run_status["r1"] = "PAUSING"))
     /\ (state.run_status["r1"] = "PAUSED")
     /\ (state.outbox_report["r1"] = "RUNNING4")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSED5"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3")))
     /\ ~((state.run_status["r1"] = "RUNNING"))
     /\ ~((state.run_status["r1"] = "PAUSING"))
     /\ (state.run_status["r1"] = "PAUSED")
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ (state.outbox_report["r1"] = "PAUSING2")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSED3"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3")))
     /\ ~((state.run_status["r1"] = "RUNNING"))
     /\ ~((state.run_status["r1"] = "PAUSING"))
     /\ (state.run_status["r1"] = "PAUSED")
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME"))))
     /\ ~(((state.run_status["r1"] = "SUCCEEDED") \/ (state.run_status["r1"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r1"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r1"] = "ESTOP1") \/ (state.op_to_run_cmd["r1"] = "ESTOP2")) \/ (state.op_to_run_cmd["r1"] = "ESTOP3")))
     /\ ~((state.run_status["r1"] = "RUNNING"))
     /\ ~((state.run_status["r1"] = "PAUSING"))
     /\ ~((state.run_status["r1"] = "PAUSED"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] # "NONE")
     /\ ~(((((((((((state.op_to_run_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r1"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r1"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r1"])) /\ (state.pending_intent["r1"] = "RESUME")))))
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = state.op_to_run_cmd["r1"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

DeliverOpToRunCmdR2 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED"))
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ (state.op_to_run_cmd["r2"] = "RESUME2")
     /\ (state.run_status["r2"] = "PAUSED")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "RUNNING4"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "RUNNING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ (state.op_to_run_cmd["r2"] = "RESUME2")
     /\ ~((state.run_status["r2"] = "PAUSED"))
     /\ (state.run_status["r2"] = "PAUSING")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch((state.global_epoch + 1))]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ (state.op_to_run_cmd["r2"] = "RESUME2")
     /\ ~((state.run_status["r2"] = "PAUSED"))
     /\ ~((state.run_status["r2"] = "PAUSING"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ (((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3"))
     /\ (state.run_status["r2"] # "QUEUED")
     /\ ((state.outbox_report["r2"] = "RUNNING4") \/ (state.outbox_report["r2"] = "PAUSING5"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "PAUSED5"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "ESTOP"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ (((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3"))
     /\ (state.run_status["r2"] # "QUEUED")
     /\ ~(((state.outbox_report["r2"] = "RUNNING4") \/ (state.outbox_report["r2"] = "PAUSING5")))
     /\ ((state.outbox_report["r2"] = "PAUSING2") \/ (state.outbox_report["r2"] = "PAUSED3"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "PAUSED3"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "ESTOP"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ (((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3"))
     /\ (state.run_status["r2"] # "QUEUED")
     /\ ~(((state.outbox_report["r2"] = "RUNNING4") \/ (state.outbox_report["r2"] = "PAUSING5")))
     /\ ~(((state.outbox_report["r2"] = "PAUSING2") \/ (state.outbox_report["r2"] = "PAUSED3")))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "ESTOP"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ (((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3"))
     /\ ~((state.run_status["r2"] # "QUEUED"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3")))
     /\ (state.run_status["r2"] = "RUNNING")
     /\ (state.outbox_report["r2"] = "RUNNING4")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "PAUSING5"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "PAUSING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3")))
     /\ (state.run_status["r2"] = "RUNNING")
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "PAUSING2"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "PAUSING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3")))
     /\ ~((state.run_status["r2"] = "RUNNING"))
     /\ (state.run_status["r2"] = "PAUSING")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3")))
     /\ ~((state.run_status["r2"] = "RUNNING"))
     /\ ~((state.run_status["r2"] = "PAUSING"))
     /\ (state.run_status["r2"] = "PAUSED")
     /\ (state.outbox_report["r2"] = "RUNNING4")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "PAUSED5"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3")))
     /\ ~((state.run_status["r2"] = "RUNNING"))
     /\ ~((state.run_status["r2"] = "PAUSING"))
     /\ (state.run_status["r2"] = "PAUSED")
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ (state.outbox_report["r2"] = "PAUSING2")
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "PAUSED3"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3")))
     /\ ~((state.run_status["r2"] = "RUNNING"))
     /\ ~((state.run_status["r2"] = "PAUSING"))
     /\ (state.run_status["r2"] = "PAUSED")
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME"))))
     /\ ~(((state.run_status["r2"] = "SUCCEEDED") \/ (state.run_status["r2"] = "FAILED")))
     /\ ~((state.op_to_run_cmd["r2"] = "RESUME2"))
     /\ ~((((state.op_to_run_cmd["r2"] = "ESTOP1") \/ (state.op_to_run_cmd["r2"] = "ESTOP2")) \/ (state.op_to_run_cmd["r2"] = "ESTOP3")))
     /\ ~((state.run_status["r2"] = "RUNNING"))
     /\ ~((state.run_status["r2"] = "PAUSING"))
     /\ ~((state.run_status["r2"] = "PAUSED"))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.pending_intent = [state.pending_intent EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] # "NONE")
     /\ ~(((((((((((state.op_to_run_cmd["r2"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE"))) \/ (((((state.op_to_run_cmd["r2"] = "PAUSE3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "PAUSE")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "ESTOP3") /\ (state.global_epoch = 3)) /\ (3 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "ESTOP")))) \/ (((((state.op_to_run_cmd["r2"] = "RESUME2") /\ (state.global_epoch = 2)) /\ (2 > state.applied_epoch["r2"])) /\ (state.pending_intent["r2"] = "RESUME")))))
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r2"] = state.op_to_run_cmd["r2"]]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ReplayPriorCmdR1 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.prior_cmd["r1"] # "NONE")
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ (((state.prior_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"]))
     /\ ((state.applied_epoch["r1"] >= 1) \/ (state.global_epoch # 1))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(1)], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSING2"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSING"], !.stale_replay_violation = "STALE"], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.prior_cmd["r1"] # "NONE")
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ (((state.prior_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"]))
     /\ ~(((state.applied_epoch["r1"] >= 1) \/ (state.global_epoch # 1)))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(1)], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSING2"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "GLOBAL"], !.pending_intent = [state.pending_intent EXCEPT !["r1"] = "NONE"], !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = "NONE"], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.prior_cmd["r1"] # "NONE")
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ ~((((state.prior_cmd["r1"] = "PAUSE1") /\ (state.global_epoch = 1)) /\ (1 > state.applied_epoch["r1"])))
     /\ state' = CanonicalizeState([state EXCEPT !.prior_cmd = [state.prior_cmd EXCEPT !["r1"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

RunSettlePausedR1 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.run_status["r1"] = "PAUSING")
     /\ (((state.queued_resume_epoch["r1"] # 0) /\ (state.global_mode = "NONE")) /\ (state.queued_resume_epoch["r1"] = (state.global_epoch + 1)))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r1"] = ClampMaxAppliedEpoch(state.global_epoch)], !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "RUNNING4"], !.pause_source = [state.pause_source EXCEPT !["r1"] = "NONE"], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = state.outbox_report["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "RUNNING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.run_status["r1"] = "PAUSING")
     /\ ~((((state.queued_resume_epoch["r1"] # 0) /\ (state.global_mode = "NONE")) /\ (state.queued_resume_epoch["r1"] = (state.global_epoch + 1))))
     /\ (state.outbox_report["r1"] = "PAUSING5")
     /\ state' = CanonicalizeState([state EXCEPT !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSED6"], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = state.outbox_report["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.run_status["r1"] = "PAUSING")
     /\ ~((((state.queued_resume_epoch["r1"] # 0) /\ (state.global_mode = "NONE")) /\ (state.queued_resume_epoch["r1"] = (state.global_epoch + 1))))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ state' = CanonicalizeState([state EXCEPT !.outbox_report = [state.outbox_report EXCEPT !["r1"] = "PAUSED3"], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = state.outbox_report["r1"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r1"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r1"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

RunSettlePausedR2 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.run_status["r2"] = "PAUSING")
     /\ (((state.queued_resume_epoch["r2"] # 0) /\ (state.global_mode = "NONE")) /\ (state.queued_resume_epoch["r2"] = (state.global_epoch + 1)))
     /\ state' = CanonicalizeState([state EXCEPT !.applied_epoch = [state.applied_epoch EXCEPT !["r2"] = ClampMaxAppliedEpoch(state.global_epoch)], !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "RUNNING4"], !.pause_source = [state.pause_source EXCEPT !["r2"] = "NONE"], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = state.outbox_report["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "RUNNING"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.run_status["r2"] = "PAUSING")
     /\ ~((((state.queued_resume_epoch["r2"] # 0) /\ (state.global_mode = "NONE")) /\ (state.queued_resume_epoch["r2"] = (state.global_epoch + 1))))
     /\ (state.outbox_report["r2"] = "PAUSING5")
     /\ state' = CanonicalizeState([state EXCEPT !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "PAUSED6"], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = state.outbox_report["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.run_status["r2"] = "PAUSING")
     /\ ~((((state.queued_resume_epoch["r2"] # 0) /\ (state.global_mode = "NONE")) /\ (state.queued_resume_epoch["r2"] = (state.global_epoch + 1))))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ state' = CanonicalizeState([state EXCEPT !.outbox_report = [state.outbox_report EXCEPT !["r2"] = "PAUSED3"], !.prior_outbox = [state.prior_outbox EXCEPT !["r2"] = state.outbox_report["r2"]], !.queued_resume_epoch = [state.queued_resume_epoch EXCEPT !["r2"] = ClampMaxQueuedResumeEpoch(0)], !.run_status = [state.run_status EXCEPT !["r2"] = "PAUSED"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

DrainRunToOpOutboxR1 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ (state.outbox_report["r1"] = "RUNNING1")
     /\ (1 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], !.op_index = [state.op_index EXCEPT !["r1"] = "RUNNING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(1)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ (state.outbox_report["r1"] = "RUNNING1")
     /\ ~((1 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ (state.outbox_report["r1"] = "PAUSING2")
     /\ (2 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], !.op_index = [state.op_index EXCEPT !["r1"] = "PAUSING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(2)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ (state.outbox_report["r1"] = "PAUSING2")
     /\ ~((2 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ (state.outbox_report["r1"] = "PAUSED3")
     /\ (3 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = TRUE], !.op_index = [state.op_index EXCEPT !["r1"] = "PAUSED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(3)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ (state.outbox_report["r1"] = "PAUSED3")
     /\ ~((3 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = TRUE]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ (state.outbox_report["r1"] = "RUNNING4")
     /\ (4 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], !.op_index = [state.op_index EXCEPT !["r1"] = "RUNNING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(4)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ (state.outbox_report["r1"] = "RUNNING4")
     /\ ~((4 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ (state.outbox_report["r1"] = "PAUSING5")
     /\ (5 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], !.op_index = [state.op_index EXCEPT !["r1"] = "PAUSING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(5)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ (state.outbox_report["r1"] = "PAUSING5")
     /\ ~((5 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ (state.outbox_report["r1"] = "PAUSED5")
     /\ (5 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = TRUE], !.op_index = [state.op_index EXCEPT !["r1"] = "PAUSED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(5)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ (state.outbox_report["r1"] = "PAUSED5")
     /\ ~((5 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = TRUE]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED5"))
     /\ (state.outbox_report["r1"] = "PAUSED6")
     /\ (6 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = TRUE], !.op_index = [state.op_index EXCEPT !["r1"] = "PAUSED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(6)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED5"))
     /\ (state.outbox_report["r1"] = "PAUSED6")
     /\ ~((6 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = TRUE]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED6"))
     /\ (state.outbox_report["r1"] = "SUCCEEDED6")
     /\ (6 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], !.op_index = [state.op_index EXCEPT !["r1"] = "SUCCEEDED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(6)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED6"))
     /\ (state.outbox_report["r1"] = "SUCCEEDED6")
     /\ ~((6 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED6"))
     /\ ~((state.outbox_report["r1"] = "SUCCEEDED6"))
     /\ (state.outbox_report["r1"] = "FAILED6")
     /\ (6 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], !.op_index = [state.op_index EXCEPT !["r1"] = "FAILED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(6)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED6"))
     /\ ~((state.outbox_report["r1"] = "SUCCEEDED6"))
     /\ (state.outbox_report["r1"] = "FAILED6")
     /\ ~((6 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r1"] # "NONE")
     /\ ~((state.outbox_report["r1"] = "RUNNING1"))
     /\ ~((state.outbox_report["r1"] = "PAUSING2"))
     /\ ~((state.outbox_report["r1"] = "PAUSED3"))
     /\ ~((state.outbox_report["r1"] = "RUNNING4"))
     /\ ~((state.outbox_report["r1"] = "PAUSING5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED5"))
     /\ ~((state.outbox_report["r1"] = "PAUSED6"))
     /\ ~((state.outbox_report["r1"] = "SUCCEEDED6"))
     /\ ~((state.outbox_report["r1"] = "FAILED6"))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

DrainRunToOpOutboxR2 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ (state.outbox_report["r2"] = "RUNNING1")
     /\ (1 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = FALSE], !.op_index = [state.op_index EXCEPT !["r2"] = "RUNNING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(1)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ (state.outbox_report["r2"] = "RUNNING1")
     /\ ~((1 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ (state.outbox_report["r2"] = "PAUSING2")
     /\ (2 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = FALSE], !.op_index = [state.op_index EXCEPT !["r2"] = "PAUSING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(2)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ (state.outbox_report["r2"] = "PAUSING2")
     /\ ~((2 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ (state.outbox_report["r2"] = "PAUSED3")
     /\ (3 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = TRUE], !.op_index = [state.op_index EXCEPT !["r2"] = "PAUSED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(3)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ (state.outbox_report["r2"] = "PAUSED3")
     /\ ~((3 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = TRUE]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ (state.outbox_report["r2"] = "RUNNING4")
     /\ (4 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = FALSE], !.op_index = [state.op_index EXCEPT !["r2"] = "RUNNING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(4)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ (state.outbox_report["r2"] = "RUNNING4")
     /\ ~((4 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ (state.outbox_report["r2"] = "PAUSING5")
     /\ (5 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = FALSE], !.op_index = [state.op_index EXCEPT !["r2"] = "PAUSING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(5)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ (state.outbox_report["r2"] = "PAUSING5")
     /\ ~((5 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ (state.outbox_report["r2"] = "PAUSED5")
     /\ (5 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = TRUE], !.op_index = [state.op_index EXCEPT !["r2"] = "PAUSED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(5)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ (state.outbox_report["r2"] = "PAUSED5")
     /\ ~((5 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = TRUE]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED5"))
     /\ (state.outbox_report["r2"] = "PAUSED6")
     /\ (6 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = TRUE], !.op_index = [state.op_index EXCEPT !["r2"] = "PAUSED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(6)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED5"))
     /\ (state.outbox_report["r2"] = "PAUSED6")
     /\ ~((6 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = TRUE]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED6"))
     /\ (state.outbox_report["r2"] = "SUCCEEDED6")
     /\ (6 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = FALSE], !.op_index = [state.op_index EXCEPT !["r2"] = "SUCCEEDED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(6)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED6"))
     /\ (state.outbox_report["r2"] = "SUCCEEDED6")
     /\ ~((6 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED6"))
     /\ ~((state.outbox_report["r2"] = "SUCCEEDED6"))
     /\ (state.outbox_report["r2"] = "FAILED6")
     /\ (6 > state.op_index_rev["r2"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r2"] = FALSE], !.op_index = [state.op_index EXCEPT !["r2"] = "FAILED"], !.op_index_rev = [state.op_index_rev EXCEPT !["r2"] = ClampMaxOpIndexRev(6)]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED6"))
     /\ ~((state.outbox_report["r2"] = "SUCCEEDED6"))
     /\ (state.outbox_report["r2"] = "FAILED6")
     /\ ~((6 > state.op_index_rev["r2"]))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.outbox_report["r2"] # "NONE")
     /\ ~((state.outbox_report["r2"] = "RUNNING1"))
     /\ ~((state.outbox_report["r2"] = "PAUSING2"))
     /\ ~((state.outbox_report["r2"] = "PAUSED3"))
     /\ ~((state.outbox_report["r2"] = "RUNNING4"))
     /\ ~((state.outbox_report["r2"] = "PAUSING5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED5"))
     /\ ~((state.outbox_report["r2"] = "PAUSED6"))
     /\ ~((state.outbox_report["r2"] = "SUCCEEDED6"))
     /\ ~((state.outbox_report["r2"] = "FAILED6"))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

DrainPriorOutboxR1 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.prior_outbox["r1"] # "NONE")
     /\ (state.prior_outbox["r1"] = "PAUSING2")
     /\ (2 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], !.op_index = [state.op_index EXCEPT !["r1"] = "PAUSING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(2)], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.prior_outbox["r1"] # "NONE")
     /\ (state.prior_outbox["r1"] = "PAUSING2")
     /\ ~((2 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState([state EXCEPT !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.prior_outbox["r1"] # "NONE")
     /\ ~((state.prior_outbox["r1"] = "PAUSING2"))
     /\ (state.prior_outbox["r1"] = "PAUSING5")
     /\ (5 > state.op_index_rev["r1"])
     /\ state' = CanonicalizeState([state EXCEPT !.index_settled = [state.index_settled EXCEPT !["r1"] = FALSE], !.op_index = [state.op_index EXCEPT !["r1"] = "PAUSING"], !.op_index_rev = [state.op_index_rev EXCEPT !["r1"] = ClampMaxOpIndexRev(5)], !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.prior_outbox["r1"] # "NONE")
     /\ ~((state.prior_outbox["r1"] = "PAUSING2"))
     /\ (state.prior_outbox["r1"] = "PAUSING5")
     /\ ~((5 > state.op_index_rev["r1"]))
     /\ state' = CanonicalizeState([state EXCEPT !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.prior_outbox["r1"] # "NONE")
     /\ ~((state.prior_outbox["r1"] = "PAUSING2"))
     /\ ~((state.prior_outbox["r1"] = "PAUSING5"))
     /\ state' = CanonicalizeState([state EXCEPT !.prior_outbox = [state.prior_outbox EXCEPT !["r1"] = "NONE"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ReconcileRedriveR1 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] = "NONE")
     /\ (state.pending_intent["r1"] # "NONE")
     /\ (state.applied_epoch["r1"] < state.global_epoch)
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ (state.pending_intent["r1"] = "PAUSE")
     /\ (state.global_epoch = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE1"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] = "NONE")
     /\ (state.pending_intent["r1"] # "NONE")
     /\ (state.applied_epoch["r1"] < state.global_epoch)
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ (state.pending_intent["r1"] = "PAUSE")
     /\ ~((state.global_epoch = 1))
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "PAUSE3"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] = "NONE")
     /\ (state.pending_intent["r1"] # "NONE")
     /\ (state.applied_epoch["r1"] < state.global_epoch)
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ ~((state.pending_intent["r1"] = "PAUSE"))
     /\ (state.pending_intent["r1"] = "ESTOP")
     /\ (state.global_epoch = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP1"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] = "NONE")
     /\ (state.pending_intent["r1"] # "NONE")
     /\ (state.applied_epoch["r1"] < state.global_epoch)
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ ~((state.pending_intent["r1"] = "PAUSE"))
     /\ (state.pending_intent["r1"] = "ESTOP")
     /\ ~((state.global_epoch = 1))
     /\ (state.global_epoch = 2)
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP2"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] = "NONE")
     /\ (state.pending_intent["r1"] # "NONE")
     /\ (state.applied_epoch["r1"] < state.global_epoch)
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ ~((state.pending_intent["r1"] = "PAUSE"))
     /\ (state.pending_intent["r1"] = "ESTOP")
     /\ ~((state.global_epoch = 1))
     /\ ~((state.global_epoch = 2))
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "ESTOP3"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] = "NONE")
     /\ (state.pending_intent["r1"] # "NONE")
     /\ (state.applied_epoch["r1"] < state.global_epoch)
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ ~((state.pending_intent["r1"] = "PAUSE"))
     /\ ~((state.pending_intent["r1"] = "ESTOP"))
     /\ (state.pending_intent["r1"] = "RESUME")
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r1"] = "RESUME2"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r1"] = "NONE")
     /\ (state.pending_intent["r1"] # "NONE")
     /\ (state.applied_epoch["r1"] < state.global_epoch)
     /\ ((state.run_status["r1"] # "SUCCEEDED") /\ (state.run_status["r1"] # "FAILED"))
     /\ ~((state.pending_intent["r1"] = "PAUSE"))
     /\ ~((state.pending_intent["r1"] = "ESTOP"))
     /\ ~((state.pending_intent["r1"] = "RESUME"))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ReconcileRedriveR2 ==
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] = "NONE")
     /\ (state.pending_intent["r2"] # "NONE")
     /\ (state.applied_epoch["r2"] < state.global_epoch)
     /\ ((state.run_status["r2"] # "SUCCEEDED") /\ (state.run_status["r2"] # "FAILED"))
     /\ (state.pending_intent["r2"] = "PAUSE")
     /\ (state.global_epoch = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "PAUSE1"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] = "NONE")
     /\ (state.pending_intent["r2"] # "NONE")
     /\ (state.applied_epoch["r2"] < state.global_epoch)
     /\ ((state.run_status["r2"] # "SUCCEEDED") /\ (state.run_status["r2"] # "FAILED"))
     /\ (state.pending_intent["r2"] = "PAUSE")
     /\ ~((state.global_epoch = 1))
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "PAUSE3"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] = "NONE")
     /\ (state.pending_intent["r2"] # "NONE")
     /\ (state.applied_epoch["r2"] < state.global_epoch)
     /\ ((state.run_status["r2"] # "SUCCEEDED") /\ (state.run_status["r2"] # "FAILED"))
     /\ ~((state.pending_intent["r2"] = "PAUSE"))
     /\ (state.pending_intent["r2"] = "ESTOP")
     /\ (state.global_epoch = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "ESTOP1"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] = "NONE")
     /\ (state.pending_intent["r2"] # "NONE")
     /\ (state.applied_epoch["r2"] < state.global_epoch)
     /\ ((state.run_status["r2"] # "SUCCEEDED") /\ (state.run_status["r2"] # "FAILED"))
     /\ ~((state.pending_intent["r2"] = "PAUSE"))
     /\ (state.pending_intent["r2"] = "ESTOP")
     /\ ~((state.global_epoch = 1))
     /\ (state.global_epoch = 2)
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "ESTOP2"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] = "NONE")
     /\ (state.pending_intent["r2"] # "NONE")
     /\ (state.applied_epoch["r2"] < state.global_epoch)
     /\ ((state.run_status["r2"] # "SUCCEEDED") /\ (state.run_status["r2"] # "FAILED"))
     /\ ~((state.pending_intent["r2"] = "PAUSE"))
     /\ (state.pending_intent["r2"] = "ESTOP")
     /\ ~((state.global_epoch = 1))
     /\ ~((state.global_epoch = 2))
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "ESTOP3"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] = "NONE")
     /\ (state.pending_intent["r2"] # "NONE")
     /\ (state.applied_epoch["r2"] < state.global_epoch)
     /\ ((state.run_status["r2"] # "SUCCEEDED") /\ (state.run_status["r2"] # "FAILED"))
     /\ ~((state.pending_intent["r2"] = "PAUSE"))
     /\ ~((state.pending_intent["r2"] = "ESTOP"))
     /\ (state.pending_intent["r2"] = "RESUME")
     /\ state' = CanonicalizeState([state EXCEPT !.op_to_run_cmd = [state.op_to_run_cmd EXCEPT !["r2"] = "RESUME2"]], probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req \in {r \in reminders : r.name = "operator-reconcile"} :
     /\ (state.op_to_run_cmd["r2"] = "NONE")
     /\ (state.pending_intent["r2"] # "NONE")
     /\ (state.applied_epoch["r2"] < state.global_epoch)
     /\ ((state.run_status["r2"] # "SUCCEEDED") /\ (state.run_status["r2"] # "FAILED"))
     /\ ~((state.pending_intent["r2"] = "PAUSE"))
     /\ ~((state.pending_intent["r2"] = "ESTOP"))
     /\ ~((state.pending_intent["r2"] = "RESUME"))
     /\ state' = CanonicalizeState(state, probes, (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]}))
     /\ probes' = probes
     /\ reminders' = (reminders \cup {[name |-> "operator-reconcile", epoch |-> 0]})
     /\ UNCHANGED outbox
     /\ UNCHANGED network

Stutter ==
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
  \/ OperatorAdmitRun
  \/ RunStartDispatch
  \/ GlobalPause
  \/ GlobalEStop
  \/ GlobalResume
  \/ RunFinishTerminal
  \/ CrashRestart
  \/ DeliverOpToRunCmdR1
  \/ DeliverOpToRunCmdR2
  \/ ReplayPriorCmdR1
  \/ RunSettlePausedR1
  \/ RunSettlePausedR2
  \/ DrainRunToOpOutboxR1
  \/ DrainRunToOpOutboxR2
  \/ DrainPriorOutboxR1
  \/ ReconcileRedriveR1
  \/ ReconcileRedriveR2
  \/ Stutter
  \/ PublishHeadOutbox
  \/ \E m \in network : SettleNetworkMsg(m)
  \/ RetryHeadOutbox


Spec == Init /\ [][Next]_vars

Inv_NoAdmissionUnderGlobalLock == (state.admission_violation = "NONE")

Inv_StaleReplayCannotRegressEpoch == ((state.stale_replay_violation = "NONE") /\ (\A qKey1 \in Runs : ((((state.applied_epoch[qKey1] <= state.global_epoch) /\ (((((state.run_status[qKey1] = "PAUSING") /\ (state.outbox_report[qKey1] = "PAUSING2")) /\ (state.applied_epoch[qKey1] < state.global_epoch))) => ((state.pending_intent[qKey1] # "NONE")))) /\ ((((state.run_status[qKey1] = "PAUSING") /\ (state.outbox_report[qKey1] = "PAUSING2"))) => (~(state.index_settled[qKey1])))))))

Inv_TerminalImmutableAcrossGlobalControl == (\A qKey2 \in Runs : (((((state.run_status[qKey2] = "SUCCEEDED") \/ (state.run_status[qKey2] = "FAILED"))) => ((((state.terminal_outcome[qKey2] = state.run_status[qKey2]) /\ (state.pending_intent[qKey2] = "NONE")) /\ (state.queued_resume_epoch[qKey2] = 0))))))

Inv_IndexRevMonotonic == ((\A qKey3 \in Runs : (((state.index_settled[qKey3]) => (((state.op_index_rev[qKey3] >= 3) /\ (state.op_index[qKey3] = "PAUSED")))))) /\ (\A qKey4 \in Runs : (((((((state.op_index_rev[qKey4] = 1)) => ((state.op_index[qKey4] = "RUNNING"))) /\ (((state.op_index_rev[qKey4] = 2)) => ((state.op_index[qKey4] = "PAUSING")))) /\ (((state.op_index_rev[qKey4] = 3)) => ((state.op_index[qKey4] = "PAUSED")))) /\ (((state.op_index_rev[qKey4] = 4)) => ((state.op_index[qKey4] = "RUNNING")))))))

Inv_EStopSupersedesQueuedResume == (\A qKey5 \in Runs : ((((state.global_mode = "ESTOP")) => ((state.queued_resume_epoch[qKey5] = 0)))))

====
