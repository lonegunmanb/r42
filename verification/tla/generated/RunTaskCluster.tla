---- MODULE RunTaskCluster ----
EXTENDS Naturals, FiniteSets

Tasks == {"t1", "t2"}

MaxExecutions == 2
MaxTime == 8
ResultHorizon == 7
SubmitDeadline == 2

\* Declared reply domains: 

VARIABLES Now, phase, status, task_state, task_record, canceled, receipt,
          adopted, acked, notice, executions, reauthorized

vars == <<Now, phase, status, task_state, task_record, canceled, receipt,
          adopted, acked, notice, executions, reauthorized>>

NONE == "none"
Phases == {"UP", "CRASHED"}
Statuses == {"IDLE", "SUBMITTED", "DONE", "CANCELED", "UNKNOWN", "RESULT_UNKNOWN"}
TaskStates == {"IDLE", "SUBMITTED", "RUNNING", "DONE", "CANCELED"}
Receipts == {"none", "SUCCEEDED"}
Notices == {"none", "pending", "lost", "delivered"}

Ops == {"AckTerminal", "CancelTask", "SubmitTask"}
ReplyValues == {"none"}

TypeOK ==
    /\ Now \in 0..MaxTime
    /\ phase \in Phases
    /\ status \in [Tasks -> Statuses]
    /\ task_state \in [Tasks -> TaskStates]
    /\ task_record \in [Tasks -> BOOLEAN]
    /\ canceled \in SUBSET Tasks
    /\ receipt \in [Tasks -> Receipts]
    /\ adopted \in SUBSET Tasks
    /\ acked \in SUBSET Tasks
    /\ notice \in [Tasks -> Notices]
    /\ executions \in [Tasks -> 0..MaxExecutions]
    /\ reauthorized \in SUBSET Tasks

Init ==
    /\ Now = 0
    /\ phase = "UP"
    /\ status = [t \in Tasks |-> "IDLE"]
    /\ task_state = [t \in Tasks |-> "IDLE"]
    /\ task_record = [t \in Tasks |-> FALSE]
    /\ canceled = {}
    /\ receipt = [t \in Tasks |-> "none"]
    /\ adopted = {}
    /\ acked = {}
    /\ notice = [t \in Tasks |-> "none"]
    /\ executions = [t \in Tasks |-> 0]
    /\ reauthorized = {}

\* ---------------------------------------------------------------------------
\* Discrete logical time and the upper Controller.
\* ---------------------------------------------------------------------------

Tick ==
    /\ Now < MaxTime
    /\ Now' = Now + 1
    /\ UNCHANGED <<phase, status, task_state, task_record, canceled, receipt, adopted, acked, notice, executions, reauthorized>>

ControllerSubmitTask(t) ==
    /\ phase = "UP"
    /\ status[t] = "IDLE"
    /\ task_state[t] = "IDLE"
    /\ t \notin canceled
    /\ Now < SubmitDeadline
    /\ status' = [status EXCEPT ![t] = "SUBMITTED"]
    /\ task_state' = [task_state EXCEPT ![t] = "SUBMITTED"]
    /\ reauthorized' = reauthorized \ {t}
    /\ UNCHANGED <<Now, phase, task_record, canceled, receipt, adopted, acked, notice, executions>>

ControllerCancelBeforeSubmit(t) ==
    /\ phase = "UP"
    /\ ~task_record[t]
    /\ status[t] \in {"IDLE", "SUBMITTED"}
    /\ task_state[t] \in {"IDLE", "SUBMITTED"}
    /\ t \notin canceled
    /\ receipt[t] = "none"
    /\ status' = [status EXCEPT ![t] = "CANCELED"]
    /\ task_state' = [task_state EXCEPT ![t] = "CANCELED"]
    /\ canceled' = canceled \cup {t}
    /\ UNCHANGED <<Now, phase, task_record, receipt, adopted, acked, notice, executions, reauthorized>>

ControllerExpirePendingSubmit(t) ==
    /\ status[t] = "SUBMITTED"
    /\ ~task_record[t]
    /\ t \notin canceled
    /\ t \notin reauthorized
    /\ receipt[t] = "none"
    /\ Now >= SubmitDeadline
    /\ status' = [status EXCEPT ![t] = IF Now >= ResultHorizon THEN "RESULT_UNKNOWN" ELSE "UNKNOWN"]
    /\ UNCHANGED <<Now, phase, task_state, task_record, canceled, receipt, adopted, acked, notice, executions, reauthorized>>

