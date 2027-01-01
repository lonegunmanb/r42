---- MODULE Config ----
EXTENDS Naturals, Sequences, FiniteSets

Modes == {"DEV", "CLUSTER"}
Runs == {"r1", "r2"}
Scopes == {"GLOBAL", "PROJECT", "RUN"}
SecretKeys == {"k1", "k2"}

MaxOutbox == 3
MaxRevision == 3

ClampMaxRevision(v) == IF v <= MaxRevision THEN v ELSE MaxRevision

MessageSet == {}

ReminderSet == [name : {}, epoch : 0..0]

VARIABLES state, outbox, network, reminders, probes

vars == <<state, outbox, network, reminders, probes>>

StateSet == [mode : {"UNSET", "DEV", "CLUSTER"}, revision : 0..MaxRevision, secret_present : [SecretKeys -> BOOLEAN], global_var_present : BOOLEAN, global_var_set_once : BOOLEAN, project_var_present : BOOLEAN, project_var_set_once : BOOLEAN, run_scope_present : [Runs -> BOOLEAN], run_scope_deleted : [Runs -> BOOLEAN], last_resolve_mode : {"NONE", "STORED", "DEV_FALLBACK", "DENIED"}]

TypeOK ==
  /\ state \in StateSet
  /\ outbox \in Seq(MessageSet)
  /\ network \subseteq MessageSet
  /\ reminders \subseteq ReminderSet
  /\ probes = {}

Init ==
  /\ state = [mode |-> "UNSET", revision |-> 0, secret_present |-> [k \in SecretKeys |-> FALSE], global_var_present |-> FALSE, global_var_set_once |-> FALSE, project_var_present |-> FALSE, project_var_set_once |-> FALSE, run_scope_present |-> [k \in Runs |-> FALSE], run_scope_deleted |-> [k \in Runs |-> FALSE], last_resolve_mode |-> "NONE"]
  /\ outbox = <<>>
  /\ network = {}
  /\ reminders = {}
  /\ probes = {}

CanonicalizeState(raw, nextProbes, nextReminders) ==
  raw

ConfigureMode ==
  \/ \E req_mode \in Modes :
     /\ (state.mode = "UNSET")
     /\ ((state.mode = "UNSET") /\ (((req_mode = "DEV") \/ (req_mode = "CLUSTER"))))
     /\ state' = CanonicalizeState([state EXCEPT !.mode = req_mode], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

