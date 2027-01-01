package domain_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/internal/actor/eventjournal/domain"
)

func mustInitJournal(t *testing.T, ringCap int) domain.JournalState {
	t.Helper()
	var state domain.JournalState
	require.NoError(t, domain.InitJournal(&state, 1, ringCap))
	return state
}

func makeEvent(eventID string, ts int64) domain.Entry {
	return domain.Entry{
		EventID:       eventID,
		Name:          "r42.run.started",
		RunID:         "run-1",
		NodeAddr:      "node-1",
		TimestampUnix: ts,
		Data:          `{"event":"` + eventID + `"}`,
	}
}

func TestCursor_EncodeDecode(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "v1:0:0", domain.EncodeCursor(0, 0))
	assert.Equal(t, "v1:2:42", domain.EncodeCursor(2, 42))

	valid := []struct {
		raw  string
		want domain.CursorParts
	}{
		{raw: "v1:0:0", want: domain.CursorParts{Epoch: 0, Seq: 0}},
		{raw: "v1:2:42", want: domain.CursorParts{Epoch: 2, Seq: 42}},
		{raw: "v1:18446744073709551615:7", want: domain.CursorParts{Epoch: ^uint64(0), Seq: 7}},
	}
	for _, tc := range valid {
		parts, err := domain.DecodeCursor(tc.raw)
		require.NoError(t, err, tc.raw)
		assert.Equal(t, tc.want, parts, tc.raw)
	}

	malformed := []string{
		"",
		"v1",
		"v1:1",
		"v1:1:2:3",
		"v2:1:0",
		"v1:abc:1",
		"v1:1:abc",
		"v1:-1:0",
		"v1:1:-2",
		"v1: 1:0",
		"v1:1: 0",
		"v1:+1:0",
		"v1::0",
	}
	for _, raw := range malformed {
		_, err := domain.DecodeCursor(raw)
		require.ErrorIs(t, err, domain.ErrMalformedCursor, raw)
	}
}

func TestInitJournal_ValidatesRingCap(t *testing.T) {
	t.Parallel()

	var state domain.JournalState
	require.ErrorIs(t, domain.InitJournal(&state, 1, 0), domain.ErrInvalidRingCap)
	require.ErrorIs(t, domain.InitJournal(&state, 1, -1), domain.ErrInvalidRingCap)
	assert.Zero(t, state.JournalEpoch)

	require.NoError(t, domain.InitJournal(&state, 1, domain.DefaultRingCap))
	assert.Equal(t, 1, state.JournalEpoch)
	assert.Equal(t, domain.DefaultRingCap, state.RingCap)
	assert.Zero(t, state.NextSeq)
	assert.Empty(t, state.Entries)
	assert.NotNil(t, state.RecentDedup)
}

func TestAppendOne_IdempotencyEvictionAndTimestampInjection(t *testing.T) {
	t.Parallel()

	state := mustInitJournal(t, 3)

	first, outcome, err := domain.AppendOne(&state, makeEvent("e1", 0), 100)
	require.NoError(t, err)
	assert.Equal(t, domain.AppendNewStored, outcome)
	assert.Equal(t, 1, first.Seq)
	assert.Equal(t, int64(100), first.TimestampUnix, "zero timestamp is injected from nowUnix")

	_, outcome, err = domain.AppendOne(&state, makeEvent("e2", 101), 100)
	require.NoError(t, err)
	assert.Equal(t, domain.AppendNewStored, outcome)

	third, outcome, err := domain.AppendOne(&state, makeEvent("e3", 102), 100)
	require.NoError(t, err)
	assert.Equal(t, domain.AppendNewStored, outcome)
	assert.Equal(t, 3, third.Seq)
	assert.Equal(t, 3, state.NextSeq)

	dup, outcome, err := domain.AppendOne(&state, makeEvent("e2", 999), 200)
	require.NoError(t, err)
	assert.Equal(t, domain.AppendDuplicate, outcome)
	assert.Equal(t, 2, dup.Seq)
	assert.Equal(t, 3, state.NextSeq, "duplicate append must not advance NextSeq")
	assert.Len(t, state.Entries, 3)
	assert.Equal(t, int64(101), dup.TimestampUnix, "duplicate returns the originally stored entry")

	fourth, outcome, err := domain.AppendOne(&state, makeEvent("e4", 103), 100)
	require.NoError(t, err)
	assert.Equal(t, domain.AppendNewEvicted, outcome)
	assert.Equal(t, 4, fourth.Seq)
	assert.Equal(t, 4, state.NextSeq)
	require.Len(t, state.Entries, 3)
	assert.Equal(t, []int{2, 3, 4}, []int{state.Entries[0].Seq, state.Entries[1].Seq, state.Entries[2].Seq})
	assert.NotContains(t, state.RecentDedup, "e1")
	assert.Equal(t, 2, state.RecentDedup["e2"])
	assert.Equal(t, 3, state.RecentDedup["e3"])
	assert.Equal(t, 4, state.RecentDedup["e4"])

	replayed, outcome, err := domain.AppendOne(&state, makeEvent("e1", 104), 100)
	require.NoError(t, err)
	assert.Equal(t, domain.AppendNewEvicted, outcome, "an evicted EventID is no longer deduplicated")
	assert.Equal(t, 5, replayed.Seq)
	assert.NotContains(t, state.RecentDedup, "e2")

	before := state.Clone()
	_, _, err = domain.AppendOne(&state, makeEvent("", 105), 100)
	require.ErrorIs(t, err, domain.ErrEmptyEventID)
	assert.Equal(t, before, state, "rejected append must not mutate state")
}

