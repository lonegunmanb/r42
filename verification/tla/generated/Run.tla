---- MODULE Run ----
EXTENDS Naturals, Sequences, FiniteSets

Nodes == {"n1", "n2"}
Outcomes == {"SUCCEEDED", "FAILED"}
PauseModes == {"COOPERATIVE", "IMMEDIATE"}

MaxOutbox == 3
MaxAttempt == 2
MaxGen == 1

ClampMaxAttempt(v) == IF v <= MaxAttempt THEN v ELSE MaxAttempt
ClampMaxGen(v) == IF v <= MaxGen THEN v ELSE MaxGen

MessageSet == {}

ReminderSet == [name : {}, epoch : 0..0]

VARIABLES state, outbox, network, reminders, probes

vars == <<state, outbox, network, reminders, probes>>

StateSet == [run_status : {"UNSET", "RUNNING", "PAUSING", "PAUSED", "SUCCEEDED", "FAILED"}, fail_fast : BOOLEAN, fail_fast_triggered : BOOLEAN, queued_resume : BOOLEAN, terminal_outcome : {"NONE", "SUCCEEDED", "FAILED"}, node_state : [Nodes -> {"PENDING", "DISPATCHED", "SUCCEEDED", "FAILED"}], node_open : [Nodes -> BOOLEAN], upstream : [Nodes -> {"NONE"}], in_flight : [Nodes -> BOOLEAN], failed : [Nodes -> BOOLEAN], gen : [Nodes -> 0..MaxGen], attempt : [Nodes -> 0..MaxAttempt], ack_pending : [Nodes -> BOOLEAN], stale_callback_accepted : BOOLEAN, illegal_dispatch : BOOLEAN]

TypeOK ==
  /\ state \in StateSet
  /\ outbox \in Seq(MessageSet)
  /\ network \subseteq MessageSet
  /\ reminders \subseteq ReminderSet
  /\ probes = {}

Init ==
  /\ state = [run_status |-> "UNSET", fail_fast |-> FALSE, fail_fast_triggered |-> FALSE, queued_resume |-> FALSE, terminal_outcome |-> "NONE", node_state |-> [k \in Nodes |-> "PENDING"], node_open |-> [k \in Nodes |-> FALSE], upstream |-> [k \in Nodes |-> "NONE"], in_flight |-> [k \in Nodes |-> FALSE], failed |-> [k \in Nodes |-> FALSE], gen |-> [k \in Nodes |-> 0], attempt |-> [k \in Nodes |-> 0], ack_pending |-> [k \in Nodes |-> FALSE], stale_callback_accepted |-> FALSE, illegal_dispatch |-> FALSE]
  /\ outbox = <<>>
  /\ network = {}
  /\ reminders = {}
  /\ probes = {}

CanonicalizeState(raw, nextProbes, nextReminders) ==
  raw

InitRun ==
  \/ \E req_fail_fast \in BOOLEAN :
     /\ (state.run_status = "UNSET")
     /\ state' = CanonicalizeState([state EXCEPT !.fail_fast = req_fail_fast, !.node_open = [nodeID \in Nodes |-> IF TRUE THEN TRUE ELSE state.node_open[nodeID]], !.run_status = "RUNNING"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

