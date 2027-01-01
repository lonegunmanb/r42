---- MODULE EventJournal ----
EXTENDS Naturals, Sequences, FiniteSets

MaxOutbox == 3
MaxJournalEpoch == 2
MaxNextSeq == 4
MaxOldestSeq == 4
MaxRetainedCount == 3
MaxRingCap == 2

ClampMaxJournalEpoch(v) == IF v <= MaxJournalEpoch THEN v ELSE MaxJournalEpoch
ClampMaxNextSeq(v) == IF v <= MaxNextSeq THEN v ELSE MaxNextSeq
ClampMaxOldestSeq(v) == IF v <= MaxOldestSeq THEN v ELSE MaxOldestSeq
ClampMaxRetainedCount(v) == IF v <= MaxRetainedCount THEN v ELSE MaxRetainedCount
ClampMaxRingCap(v) == IF v <= MaxRingCap THEN v ELSE MaxRingCap

MessageSet == {}

ReminderSet == [name : {}, epoch : 0..MaxJournalEpoch]

VARIABLES state, outbox, network, reminders, probes

vars == <<state, outbox, network, reminders, probes>>

StateSet == [journal_epoch : 0..MaxJournalEpoch, ring_cap : 0..MaxRingCap, next_seq : 0..MaxNextSeq, oldest_seq : 0..MaxOldestSeq, retained_count : 0..MaxRetainedCount, ring_overflowed : BOOLEAN, window_inconsistent : BOOLEAN]

TypeOK ==
  /\ state \in StateSet
  /\ outbox \in Seq(MessageSet)
  /\ network \subseteq MessageSet
  /\ reminders \subseteq ReminderSet
  /\ probes = {}

Init ==
  /\ state = [journal_epoch |-> 0, ring_cap |-> 0, next_seq |-> 0, oldest_seq |-> 0, retained_count |-> 0, ring_overflowed |-> FALSE, window_inconsistent |-> FALSE]
  /\ outbox = <<>>
  /\ network = {}
  /\ reminders = {}
  /\ probes = {}

CanonicalizeState(raw, nextProbes, nextReminders) ==
  raw

InitJournal ==
  \/ \E req_ring_cap \in 0..MaxRingCap :
     /\ ((state.journal_epoch = 0) /\ (req_ring_cap >= 1))
     /\ state' = CanonicalizeState([state EXCEPT !.journal_epoch = ClampMaxJournalEpoch(1), !.ring_cap = ClampMaxRingCap(req_ring_cap)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