func TestAppendBatch_SequentialDuplicatesAndAtomicFailure(t *testing.T) {
	t.Parallel()

	state := mustInitJournal(t, 4)
	batch := []domain.Entry{
		makeEvent("e1", 100),
		makeEvent("e2", 101),
		makeEvent("e1", 102),
	}

	stored, outcomes, err := domain.AppendBatch(&state, batch, 100)
	require.NoError(t, err)
	require.Len(t, stored, 3)
	assert.Equal(t, []domain.AppendOutcome{
		domain.AppendNewStored,
		domain.AppendNewStored,
		domain.AppendDuplicate,
	}, outcomes)
	assert.Equal(t, 1, stored[0].Seq)
	assert.Equal(t, 2, stored[1].Seq)
	assert.Equal(t, 1, stored[2].Seq)
	assert.Equal(t, 2, state.NextSeq)
	assert.Len(t, state.Entries, 2)

	cross, outcome, err := domain.AppendOne(&state, makeEvent("e2", 103), 100)
	require.NoError(t, err)
	assert.Equal(t, domain.AppendDuplicate, outcome)
	assert.Equal(t, 2, cross.Seq)
	assert.Equal(t, 2, state.NextSeq)

	before := state.Clone()
	_, _, err = domain.AppendBatch(&state, []domain.Entry{
		makeEvent("e3", 104),
		makeEvent("", 105),
	}, 100)
	require.ErrorIs(t, err, domain.ErrEmptyEventID)
	assert.Equal(t, before, state, "a failing batch must not leave partial writes")
}

func TestPruneExpired_TTLBoundaryAndDedupLockstep(t *testing.T) {
	t.Parallel()

	state := mustInitJournal(t, 4)
	for i, eventID := range []string{"e1", "e2", "e3", "e4"} {
		_, outcome, err := domain.AppendOne(&state, makeEvent(eventID, int64(1000+i)), 1000)
		require.NoError(t, err)
		require.Equal(t, domain.AppendNewStored, outcome)
	}

	assert.Equal(t, domain.PruneNone, domain.PruneOneExpired(&state, 1000+domain.MaxJournalAgeSec),
		"exactly 72h old is not yet expired")
	assert.Len(t, state.Entries, 4)

	outcome := domain.PruneOneExpired(&state, 1000+domain.MaxJournalAgeSec+1)
	assert.Equal(t, domain.PruneOneRemaining, outcome)
	require.Len(t, state.Entries, 3)
	assert.Equal(t, 2, state.Entries[0].Seq)
	assert.NotContains(t, state.RecentDedup, "e1")
	assert.Equal(t, 4, state.NextSeq)

	outcome = domain.PruneExpired(&state, 2000+domain.MaxJournalAgeSec+1)
	assert.Equal(t, domain.PruneEmptied, outcome)
	assert.Empty(t, state.Entries)
	assert.Empty(t, state.RecentDedup)
	assert.Zero(t, domain.OldestSeq(state))
	assert.Equal(t, 4, state.NextSeq, "TTL pruning preserves the monotonic sequence")
	assert.Equal(t, domain.PruneNone, domain.PruneExpired(&state, 2000+domain.MaxJournalAgeSec+1))

	next, appendOutcome, err := domain.AppendOne(&state, makeEvent("e5", 5000), 5000)
	require.NoError(t, err)
	assert.Equal(t, domain.AppendNewStored, appendOutcome)
	assert.Equal(t, 5, next.Seq)
}