SetSecret ==
  \/ \E req_secret_key \in SecretKeys :
     /\ (state.mode # "UNSET")
     /\ (state.mode # "UNSET")
     /\ state' = CanonicalizeState([state EXCEPT !.revision = ClampMaxRevision((state.revision + 1)), !.secret_present = [state.secret_present EXCEPT ![req_secret_key] = TRUE]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

DeleteSecret ==
  \/ \E req_secret_key \in SecretKeys :
     /\ (state.mode # "UNSET")
     /\ (state.mode # "UNSET")
     /\ state' = CanonicalizeState([state EXCEPT !.secret_present = [state.secret_present EXCEPT ![req_secret_key] = FALSE]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ListSecrets ==
  \/ /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ResolveSecret ==
  \/ \E req_secret_key \in SecretKeys :
     \E req_env_fallback_present \in BOOLEAN :
     /\ (state.mode # "UNSET")
     /\ ((state.mode # "UNSET") /\ state.secret_present[req_secret_key])
     /\ state' = CanonicalizeState([state EXCEPT !.last_resolve_mode = "STORED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_secret_key \in SecretKeys :
     \E req_env_fallback_present \in BOOLEAN :
     /\ (state.mode # "UNSET")
     /\ (((state.mode = "DEV") /\ ~(state.secret_present[req_secret_key])) /\ req_env_fallback_present)
     /\ state' = CanonicalizeState([state EXCEPT !.last_resolve_mode = "DEV_FALLBACK"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_secret_key \in SecretKeys :
     \E req_env_fallback_present \in BOOLEAN :
     /\ (state.mode # "UNSET")
     /\ (((state.mode # "UNSET") /\ ~(state.secret_present[req_secret_key])) /\ (((state.mode = "CLUSTER") \/ ~(req_env_fallback_present))))
     /\ state' = CanonicalizeState([state EXCEPT !.last_resolve_mode = "DENIED"], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

SetVars ==
  \/ \E req_scope \in Scopes :
     \E req_run_id \in Runs :
     /\ (state.mode # "UNSET")
     /\ ((req_scope # "RUN") \/ ~(state.run_scope_deleted[req_run_id]))
     /\ (req_scope = "GLOBAL")
     /\ state' = CanonicalizeState([state EXCEPT !.global_var_present = TRUE, !.global_var_set_once = TRUE, !.revision = ClampMaxRevision((state.revision + 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_scope \in Scopes :
     \E req_run_id \in Runs :
     /\ (state.mode # "UNSET")
     /\ ((req_scope # "RUN") \/ ~(state.run_scope_deleted[req_run_id]))
     /\ ~((req_scope = "GLOBAL"))
     /\ (req_scope = "PROJECT")
     /\ state' = CanonicalizeState([state EXCEPT !.project_var_present = TRUE, !.project_var_set_once = TRUE, !.revision = ClampMaxRevision((state.revision + 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_scope \in Scopes :
     \E req_run_id \in Runs :
     /\ (state.mode # "UNSET")
     /\ ((req_scope # "RUN") \/ ~(state.run_scope_deleted[req_run_id]))
     /\ ~((req_scope = "GLOBAL"))
     /\ ~((req_scope = "PROJECT"))
     /\ (req_scope = "RUN")
     /\ state' = CanonicalizeState([state EXCEPT !.revision = ClampMaxRevision((state.revision + 1)), !.run_scope_present = [state.run_scope_present EXCEPT ![req_run_id] = TRUE]], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ \E req_scope \in Scopes :
     \E req_run_id \in Runs :
     /\ (state.mode # "UNSET")
     /\ ((req_scope # "RUN") \/ ~(state.run_scope_deleted[req_run_id]))
     /\ ~((req_scope = "GLOBAL"))
     /\ ~((req_scope = "PROJECT"))
     /\ ~((req_scope = "RUN"))
     /\ state' = CanonicalizeState([state EXCEPT !.revision = ClampMaxRevision((state.revision + 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

ResolveVars ==
  \/ /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

DeleteRunScope ==
  \/ \E req_run_id \in Runs :
     /\ (state.mode # "UNSET")
     /\ (state.mode # "UNSET")
     /\ state' = CanonicalizeState([state EXCEPT !.run_scope_deleted = [state.run_scope_deleted EXCEPT ![req_run_id] = TRUE], !.run_scope_present = [state.run_scope_present EXCEPT ![req_run_id] = FALSE]], probes, reminders)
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
  \/ ConfigureMode
  \/ SetSecret
  \/ DeleteSecret
  \/ ListSecrets
  \/ ResolveSecret
  \/ SetVars
  \/ ResolveVars
  \/ DeleteRunScope
  \/ PublishHeadOutbox
  \/ \E m \in network : SettleNetworkMsg(m)
  \/ RetryHeadOutbox


Spec == Init /\ [][Next]_vars

Inv_RevisionBounded == ((state.revision >= 0) /\ (state.revision <= 3))

Inv_ClusterNeverUsesDevFallback == (((state.mode = "CLUSTER")) => ((state.last_resolve_mode # "DEV_FALLBACK")))

Inv_DeletedRunHasNoActiveVars == (\A qKey1 \in Runs : (((state.run_scope_deleted[qKey1]) => (~(state.run_scope_present[qKey1])))))

Inv_RunDeletePreservesSharedScopes == (((state.global_var_set_once) => (state.global_var_present)) /\ ((state.project_var_set_once) => (state.project_var_present)))

====