DispatchNode ==
  \/ \E req_node_id \in Nodes :
     /\ ((state.run_status = "RUNNING") /\ ~(state.fail_fast_triggered))
     /\ ((state.node_state[req_node_id] = "") \/ (state.node_state[req_node_id] = "PENDING"))
     /\ ((state.run_status # "RUNNING") \/ state.fail_fast_triggered)
     /\ state' = CanonicalizeState([state EXCEPT !.ack_pending = [state.ack_pending EXCEPT ![req_node_id] = FALSE], !.attempt = [state.attempt EXCEPT ![req_node_id] = ClampMaxAttempt((state.attempt[req_node_id] + 1))], !.illegal_dispatch = TRUE, !.in_flight = [state.in_flight EXCEPT ![req_node_id] = TRUE], !.node_state = [state.node_state EXCEPT ![req_node_id] = "DISPATCHED"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_node_id \in Nodes :
     /\ ((state.run_status = "RUNNING") /\ ~(state.fail_fast_triggered))
     /\ ((state.node_state[req_node_id] = "") \/ (state.node_state[req_node_id] = "PENDING"))
     /\ ~(((state.run_status # "RUNNING") \/ state.fail_fast_triggered))
     /\ state' = CanonicalizeState([state EXCEPT !.ack_pending = [state.ack_pending EXCEPT ![req_node_id] = FALSE], !.attempt = [state.attempt EXCEPT ![req_node_id] = ClampMaxAttempt((state.attempt[req_node_id] + 1))], !.in_flight = [state.in_flight EXCEPT ![req_node_id] = TRUE], !.node_state = [state.node_state EXCEPT ![req_node_id] = "DISPATCHED"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

TaskTerminal ==
  \/ \E req_node_id \in Nodes :
     \E req_gen \in 0..MaxGen :
     \E req_attempt \in 0..MaxAttempt :
     \E req_outcome \in Outcomes :
     /\ (state.node_state[req_node_id] = "DISPATCHED")
     /\ ((req_gen = state.gen[req_node_id]) /\ (req_attempt = state.attempt[req_node_id]))
     /\ ((req_gen # state.gen[req_node_id]) \/ (req_attempt # state.attempt[req_node_id]))
     /\ ((req_outcome = "FAILED") /\ state.fail_fast)
     /\ state' = CanonicalizeState([state EXCEPT !.ack_pending = [state.ack_pending EXCEPT ![req_node_id] = TRUE], !.fail_fast_triggered = TRUE, !.failed = [state.failed EXCEPT ![req_node_id] = (req_outcome = "FAILED")], !.in_flight = [state.in_flight EXCEPT ![req_node_id] = FALSE], !.node_open = [nodeID \in Nodes |-> IF (nodeID = req_node_id) THEN FALSE ELSE state.node_open[nodeID]], !.node_state = [state.node_state EXCEPT ![req_node_id] = req_outcome], !.stale_callback_accepted = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_node_id \in Nodes :
     \E req_gen \in 0..MaxGen :
     \E req_attempt \in 0..MaxAttempt :
     \E req_outcome \in Outcomes :
     /\ (state.node_state[req_node_id] = "DISPATCHED")
     /\ ((req_gen = state.gen[req_node_id]) /\ (req_attempt = state.attempt[req_node_id]))
     /\ ((req_gen # state.gen[req_node_id]) \/ (req_attempt # state.attempt[req_node_id]))
     /\ ~(((req_outcome = "FAILED") /\ state.fail_fast))
     /\ state' = CanonicalizeState([state EXCEPT !.ack_pending = [state.ack_pending EXCEPT ![req_node_id] = TRUE], !.failed = [state.failed EXCEPT ![req_node_id] = (req_outcome = "FAILED")], !.in_flight = [state.in_flight EXCEPT ![req_node_id] = FALSE], !.node_open = [nodeID \in Nodes |-> IF (nodeID = req_node_id) THEN FALSE ELSE state.node_open[nodeID]], !.node_state = [state.node_state EXCEPT ![req_node_id] = req_outcome], !.stale_callback_accepted = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_node_id \in Nodes :
     \E req_gen \in 0..MaxGen :
     \E req_attempt \in 0..MaxAttempt :
     \E req_outcome \in Outcomes :
     /\ (state.node_state[req_node_id] = "DISPATCHED")
     /\ ((req_gen = state.gen[req_node_id]) /\ (req_attempt = state.attempt[req_node_id]))
     /\ ~(((req_gen # state.gen[req_node_id]) \/ (req_attempt # state.attempt[req_node_id])))
     /\ ((req_outcome = "FAILED") /\ state.fail_fast)
     /\ state' = CanonicalizeState([state EXCEPT !.ack_pending = [state.ack_pending EXCEPT ![req_node_id] = TRUE], !.fail_fast_triggered = TRUE, !.failed = [state.failed EXCEPT ![req_node_id] = (req_outcome = "FAILED")], !.in_flight = [state.in_flight EXCEPT ![req_node_id] = FALSE], !.node_open = [nodeID \in Nodes |-> IF (nodeID = req_node_id) THEN FALSE ELSE state.node_open[nodeID]], !.node_state = [state.node_state EXCEPT ![req_node_id] = req_outcome]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_node_id \in Nodes :
     \E req_gen \in 0..MaxGen :
     \E req_attempt \in 0..MaxAttempt :
     \E req_outcome \in Outcomes :
     /\ (state.node_state[req_node_id] = "DISPATCHED")
     /\ ((req_gen = state.gen[req_node_id]) /\ (req_attempt = state.attempt[req_node_id]))
     /\ ~(((req_gen # state.gen[req_node_id]) \/ (req_attempt # state.attempt[req_node_id])))
     /\ ~(((req_outcome = "FAILED") /\ state.fail_fast))
     /\ state' = CanonicalizeState([state EXCEPT !.ack_pending = [state.ack_pending EXCEPT ![req_node_id] = TRUE], !.failed = [state.failed EXCEPT ![req_node_id] = (req_outcome = "FAILED")], !.in_flight = [state.in_flight EXCEPT ![req_node_id] = FALSE], !.node_open = [nodeID \in Nodes |-> IF (nodeID = req_node_id) THEN FALSE ELSE state.node_open[nodeID]], !.node_state = [state.node_state EXCEPT ![req_node_id] = req_outcome]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

AckNodeTerminal ==
  \/ \E req_node_id \in Nodes :
     /\ state.ack_pending[req_node_id]
     /\ state' = CanonicalizeState([state EXCEPT !.ack_pending = [state.ack_pending EXCEPT ![req_node_id] = FALSE]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

PauseRun ==
  \/ \E req_pause_mode \in PauseModes :
     /\ (state.run_status = "RUNNING")
     /\ ((req_pause_mode = "IMMEDIATE") \/ (Cardinality({tlaTrueKey \in Nodes : state.in_flight[tlaTrueKey]}) = 0))
     /\ state' = CanonicalizeState([state EXCEPT !.run_status = "PAUSED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_pause_mode \in PauseModes :
     /\ (state.run_status = "RUNNING")
     /\ ~(((req_pause_mode = "IMMEDIATE") \/ (Cardinality({tlaTrueKey \in Nodes : state.in_flight[tlaTrueKey]}) = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.run_status = "PAUSING"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

SettlePause ==
  \/ /\ (state.run_status = "PAUSING")
     /\ (Cardinality({tlaTrueKey \in Nodes : state.in_flight[tlaTrueKey]}) = 0)
     /\ state.queued_resume
     /\ state' = CanonicalizeState([state EXCEPT !.queued_resume = FALSE, !.run_status = "RUNNING"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.run_status = "PAUSING")
     /\ (Cardinality({tlaTrueKey \in Nodes : state.in_flight[tlaTrueKey]}) = 0)
     /\ ~(state.queued_resume)
     /\ state' = CanonicalizeState([state EXCEPT !.run_status = "PAUSED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ResumeRun ==
  \/ /\ ((state.run_status = "PAUSED") \/ (state.run_status = "PAUSING"))
     /\ (state.run_status = "PAUSED")
     /\ state' = CanonicalizeState([state EXCEPT !.run_status = "RUNNING"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((state.run_status = "PAUSED") \/ (state.run_status = "PAUSING"))
     /\ ~((state.run_status = "PAUSED"))
     /\ state' = CanonicalizeState([state EXCEPT !.queued_resume = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

RerunNode ==
  \/ \E req_node_id \in Nodes :
     /\ ((((state.run_status = "RUNNING") \/ (state.run_status = "PAUSED"))) /\ ~(state.fail_fast_triggered))
     /\ ((((state.node_state[req_node_id] = "SUCCEEDED") \/ (state.node_state[req_node_id] = "FAILED"))) /\ ~(state.ack_pending[req_node_id]))
     /\ state' = CanonicalizeState([state EXCEPT !.attempt = [state.attempt EXCEPT ![req_node_id] = ClampMaxAttempt(0)], !.failed = [state.failed EXCEPT ![req_node_id] = FALSE], !.gen = [state.gen EXCEPT ![req_node_id] = ClampMaxGen((state.gen[req_node_id] + 1))], !.node_open = [nodeID \in Nodes |-> IF (nodeID = req_node_id) THEN TRUE ELSE state.node_open[nodeID]], !.node_state = [state.node_state EXCEPT ![req_node_id] = "PENDING"]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

FinishRun ==
  \/ /\ ((((state.run_status = "RUNNING") /\ (Cardinality({tlaTrueKey \in Nodes : state.in_flight[tlaTrueKey]}) = 0)) /\ (Cardinality({tlaTrueKey \in Nodes : state.ack_pending[tlaTrueKey]}) = 0)) /\ ((state.fail_fast_triggered \/ (Cardinality({tlaTrueKey \in Nodes : state.node_open[tlaTrueKey]}) = 0))))
     /\ (state.fail_fast_triggered \/ (Cardinality({tlaTrueKey \in Nodes : state.failed[tlaTrueKey]}) > 0))
     /\ state' = CanonicalizeState([state EXCEPT !.run_status = "FAILED", !.terminal_outcome = "FAILED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ ((((state.run_status = "RUNNING") /\ (Cardinality({tlaTrueKey \in Nodes : state.in_flight[tlaTrueKey]}) = 0)) /\ (Cardinality({tlaTrueKey \in Nodes : state.ack_pending[tlaTrueKey]}) = 0)) /\ ((state.fail_fast_triggered \/ (Cardinality({tlaTrueKey \in Nodes : state.node_open[tlaTrueKey]}) = 0))))
     /\ ~((state.fail_fast_triggered \/ (Cardinality({tlaTrueKey \in Nodes : state.failed[tlaTrueKey]}) > 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.run_status = "SUCCEEDED", !.terminal_outcome = "SUCCEEDED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

GetRunState ==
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
  \/ InitRun
  \/ DispatchNode
  \/ TaskTerminal
  \/ AckNodeTerminal
  \/ PauseRun
  \/ SettlePause
  \/ ResumeRun
  \/ RerunNode
  \/ FinishRun
  \/ GetRunState
  \/ PublishHeadOutbox
  \/ \E m \in network : SettleNetworkMsg(m)
  \/ RetryHeadOutbox


Spec == Init /\ [][Next]_vars

Inv_TerminalRunImmutable == ((((state.terminal_outcome # "") /\ (state.terminal_outcome # "NONE"))) => ((state.run_status = state.terminal_outcome)))

Inv_TerminalRunNoPendingAck == ((((state.run_status = "SUCCEEDED") \/ (state.run_status = "FAILED"))) => ((\A qKey1 \in Nodes : (~(state.ack_pending[qKey1])))))

Inv_AckPendingOnlyOnTerminalNode == (\A qKey2 \in Nodes : (((state.ack_pending[qKey2]) => (((state.node_state[qKey2] = "SUCCEEDED") \/ (state.node_state[qKey2] = "FAILED"))))))

Inv_NoStaleCallbackAccepted == ~(state.stale_callback_accepted)

Inv_NoIllegalDispatch == ~(state.illegal_dispatch)

====