func TestQueryPage_TailGuidancePaginationAndGapFence(t *testing.T) {
	t.Parallel()

	state := mustInitJournal(t, 5)
	for i := 1; i <= 5; i++ {
		_, outcome, err := domain.AppendOne(&state, makeEvent("e"+string(rune('0'+i)), int64(1000+i)), 1000)
		require.NoError(t, err)
		require.Equal(t, domain.AppendNewStored, outcome)
	}

	tail, err := domain.QueryPage(state, "", 10, 2000)
	require.NoError(t, err)
	assert.Empty(t, tail.Events)
	assert.Equal(t, "v1:1:5", tail.Cursor)
	assert.False(t, tail.HasMore)
	assert.False(t, tail.Truncated)
	assert.Equal(t, 1, tail.JournalEpoch)

	page1, err := domain.QueryPage(state, "v1:1:0", 2, 2000)
	require.NoError(t, err)
	require.Len(t, page1.Events, 2)
	assert.Equal(t, []int{1, 2}, []int{page1.Events[0].Seq, page1.Events[1].Seq})
	assert.Equal(t, "v1:1:2", page1.Cursor)
	assert.True(t, page1.HasMore)
	assert.False(t, page1.Truncated)

	page2, err := domain.QueryPage(state, page1.Cursor, 2, 2000)
	require.NoError(t, err)
	require.Len(t, page2.Events, 2)
	assert.Equal(t, []int{3, 4}, []int{page2.Events[0].Seq, page2.Events[1].Seq})
	assert.Equal(t, "v1:1:4", page2.Cursor)
	assert.True(t, page2.HasMore)
	assert.False(t, page2.Truncated)

	page3, err := domain.QueryPage(state, page2.Cursor, 2, 2000)
	require.NoError(t, err)
	require.Len(t, page3.Events, 1)
	assert.Equal(t, 5, page3.Events[0].Seq)
	assert.Equal(t, "v1:1:5", page3.Cursor)
	assert.False(t, page3.HasMore)

	emptyTail, err := domain.QueryPage(state, "v1:1:5", 2, 2000)
	require.NoError(t, err)
	assert.Empty(t, emptyTail.Events)
	assert.Equal(t, "v1:1:5", emptyTail.Cursor)
	assert.False(t, emptyTail.HasMore)
	assert.False(t, emptyTail.Truncated)

	_, outcome, err := domain.AppendOne(&state, makeEvent("e6", 1006), 1000)
	require.NoError(t, err)
	require.Equal(t, domain.AppendNewEvicted, outcome)

	evictedGap, err := domain.QueryPage(state, "v1:1:0", 2, 2000)
	require.NoError(t, err)
	assert.True(t, evictedGap.Truncated)
	assert.Empty(t, evictedGap.Events)
	assert.Equal(t, "v1:1:6", evictedGap.Cursor, "gap response points at the latest available cursor")
	assert.False(t, evictedGap.HasMore)

	exactEdge, err := domain.QueryPage(state, "v1:1:1", 2, 2000)
	require.NoError(t, err)
	assert.False(t, exactEdge.Truncated, "cursor immediately before the oldest retained event has no gap")
	require.Len(t, exactEdge.Events, 2)
	assert.Equal(t, []int{2, 3}, []int{exactEdge.Events[0].Seq, exactEdge.Events[1].Seq})

	require.NoError(t, domain.BumpEpoch(&state, 2))
	epochGap, err := domain.QueryPage(state, "v1:1:5", 2, 2000)
	require.NoError(t, err)
	assert.True(t, epochGap.Truncated)
	assert.Empty(t, epochGap.Events)
	assert.Equal(t, "v1:2:6", epochGap.Cursor)
	assert.Equal(t, 2, epochGap.JournalEpoch)
}

