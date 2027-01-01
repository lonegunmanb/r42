package eventjournal

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"

	"github.com/lonegunmanb/sofa/nib/actorrt"

	"github.com/lonegunmanb/r42/internal/actor/eventjournal/domain"
)

var packageTestCleanup = func() {}

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.Cleanup(func(exitCode int) {
		packageTestCleanup()
		os.Exit(exitCode)
	}))
}

func newEventJournalTestActor(t *testing.T) (*EventJournalActor, *actorrt.MemHarness) {
	t.Helper()
	harness := actorrt.NewMemHarness()
	actor := NewEventJournalActor("global", actorrt.Config[EventJournalCtrl, EventJournalDomain]{}, NewEventJournalLogic())
	actor.SetStateManager(harness.StateManager())
	return actor, harness
}

func appendTestEvent(t *testing.T, actor *EventJournalActor, eventID string, ts, now int64) *AppendEventResp {
	t.Helper()
	resp, err := actor.AppendEvent(t.Context(), AppendEventRequest{
		EventID:       eventID,
		Name:          "r42.run.started",
		RunID:         "run-1",
		NodeAddr:      "node-1",
		TimestampUnix: ts,
		Data:          `{"event":"` + eventID + `"}`,
		NowUnix:       now,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	return resp
}

func TestEventJournalActor_InitAppendDedupReloadAndControlSize(t *testing.T) {
	t.Parallel()

	actor, harness := newEventJournalTestActor(t)
	ctx := t.Context()

	_, err := actor.AppendEvent(ctx, AppendEventRequest{EventID: "before-init"})
	require.ErrorIs(t, err, actorrt.ErrGuardRejected, "append before InitJournal must be rejected")

	initAck, err := actor.InitJournal(ctx, InitJournalRequest{RingCap: domain.DefaultRingCap})
	require.NoError(t, err)
	require.NotNil(t, initAck)
	assert.Equal(t, 1, initAck.JournalEpoch)
	assert.Equal(t, domain.DefaultRingCap, initAck.RingCap)

	first := appendTestEvent(t, actor, "event-1", 1000, 1000)
	assert.Equal(t, 1, first.Seq)
	assert.Equal(t, "v1:1:1", first.Cursor)
	assert.Equal(t, domain.AppendNewStored, first.Outcome)
	assert.Equal(t, 1, first.JournalEpoch)

	duplicate := appendTestEvent(t, actor, "event-1", 2000, 2000)
	assert.Equal(t, 1, duplicate.Seq)
	assert.Equal(t, "v1:1:1", duplicate.Cursor)
	assert.Equal(t, domain.AppendDuplicate, duplicate.Outcome)

	for i := 2; i <= 20; i++ {
		resp := appendTestEvent(t, actor, "event-"+itoa(i), int64(1000+i), 1000)
		assert.Equal(t, i, resp.Seq)
	}

	tail, err := actor.QueryEvents(ctx, QueryEventsRequest{Cursor: "", MaxEvents: 10, NowUnix: 2000})
	require.NoError(t, err)
	assert.Empty(t, tail.Events)
	assert.Equal(t, "v1:1:20", tail.Cursor)
	assert.False(t, tail.HasMore)
	assert.False(t, tail.Truncated)

	page, err := actor.QueryEvents(ctx, QueryEventsRequest{Cursor: "v1:1:0", MaxEvents: 5, NowUnix: 2000})
	require.NoError(t, err)
	require.Len(t, page.Events, 5)
	assert.Equal(t, 1, page.Events[0].Seq)
	assert.Equal(t, 5, page.Events[4].Seq)
	assert.Equal(t, "v1:1:5", page.Cursor)
	assert.True(t, page.HasMore)

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[EventJournalCtrl, EventJournalDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, 1, env.Control.JournalEpoch)
	assert.Equal(t, domain.DefaultRingCap, env.Control.RingCap)
	assert.Equal(t, 20, env.Control.NextSeq)
	assert.Equal(t, 1, env.Control.OldestSeq)
	assert.Equal(t, 20, env.Control.RetainedCount)
	assert.False(t, env.Control.RingOverflowed)
	assert.False(t, env.Control.WindowInconsistent)
	assert.Equal(t, 1, env.Domain.JournalEpoch)
	assert.Equal(t, 20, env.Domain.NextSeq)
	assert.Len(t, env.Domain.Entries, 20)
	assert.Len(t, env.Domain.RecentDedup, 20)
	require.NoError(t, CheckInvariants(env.Control))

	controlJSON, err := json.Marshal(env.Control)
	require.NoError(t, err)
	assert.Less(t, len(controlJSON), 512, "PersistedEnvelope.Control must stay O(1) regardless of retained event count")
	assert.NotContains(t, string(controlJSON), "event-", "control projection must never leak per-EventID state")

	reloaded := NewEventJournalActor("global", actorrt.Config[EventJournalCtrl, EventJournalDomain]{}, NewEventJournalLogic())
	reloaded.SetStateManager(cold)

	reloadedPage, err := reloaded.QueryEvents(ctx, QueryEventsRequest{Cursor: "v1:1:19", MaxEvents: 10, NowUnix: 3000})
	require.NoError(t, err)
	require.Len(t, reloadedPage.Events, 1)
	assert.Equal(t, 20, reloadedPage.Events[0].Seq)
	assert.Equal(t, "v1:1:20", reloadedPage.Cursor)
	assert.False(t, reloadedPage.Truncated)

	replayed := appendTestEvent(t, reloaded, "event-20", 4000, 4000)
	assert.Equal(t, 20, replayed.Seq)
	assert.Equal(t, domain.AppendDuplicate, replayed.Outcome)

	next := appendTestEvent(t, reloaded, "event-21", 4001, 4001)
	assert.Equal(t, 21, next.Seq)
	assert.Equal(t, domain.AppendNewStored, next.Outcome)
}

func TestEventJournalActor_EvictionPruneEpochGapAndInvariants(t *testing.T) {
	t.Parallel()

	actor, harness := newEventJournalTestActor(t)
	ctx := t.Context()
	_, err := actor.InitJournal(ctx, InitJournalRequest{RingCap: 2})
	require.NoError(t, err)

	assert.Equal(t, domain.AppendNewStored, appendTestEvent(t, actor, "evict-1", 100, 100).Outcome)
	assert.Equal(t, domain.AppendNewStored, appendTestEvent(t, actor, "evict-2", 101, 101).Outcome)
	third := appendTestEvent(t, actor, "evict-3", 102, 102)
	assert.Equal(t, domain.AppendNewEvicted, third.Outcome)
	assert.Equal(t, 3, third.Seq)

	gap, err := actor.QueryEvents(ctx, QueryEventsRequest{Cursor: "v1:1:0", MaxEvents: 10, NowUnix: 200})
	require.NoError(t, err)
	assert.True(t, gap.Truncated)
	assert.Empty(t, gap.Events)
	assert.Equal(t, "v1:1:3", gap.Cursor)

	live, err := actor.QueryEvents(ctx, QueryEventsRequest{Cursor: "v1:1:1", MaxEvents: 10, NowUnix: 200})
	require.NoError(t, err)
	assert.False(t, live.Truncated)
	require.Len(t, live.Events, 2)
	assert.Equal(t, []int{2, 3}, []int{live.Events[0].Seq, live.Events[1].Seq})

	prune1, err := actor.PruneExpired(ctx, PruneExpiredRequest{NowUnix: 102 + domain.MaxJournalAgeSec})
	require.NoError(t, err)
	assert.Equal(t, domain.PruneOneRemaining, prune1.Outcome)
	assert.Equal(t, 1, prune1.Remaining)
	assert.Equal(t, 3, prune1.OldestSeq)
	assert.Equal(t, 3, prune1.NextSeq)

	prune2, err := actor.PruneExpired(ctx, PruneExpiredRequest{NowUnix: 102 + domain.MaxJournalAgeSec + 1})
	require.NoError(t, err)
	assert.Equal(t, domain.PruneEmptied, prune2.Outcome)
	assert.Zero(t, prune2.Remaining)
	assert.Zero(t, prune2.OldestSeq)
	assert.Equal(t, 3, prune2.NextSeq)

	afterPrune := appendTestEvent(t, actor, "evict-4", 200, 200)
	assert.Equal(t, 4, afterPrune.Seq)
	assert.Equal(t, domain.AppendNewStored, afterPrune.Outcome)

	epochAck, err := actor.BumpEpoch(ctx, BumpEpochRequest{NowUnix: 201})
	require.NoError(t, err)
	require.NotNil(t, epochAck)
	assert.Equal(t, 2, epochAck.JournalEpoch)

	stale, err := actor.QueryEvents(ctx, QueryEventsRequest{Cursor: "v1:1:3", MaxEvents: 10, NowUnix: 300})
	require.NoError(t, err)
	assert.True(t, stale.Truncated)
	assert.Equal(t, 2, stale.JournalEpoch)
	assert.Equal(t, "v1:2:4", stale.Cursor)

	prunedGap, err := actor.QueryEvents(ctx, QueryEventsRequest{Cursor: "v1:2:0", MaxEvents: 10, NowUnix: 300})
	require.NoError(t, err)
	assert.True(t, prunedGap.Truncated, "a cursor before the retained window is a gap even in the new epoch")

	fresh, err := actor.QueryEvents(ctx, QueryEventsRequest{Cursor: "v1:2:3", MaxEvents: 10, NowUnix: 300})
	require.NoError(t, err)
	assert.False(t, fresh.Truncated)
	require.Len(t, fresh.Events, 1)
	assert.Equal(t, 4, fresh.Events[0].Seq)

	var env actorrt.PersistedEnvelope[EventJournalCtrl, EventJournalDomain]
	require.NoError(t, harness.StateManager().Get(ctx, actorrt.KeyActorEnvelope, &env))
	require.NoError(t, CheckInvariants(env.Control))
}

func TestEventJournalActor_FailedSaveLeavesNoDirtyState(t *testing.T) {
	t.Parallel()

	actor, harness := newEventJournalTestActor(t)
	ctx := t.Context()
	_, err := actor.InitJournal(ctx, InitJournalRequest{RingCap: 4})
	require.NoError(t, err)
	first := appendTestEvent(t, actor, "stable-1", 100, 100)
	assert.Equal(t, 1, first.Seq)

	harness.StateManager().FailNextSave = true
	_, err = actor.AppendEvent(ctx, AppendEventRequest{
		EventID:       "uncommitted-2",
		Name:          "r42.run.failed",
		TimestampUnix: 101,
		NowUnix:       101,
	})
	require.Error(t, err)

	afterFailure, err := actor.QueryEvents(ctx, QueryEventsRequest{Cursor: "v1:1:0", MaxEvents: 10, NowUnix: 200})
	require.NoError(t, err)
	require.Len(t, afterFailure.Events, 1)
	assert.Equal(t, "stable-1", afterFailure.Events[0].EventID)
	assert.Equal(t, "v1:1:1", afterFailure.Cursor, "a failed save must not expose an advanced sequence")

	duplicate := appendTestEvent(t, actor, "stable-1", 102, 102)
	assert.Equal(t, 1, duplicate.Seq)
	assert.Equal(t, domain.AppendDuplicate, duplicate.Outcome)

	harness.StateManager().FailNextSave = true
	_, err = actor.AppendEvent(ctx, AppendEventRequest{
		EventID:       "uncommitted-3",
		Name:          "r42.run.failed",
		TimestampUnix: 103,
		NowUnix:       103,
	})
	require.Error(t, err)

	retry := appendTestEvent(t, actor, "committed-2", 104, 104)
	assert.Equal(t, 2, retry.Seq, "the sequence must continue from the last committed value")
	assert.Equal(t, domain.AppendNewStored, retry.Outcome)

	_, err = actor.AppendEvent(ctx, AppendEventRequest{EventID: "", Name: "r42.run.empty", NowUnix: 105})
	require.ErrorIs(t, err, domain.ErrEmptyEventID)

	cold := harness.StateManager().SimulateDeactivate()
	var env actorrt.PersistedEnvelope[EventJournalCtrl, EventJournalDomain]
	require.NoError(t, cold.Get(ctx, actorrt.KeyActorEnvelope, &env))
	assert.Equal(t, 2, env.Control.NextSeq)
	assert.Equal(t, 2, env.Control.RetainedCount)
	assert.Equal(t, 1, env.Control.OldestSeq)
	assert.Len(t, env.Domain.Entries, 2)
	assert.NotContains(t, env.Domain.RecentDedup, "uncommitted-2")
	assert.NotContains(t, env.Domain.RecentDedup, "uncommitted-3")
	require.NoError(t, CheckInvariants(env.Control))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