AppendEvent ==
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count < state.ring_cap)
     /\ (state.retained_count = 0)
     /\ (ClampMaxRetainedCount(1) > state.ring_cap)
     /\ (((ClampMaxRetainedCount(1) = 0)) # ((ClampMaxOldestSeq(ClampMaxNextSeq((state.next_seq + 1))) = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.oldest_seq = ClampMaxOldestSeq(ClampMaxNextSeq((state.next_seq + 1))), !.retained_count = ClampMaxRetainedCount(1), !.ring_overflowed = TRUE, !.window_inconsistent = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count < state.ring_cap)
     /\ (state.retained_count = 0)
     /\ (ClampMaxRetainedCount(1) > state.ring_cap)
     /\ ~((((ClampMaxRetainedCount(1) = 0)) # ((ClampMaxOldestSeq(ClampMaxNextSeq((state.next_seq + 1))) = 0))))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.oldest_seq = ClampMaxOldestSeq(ClampMaxNextSeq((state.next_seq + 1))), !.retained_count = ClampMaxRetainedCount(1), !.ring_overflowed = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count < state.ring_cap)
     /\ (state.retained_count = 0)
     /\ ~((ClampMaxRetainedCount(1) > state.ring_cap))
     /\ (((ClampMaxRetainedCount(1) = 0)) # ((ClampMaxOldestSeq(ClampMaxNextSeq((state.next_seq + 1))) = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.oldest_seq = ClampMaxOldestSeq(ClampMaxNextSeq((state.next_seq + 1))), !.retained_count = ClampMaxRetainedCount(1), !.window_inconsistent = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count < state.ring_cap)
     /\ (state.retained_count = 0)
     /\ ~((ClampMaxRetainedCount(1) > state.ring_cap))
     /\ ~((((ClampMaxRetainedCount(1) = 0)) # ((ClampMaxOldestSeq(ClampMaxNextSeq((state.next_seq + 1))) = 0))))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.oldest_seq = ClampMaxOldestSeq(ClampMaxNextSeq((state.next_seq + 1))), !.retained_count = ClampMaxRetainedCount(1)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count < state.ring_cap)
     /\ ~((state.retained_count = 0))
     /\ (ClampMaxRetainedCount((state.retained_count + 1)) > state.ring_cap)
     /\ (((ClampMaxRetainedCount((state.retained_count + 1)) = 0)) # ((state.oldest_seq = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.retained_count = ClampMaxRetainedCount((state.retained_count + 1)), !.ring_overflowed = TRUE, !.window_inconsistent = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count < state.ring_cap)
     /\ ~((state.retained_count = 0))
     /\ (ClampMaxRetainedCount((state.retained_count + 1)) > state.ring_cap)
     /\ ~((((ClampMaxRetainedCount((state.retained_count + 1)) = 0)) # ((state.oldest_seq = 0))))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.retained_count = ClampMaxRetainedCount((state.retained_count + 1)), !.ring_overflowed = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count < state.ring_cap)
     /\ ~((state.retained_count = 0))
     /\ ~((ClampMaxRetainedCount((state.retained_count + 1)) > state.ring_cap))
     /\ (((ClampMaxRetainedCount((state.retained_count + 1)) = 0)) # ((state.oldest_seq = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.retained_count = ClampMaxRetainedCount((state.retained_count + 1)), !.window_inconsistent = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count < state.ring_cap)
     /\ ~((state.retained_count = 0))
     /\ ~((ClampMaxRetainedCount((state.retained_count + 1)) > state.ring_cap))
     /\ ~((((ClampMaxRetainedCount((state.retained_count + 1)) = 0)) # ((state.oldest_seq = 0))))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.retained_count = ClampMaxRetainedCount((state.retained_count + 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count >= state.ring_cap)
     /\ (state.retained_count > state.ring_cap)
     /\ (((state.retained_count = 0)) # ((ClampMaxOldestSeq((state.oldest_seq + 1)) = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.oldest_seq = ClampMaxOldestSeq((state.oldest_seq + 1)), !.ring_overflowed = TRUE, !.window_inconsistent = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count >= state.ring_cap)
     /\ (state.retained_count > state.ring_cap)
     /\ ~((((state.retained_count = 0)) # ((ClampMaxOldestSeq((state.oldest_seq + 1)) = 0))))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.oldest_seq = ClampMaxOldestSeq((state.oldest_seq + 1)), !.ring_overflowed = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count >= state.ring_cap)
     /\ ~((state.retained_count > state.ring_cap))
     /\ (((state.retained_count = 0)) # ((ClampMaxOldestSeq((state.oldest_seq + 1)) = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.oldest_seq = ClampMaxOldestSeq((state.oldest_seq + 1)), !.window_inconsistent = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count >= state.ring_cap)
     /\ ~((state.retained_count > state.ring_cap))
     /\ ~((((state.retained_count = 0)) # ((ClampMaxOldestSeq((state.oldest_seq + 1)) = 0))))
     /\ state' = CanonicalizeState([state EXCEPT !.next_seq = ClampMaxNextSeq((state.next_seq + 1)), !.oldest_seq = ClampMaxOldestSeq((state.oldest_seq + 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count > state.ring_cap)
     /\ (((state.retained_count = 0)) # ((state.oldest_seq = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.ring_overflowed = TRUE, !.window_inconsistent = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count > state.ring_cap)
     /\ ~((((state.retained_count = 0)) # ((state.oldest_seq = 0))))
     /\ state' = CanonicalizeState([state EXCEPT !.ring_overflowed = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ ~((state.retained_count > state.ring_cap))
     /\ (((state.retained_count = 0)) # ((state.oldest_seq = 0)))
     /\ state' = CanonicalizeState([state EXCEPT !.window_inconsistent = TRUE], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ ~((state.retained_count > state.ring_cap))
     /\ ~((((state.retained_count = 0)) # ((state.oldest_seq = 0))))
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

PruneExpired ==
  \/ /\ (state.journal_epoch >= 1)
     /\ state' = CanonicalizeState(state, probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count > 1)
     /\ state' = CanonicalizeState([state EXCEPT !.oldest_seq = ClampMaxOldestSeq((state.oldest_seq + 1)), !.retained_count = ClampMaxRetainedCount((state.retained_count - 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network
  \/ /\ (state.journal_epoch >= 1)
     /\ (state.retained_count = 1)
     /\ state' = CanonicalizeState([state EXCEPT !.oldest_seq = ClampMaxOldestSeq(0), !.retained_count = ClampMaxRetainedCount(0)], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

BumpEpoch ==
  \/ /\ (state.journal_epoch >= 1)
     /\ state' = CanonicalizeState([state EXCEPT !.journal_epoch = ClampMaxJournalEpoch((state.journal_epoch + 1))], probes, reminders)
     /\ probes' = probes
     /\ reminders' = reminders
     /\ UNCHANGED outbox
     /\ UNCHANGED network

QueryEvents ==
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
  \/ InitJournal
  \/ AppendEvent
  \/ PruneExpired
  \/ BumpEpoch
  \/ QueryEvents
  \/ PublishHeadOutbox
  \/ \E m \in network : SettleNetworkMsg(m)
  \/ RetryHeadOutbox


Spec == Init /\ [][Next]_vars

Inv_RetainedBoundedByRingCap == (((state.journal_epoch >= 1)) => (((state.retained_count <= state.ring_cap) /\ ~(state.ring_overflowed))))

Inv_OldestNeverExceedsNext == (state.oldest_seq <= state.next_seq)

Inv_RetainedEmptyIffZeroOldest == ((((state.retained_count = 0)) = ((state.oldest_seq = 0))) /\ ~(state.window_inconsistent))

Inv_RetainedNeverExceedsNext == (state.retained_count <= state.next_seq)

Inv_EpochRequiresPositiveCap == (((state.journal_epoch >= 1)) => ((state.ring_cap >= 1)))

====