func TestQueryPage_LimitsAndBoundaryInputs(t *testing.T) {
	t.Parallel()

	state := mustInitJournal(t, domain.MaxPollEvents+10)
	for i := 1; i <= domain.MaxPollEvents+1; i++ {
		_, _, err := domain.AppendOne(&state, makeEvent("bulk-"+itoa(i), int64(1000+i)), 1000)
		require.NoError(t, err)
	}

	defaulted, err := domain.QueryPage(state, "v1:1:0", 0, 2000)
	require.NoError(t, err)
	assert.Len(t, defaulted.Events, domain.DefaultMaxEvents)
	assert.True(t, defaulted.HasMore)

	negative, err := domain.QueryPage(state, "v1:1:0", -5, 2000)
	require.NoError(t, err)
	assert.Len(t, negative.Events, domain.DefaultMaxEvents)

	clamped, err := domain.QueryPage(state, "v1:1:0", domain.MaxPollEvents+100, 2000)
	require.NoError(t, err)
	assert.Len(t, clamped.Events, domain.MaxPollEvents)
	assert.True(t, clamped.HasMore)

	future, err := domain.QueryPage(state, "v1:1:999999", domain.MaxPollEvents, 2000)
	require.NoError(t, err)
	assert.Empty(t, future.Events)
	assert.Equal(t, "v1:1:501", future.Cursor, "future cursors clamp to the current tail")
	assert.False(t, future.HasMore)
	assert.False(t, future.Truncated)

	_, err = domain.QueryPage(state, "v2:1:0", 10, 2000)
	require.ErrorIs(t, err, domain.ErrMalformedCursor)
	_, err = domain.QueryPage(state, "v1:abc:1", 10, 2000)
	require.ErrorIs(t, err, domain.ErrMalformedCursor)
}

