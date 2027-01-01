package domain

// InitJournal initializes an empty journal with the frozen epoch and ring cap.
func InitJournal(state *JournalState, epoch, ringCap int) error {
	if state == nil {
		return ErrInvalidState
	}
	if ringCap < 1 {
		return ErrInvalidRingCap
	}
	*state = JournalState{
		JournalEpoch: epoch,
		RingCap:      ringCap,
		NextSeq:      0,
		Entries:      []Entry{},
		RecentDedup:  map[string]int{},
	}
	return nil
}

// BumpEpoch advances the journal epoch monotonically, fencing stale cursors.
func BumpEpoch(state *JournalState, epoch int) error {
	if state == nil {
		return ErrInvalidState
	}
	if epoch <= state.JournalEpoch {
		return ErrInvalidEpoch
	}
	state.JournalEpoch = epoch
	return nil
}

// AppendOne appends one event with EventID idempotency and bounded-ring eviction.
func AppendOne(state *JournalState, entry Entry, nowUnix int64) (Entry, AppendOutcome, error) {
	if state == nil {
		return Entry{}, "", ErrInvalidState
	}
	if state.RingCap < 1 {
		return Entry{}, "", ErrInvalidRingCap
	}
	if entry.EventID == "" {
		return Entry{}, "", ErrEmptyEventID
	}
	if entry.TimestampUnix == 0 {
		entry.TimestampUnix = nowUnix
	}
	if state.RecentDedup == nil {
		state.RecentDedup = map[string]int{}
	}
	if existingSeq, ok := state.RecentDedup[entry.EventID]; ok {
		for _, retained := range state.Entries {
			if retained.EventID == entry.EventID {
				return retained, AppendDuplicate, nil
			}
		}
		entry.Seq = existingSeq
		return entry, AppendDuplicate, nil
	}

	nextSeq := state.NextSeq + 1
	entry.Seq = nextSeq
	outcome := AppendNewStored
	if len(state.Entries) >= state.RingCap {
		evicted := state.Entries[0]
		delete(state.RecentDedup, evicted.EventID)
		copy(state.Entries, state.Entries[1:])
		state.Entries = state.Entries[:len(state.Entries)-1]
		outcome = AppendNewEvicted
	}
	state.Entries = append(state.Entries, entry)
	state.RecentDedup[entry.EventID] = nextSeq
	state.NextSeq = nextSeq
	return entry, outcome, nil
}

// AppendBatch applies the single-entry contract sequentially and atomically.
func AppendBatch(state *JournalState, entries []Entry, nowUnix int64) ([]Entry, []AppendOutcome, error) {
	if state == nil {
		return nil, nil, ErrInvalidState
	}
	work := state.Clone()
	stored := make([]Entry, len(entries))
	outcomes := make([]AppendOutcome, len(entries))
	for i := range entries {
		entry, outcome, err := AppendOne(&work, entries[i], nowUnix)
		if err != nil {
			return nil, nil, err
		}
		stored[i] = entry
		outcomes[i] = outcome
	}
	*state = work
	return stored, outcomes, nil
}

// PruneOneExpired evicts at most the oldest entry when it exceeds the 72h TTL.
func PruneOneExpired(state *JournalState, nowUnix int64) PruneOutcome {
	if state == nil || len(state.Entries) == 0 {
		return PruneNone
	}
	oldest := state.Entries[0]
	if !isExpired(oldest.TimestampUnix, nowUnix) {
		return PruneNone
	}
	delete(state.RecentDedup, oldest.EventID)
	copy(state.Entries, state.Entries[1:])
	state.Entries = state.Entries[:len(state.Entries)-1]
	if len(state.Entries) == 0 {
		return PruneEmptied
	}
	return PruneOneRemaining
}

// PruneExpired drains every expired entry using the single-step contract.
func PruneExpired(state *JournalState, nowUnix int64) PruneOutcome {
	last := PruneNone
	for {
		outcome := PruneOneExpired(state, nowUnix)
		if outcome == PruneNone {
			return last
		}
		last = outcome
	}
}

// OldestSeq returns the smallest retained sequence, or 0 when the window is empty.
func OldestSeq(state JournalState) int {
	if len(state.Entries) == 0 {
		return 0
	}
	return state.Entries[0].Seq
}

// QueryPage serves one cursor-paged read with an explicit epoch/eviction gap fence.
func QueryPage(state JournalState, cursor string, maxEvents int, nowUnix int64) (QueryEventsResp, error) {
	_ = nowUnix
	limit := normalizeMaxEvents(maxEvents)
	resp := QueryEventsResp{
		Events:       []Entry{},
		JournalEpoch: state.JournalEpoch,
	}
	if cursor == "" {
		resp.Cursor = EncodeCursor(uint64(state.JournalEpoch), uint64(state.NextSeq))
		return resp, nil
	}
	parts, err := DecodeCursor(cursor)
	if err != nil {
		return QueryEventsResp{}, err
	}

	oldestSeq := OldestSeq(state)
	if oldestSeq == 0 {
		oldestSeq = state.NextSeq + 1
	}
	evicted := oldestSeq > 1 && parts.Seq < uint64(oldestSeq-1)
	if parts.Epoch != uint64(state.JournalEpoch) || evicted {
		resp.Truncated = true
		resp.Cursor = EncodeCursor(uint64(state.JournalEpoch), uint64(state.NextSeq))
		return resp, nil
	}

	page := make([]Entry, 0, limit)
	hasMore := false
	for _, entry := range state.Entries {
		if uint64(entry.Seq) <= parts.Seq {
			continue
		}
		if len(page) < limit {
			page = append(page, entry)
			continue
		}
		hasMore = true
		break
	}

	resp.Events = page
	resp.HasMore = hasMore
	if len(page) > 0 {
		resp.Cursor = EncodeCursor(uint64(state.JournalEpoch), uint64(page[len(page)-1].Seq))
		return resp, nil
	}
	cursorSeq := parts.Seq
	if tail := uint64(state.NextSeq); tail < cursorSeq {
		cursorSeq = tail
	}
	resp.Cursor = EncodeCursor(uint64(state.JournalEpoch), cursorSeq)
	return resp, nil
}

func normalizeMaxEvents(maxEvents int) int {
	if maxEvents <= 0 {
		return DefaultMaxEvents
	}
	if maxEvents > MaxPollEvents {
		return MaxPollEvents
	}
	return maxEvents
}

func isExpired(timestampUnix, nowUnix int64) bool {
	return nowUnix > timestampUnix && nowUnix-timestampUnix > MaxJournalAgeSec
}