ControllerReauthorizeSubmit(t) ==
    /\ phase = "UP"
    /\ status[t] = "UNKNOWN"
    /\ ~task_record[t]
    /\ t \notin canceled
    /\ receipt[t] = "none"
    /\ Now < ResultHorizon
    /\ status' = [status EXCEPT ![t] = "SUBMITTED"]
    /\ task_state' = [task_state EXCEPT ![t] = "SUBMITTED"]
    /\ reauthorized' = reauthorized \cup {t}
    /\ UNCHANGED <<Now, phase, task_record, canceled, receipt, adopted, acked, notice, executions>>

ControllerAckTerminal(t) ==
    /\ phase = "UP"
    /\ t \in adopted
    /\ receipt[t] # "none"
    /\ t \notin acked
    /\ Now < ResultHorizon
    /\ acked' = acked \cup {t}
    /\ UNCHANGED <<Now, phase, status, task_state, task_record, canceled, receipt, adopted, notice, executions, reauthorized>>

ControllerCollectAckedTerminal(t) ==
    /\ phase = "UP"
    /\ t \in acked
    /\ receipt[t] # "none"
    /\ status' = [status EXCEPT ![t] = "DONE"]
    /\ receipt' = [receipt EXCEPT ![t] = "none"]
    /\ adopted' = adopted \ {t}
    /\ UNCHANGED <<Now, phase, task_state, task_record, canceled, acked, notice, executions, reauthorized>>

ControllerCrash ==
    /\ phase = "UP"
    /\ phase' = "CRASHED"
    /\ UNCHANGED <<Now, status, task_state, task_record, canceled, receipt, adopted, acked, notice, executions, reauthorized>>

ControllerRecover ==
    /\ phase = "CRASHED"
    /\ phase' = "UP"
\* Recovery performs the GetTask lookup against the retained terminal receipt:
\* a receipt that is still present means the result is known and must never be
\* reauthorized; a missing receipt before ResultHorizon is the documented
\* NOT_FOUND window in which ReauthorizeSubmit is allowed.
    /\ status' = [t \in Tasks |->
          IF t \in adopted THEN "DONE"
          ELSE IF receipt[t] = "SUCCEEDED" /\ Now < ResultHorizon THEN "DONE"
          ELSE IF status[t] = "SUBMITTED" /\ ~task_record[t] /\ receipt[t] = "none"
                  /\ Now >= SubmitDeadline
              THEN IF Now >= ResultHorizon THEN "RESULT_UNKNOWN" ELSE "UNKNOWN"
          ELSE status[t]]
    /\ notice' = [t \in Tasks |->
          IF notice[t] = "lost" /\ receipt[t] = "SUCCEEDED" /\ Now < ResultHorizon
          THEN "pending" ELSE notice[t]]
    /\ UNCHANGED <<Now, task_state, task_record, canceled, receipt, adopted, acked, executions, reauthorized>>

\* The 7-day path retires an unacked terminal receipt. The lower task record is
\* already gone at completion, so this action is the receipt lookup turning
\* NOT_FOUND. If the upper controller already adopted the result, that durable
\* knowledge survives; otherwise the result is RESULT_UNKNOWN and cannot run.
ControllerExpireLiveRecord(t) ==
    /\ receipt[t] # "none"
    /\ t \notin acked
    /\ Now >= ResultHorizon
    /\ status' = [status EXCEPT ![t] = IF t \in adopted THEN "DONE" ELSE "RESULT_UNKNOWN"]
    /\ receipt' = [receipt EXCEPT ![t] = "none"]
    /\ notice' = [notice EXCEPT ![t] = "none"]
    /\ UNCHANGED <<Now, phase, task_state, task_record, canceled, adopted, acked, executions, reauthorized>>

\* ---------------------------------------------------------------------------
\* Lower TaskActor: creation, execution, completion and notice handling.
\* ---------------------------------------------------------------------------

TaskCreateRecord(t) ==
    /\ status[t] = "SUBMITTED"
    /\ task_state[t] = "SUBMITTED"
    /\ ~task_record[t]
    /\ t \notin canceled
    /\ receipt[t] = "none"
    /\ (t \in reauthorized => Now < ResultHorizon)
    /\ (t \notin reauthorized => Now < SubmitDeadline)
    /\ task_record' = [task_record EXCEPT ![t] = TRUE]
    /\ UNCHANGED <<Now, phase, status, task_state, canceled, receipt, adopted, acked, notice, executions, reauthorized>>

TaskStartExecution(t) ==
    /\ task_state[t] = "SUBMITTED"
    /\ task_record[t]
    /\ t \notin canceled
    /\ receipt[t] = "none"
    /\ executions[t] < MaxExecutions
    /\ task_state' = [task_state EXCEPT ![t] = "RUNNING"]
    /\ executions' = [executions EXCEPT ![t] = executions[t] + 1]
    /\ UNCHANGED <<Now, phase, status, task_record, canceled, receipt, adopted, acked, notice, reauthorized>>