func TestEventJournalDomain_Adversarial(t *testing.T) {
	// Probe 1 (sibling operations & full-quota preemption): interleave ring-cap writes,
	// clone isolation, query and prune at the exact production default capacity.
	// Probe 2 (shared key space): duplicate EventIDs inside one batch and across calls.
	// Probe 3 (independent oracle & lifecycle survival): TTL prune clears entries, dedup
	// and oldest-seq together while NextSeq stays monotonic; clone survives further writes.
	// Probe 4 (fault/rollback & fencing): cross-epoch and evicted cursors return explicit gaps.
	// Probe 5 (external boundary): empty EventID, malformed cursors, zero/oversized poll limits.
	t.Parallel()

	t.Run("probe1_ring_cap_and_clone_isolation", func(t *testing.T) {
		t.Parallel()

		state := mustInitJournal(t, domain.DefaultRingCap)
		for i := 1; i <= domain.DefaultRingCap+5; i++ {
			entry := makeEvent("prod-"+string(rune('a'+(i%26)))+"-"+itoa(i), int64(1000+i))
			stored, outcome, err := domain.AppendOne(&state, entry, 1000)
			require.NoError(t, err)
			require.Equal(t, stored.Seq, i)
			if i <= domain.DefaultRingCap {
				require.Equal(t, domain.AppendNewStored, outcome)
			} else {
				require.Equal(t, domain.AppendNewEvicted, outcome)
			}
		}

		require.Len(t, state.Entries, domain.DefaultRingCap)
		assert.Equal(t, 6, state.Entries[0].Seq)
		assert.Equal(t, domain.DefaultRingCap+5, state.Entries[len(state.Entries)-1].Seq)
		assert.Equal(t, domain.DefaultRingCap+5, state.NextSeq)
		assert.Len(t, state.RecentDedup, domain.DefaultRingCap)
		for i := 1; i <= 5; i++ {
			assert.NotContains(t, state.RecentDedup, "prod-"+string(rune('a'+(i%26)))+"-"+itoa(i))
		}
		for i := 6; i <= domain.DefaultRingCap+5; i++ {
			assert.Contains(t, state.RecentDedup, "prod-"+string(rune('a'+(i%26)))+"-"+itoa(i))
		}

		clone := state.Clone()
		_, _, err := domain.AppendOne(&clone, makeEvent("clone-only", 9999), 9999)
		require.NoError(t, err)
		assert.Equal(t, domain.DefaultRingCap+5, state.NextSeq, "mutating a clone must not alias the original")
		assert.Equal(t, domain.DefaultRingCap+6, clone.NextSeq)
		assert.Len(t, clone.Entries, domain.DefaultRingCap)

		page, err := domain.QueryPage(state, "v1:1:5", 100, 1000)
		require.NoError(t, err)
		assert.False(t, page.Truncated)
		require.Len(t, page.Events, 100)
		assert.Equal(t, 6, page.Events[0].Seq)
		assert.Equal(t, 105, page.Events[99].Seq)
	})

	t.Run("probe2_duplicate_event_id_idempotency", func(t *testing.T) {
		t.Parallel()

		state := mustInitJournal(t, 8)
		stored, outcomes, err := domain.AppendBatch(&state, []domain.Entry{
			makeEvent("dup", 100),
			makeEvent("other", 101),
			makeEvent("dup", 102),
		}, 100)
		require.NoError(t, err)
		assert.Equal(t, []domain.AppendOutcome{
			domain.AppendNewStored,
			domain.AppendNewStored,
			domain.AppendDuplicate,
		}, outcomes)
		assert.Equal(t, 1, stored[0].Seq)
		assert.Equal(t, 1, stored[2].Seq)

		for range 3 {
			dup, outcome, appendErr := domain.AppendOne(&state, makeEvent("dup", 500), 500)
			require.NoError(t, appendErr)
			assert.Equal(t, domain.AppendDuplicate, outcome)
			assert.Equal(t, 1, dup.Seq)
		}
		assert.Equal(t, 2, state.NextSeq)
		assert.Len(t, state.Entries, 2)
	})

	t.Run("probe3_ttl_prune_synchronizes_all_windows", func(t *testing.T) {
		t.Parallel()

		state := mustInitJournal(t, 6)
		for i := 1; i <= 4; i++ {
			_, _, err := domain.AppendOne(&state, makeEvent("ttl-"+itoa(i), int64(100+i)), 100)
			require.NoError(t, err)
		}
		outcome := domain.PruneExpired(&state, 104+domain.MaxJournalAgeSec+1)
		assert.Equal(t, domain.PruneEmptied, outcome)
		assert.Empty(t, state.Entries)
		assert.Empty(t, state.RecentDedup)
		assert.Zero(t, domain.OldestSeq(state))
		assert.Equal(t, 4, state.NextSeq)

		next, appendOutcome, err := domain.AppendOne(&state, makeEvent("ttl-5", 9000), 9000)
		require.NoError(t, err)
		assert.Equal(t, domain.AppendNewStored, appendOutcome)
		assert.Equal(t, 5, next.Seq)
		assert.Equal(t, 5, domain.OldestSeq(state))
	})

	t.Run("probe4_gap_fence_never_silent", func(t *testing.T) {
		t.Parallel()

		state := mustInitJournal(t, 2)
		_, _, err := domain.AppendOne(&state, makeEvent("g1", 100), 100)
		require.NoError(t, err)
		_, _, err = domain.AppendOne(&state, makeEvent("g2", 101), 100)
		require.NoError(t, err)
		_, _, err = domain.AppendOne(&state, makeEvent("g3", 102), 100)
		require.NoError(t, err)

		evicted, err := domain.QueryPage(state, "v1:1:0", 10, 200)
		require.NoError(t, err)
		assert.True(t, evicted.Truncated)

		require.NoError(t, domain.BumpEpoch(&state, 2))
		staleEpoch, err := domain.QueryPage(state, "v1:1:2", 10, 200)
		require.NoError(t, err)
		assert.True(t, staleEpoch.Truncated)

		live, err := domain.QueryPage(state, "v1:2:2", 10, 200)
		require.NoError(t, err)
		assert.False(t, live.Truncated)
		require.Len(t, live.Events, 1)
		assert.Equal(t, 3, live.Events[0].Seq)
	})

	t.Run("probe5_boundary_inputs", func(t *testing.T) {
		t.Parallel()

		state := mustInitJournal(t, 2)
		_, _, err := domain.AppendOne(&state, makeEvent("", 100), 100)
		require.ErrorIs(t, err, domain.ErrEmptyEventID)

		_, err = domain.QueryPage(state, "v2:1:0", 10, 200)
		require.ErrorIs(t, err, domain.ErrMalformedCursor)
		_, err = domain.QueryPage(state, "v1:abc:1", 10, 200)
		require.ErrorIs(t, err, domain.ErrMalformedCursor)

		for i := 1; i <= 3; i++ {
			_, _, appendErr := domain.AppendOne(&state, makeEvent("b-"+itoa(i), int64(100+i)), 100)
			require.NoError(t, appendErr)
		}
		zeroLimit, err := domain.QueryPage(state, "v1:1:1", 0, 200)
		require.NoError(t, err)
		assert.False(t, zeroLimit.Truncated)
		assert.Len(t, zeroLimit.Events, 2, "zero maxEvents falls back to the default and ring cap bounds the page")
		assert.False(t, zeroLimit.HasMore)

		largeLimit, err := domain.QueryPage(state, "v1:1:1", domain.MaxPollEvents*10, 200)
		require.NoError(t, err)
		assert.False(t, largeLimit.Truncated)
		assert.Len(t, largeLimit.Events, 2)
	})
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