TaskCompleteTask(t) ==
    /\ task_state[t] = "RUNNING"
    /\ t \notin canceled
    /\ receipt[t] = "none"
    /\ task_state' = [task_state EXCEPT ![t] = "DONE"]
    /\ task_record' = [task_record EXCEPT ![t] = FALSE]
    /\ receipt' = [receipt EXCEPT ![t] = "SUCCEEDED"]
    /\ notice' = [notice EXCEPT ![t] = "pending"]
    /\ UNCHANGED <<Now, phase, status, canceled, adopted, acked, executions, reauthorized>>

TaskLoseCompletionNotice(t) ==
    /\ notice[t] = "pending"
    /\ notice' = [notice EXCEPT ![t] = "lost"]
    /\ UNCHANGED <<Now, phase, status, task_state, task_record, canceled, receipt, adopted, acked, executions, reauthorized>>

ControllerDeliverCompletionNotice(t) ==
    /\ phase = "UP"
    /\ notice[t] = "pending"
    /\ receipt[t] = "SUCCEEDED"
    /\ Now < ResultHorizon
    /\ notice' = [notice EXCEPT ![t] = "delivered"]
    /\ adopted' = adopted \cup {t}
    /\ status' = [status EXCEPT ![t] = "DONE"]
    /\ UNCHANGED <<Now, phase, task_state, task_record, canceled, receipt, acked, executions, reauthorized>>

TaskCancelTask(t) ==
    /\ phase = "UP"
    /\ t \notin canceled
    /\ task_state[t] \notin {"DONE", "CANCELED"}
    /\ receipt[t] = "none"
    /\ status' = [status EXCEPT ![t] = "CANCELED"]
    /\ task_state' = [task_state EXCEPT ![t] = "CANCELED"]
    /\ canceled' = canceled \cup {t}
    /\ UNCHANGED <<Now, phase, task_record, receipt, adopted, acked, notice, executions, reauthorized>>

Next ==
    \/ Tick
    \/ \E t \in Tasks : ControllerSubmitTask(t)
    \/ \E t \in Tasks : TaskCreateRecord(t)
    \/ \E t \in Tasks : ControllerCancelBeforeSubmit(t)
    \/ \E t \in Tasks : ControllerExpirePendingSubmit(t)
    \/ \E t \in Tasks : ControllerReauthorizeSubmit(t)
    \/ \E t \in Tasks : TaskStartExecution(t)
    \/ \E t \in Tasks : TaskCompleteTask(t)
    \/ \E t \in Tasks : TaskLoseCompletionNotice(t)
    \/ \E t \in Tasks : ControllerDeliverCompletionNotice(t)
    \/ \E t \in Tasks : ControllerAckTerminal(t)
    \/ \E t \in Tasks : ControllerCollectAckedTerminal(t)
    \/ \E t \in Tasks : TaskCancelTask(t)
    \/ ControllerCrash
    \/ ControllerRecover
    \/ \E t \in Tasks : ControllerExpireLiveRecord(t)

Spec == Init /\ [][Next]_vars

\* Negative control for the §4.3 retention mechanism. The verified Next never
\* drops a completed task's retained TerminalReceipt inside the 7-day window.
\* This fault action does exactly that, so ControllerFaultySpec can reach
\* UNKNOWN, reauthorize the already completed task and violate
\* ClusterInv_NoDuplicateExecutionOnReauthorization. It is deliberately absent
\* from Next.
ControllerLoseTerminalReceipt(t) ==
    /\ phase = "UP"
    /\ receipt[t] = "SUCCEEDED"
    /\ task_state[t] = "DONE"
    /\ t \notin adopted
    /\ t \notin acked
    /\ Now < ResultHorizon
    /\ receipt' = [receipt EXCEPT ![t] = "none"]
    /\ UNCHANGED <<Now, phase, status, task_state, task_record, canceled,
                   adopted, acked, notice, executions, reauthorized>>

ControllerFaultyNext ==
    \/ Next
    \/ \E t \in Tasks : ControllerLoseTerminalReceipt(t)

ControllerFaultySpec == Init /\ [][ControllerFaultyNext]_vars

\* Cancellation is sticky: no action can move a cancelled task back to a live
\* state.
ClusterInv_NoResurrectionAfterCancel ==
    \A t \in Tasks : t \in canceled => (status[t] = "CANCELED" /\ task_state[t] = "CANCELED")

\* The retained TerminalReceipt is what blocks ReauthorizeSubmit after a lost
\* notice or crash. Removing that retention makes recovery record UNKNOWN and
\* reauthorize an already completed task, so executions[t] exceeds one.
ClusterInv_NoDuplicateExecutionOnReauthorization ==
    \A t \in Tasks : executions[t] <= 1

====
