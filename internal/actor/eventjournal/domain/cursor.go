// Package domain implements the deterministic EventJournalActor state core
// without persistence, transport, or runtime dependencies.
package domain

import (
	"errors"
	"maps"
	"strconv"
	"strings"
)

const (
	// DefaultRingCap is the production bounded ring capacity for the global journal.
	DefaultRingCap = 2048
	// MaxJournalAgeSec is the 72h retention window for unpruned events.
	MaxJournalAgeSec = 72 * 3600
	// DefaultMaxEvents is the default page size when a poll omits maxEvents.
	DefaultMaxEvents = 100
	// MaxPollEvents is the hard upper bound on one poll page.
	MaxPollEvents = 500
	// CursorVersion is the wire prefix of every journal cursor.
	CursorVersion = "v1"
)

var (
	// ErrMalformedCursor rejects any cursor that is not a valid v1 cursor.
	ErrMalformedCursor = errors.New("eventjournal: malformed cursor")
	// ErrEmptyEventID rejects an append without an idempotency key.
	ErrEmptyEventID = errors.New("eventjournal: empty event id")
	// ErrInvalidRingCap rejects a non-positive ring capacity.
	ErrInvalidRingCap = errors.New("eventjournal: invalid ring capacity")
	// ErrInvalidState rejects a nil journal state.
	ErrInvalidState = errors.New("eventjournal: invalid state")
	// ErrInvalidEpoch rejects a non-monotonic journal epoch bump.
	ErrInvalidEpoch = errors.New("eventjournal: invalid journal epoch")
)

// Entry is one immutable journal record stored in the bounded ring.
type Entry struct {
	Seq           int
	EventID       string
	Name          string
	RunID         string
	NodeAddr      string
	TimestampUnix int64
	Data          string
}

// JournalState is the persisted domain state of the global event journal.
type JournalState struct {
	JournalEpoch int
	RingCap      int
	NextSeq      int
	Entries      []Entry
	RecentDedup  map[string]int
}

// Clone returns a deep copy so one turn can never alias a previous snapshot.
func (in JournalState) Clone() JournalState {
	out := in
	out.Entries = append([]Entry(nil), in.Entries...)
	out.RecentDedup = make(map[string]int, len(in.RecentDedup))
	maps.Copy(out.RecentDedup, in.RecentDedup)
	return out
}

// CursorParts is the decoded epoch and sequence of a journal cursor.
type CursorParts struct {
	Epoch uint64
	Seq   uint64
}

// AppendOutcome is the finite result of one journal append.
type AppendOutcome string

const (
	// AppendNewStored reports a new event stored in a non-full ring.
	AppendNewStored AppendOutcome = "new_stored"
	// AppendNewEvicted reports a new event stored after evicting the oldest entry.
	AppendNewEvicted AppendOutcome = "new_evicted"
	// AppendDuplicate reports an idempotent replay of a retained EventID.
	AppendDuplicate AppendOutcome = "duplicate"
)

// PruneOutcome is the finite result of one TTL prune step.
type PruneOutcome string

const (
	// PruneNone reports that the oldest entry is still inside the retention window.
	PruneNone PruneOutcome = "none"
	// PruneOneRemaining reports that one expired entry was evicted with entries left.
	PruneOneRemaining PruneOutcome = "one_remaining"
	// PruneEmptied reports that the last retained entry was evicted.
	PruneEmptied PruneOutcome = "emptied"
)

// InitJournalRequest freezes the journal epoch and bounded ring capacity.
type InitJournalRequest struct {
	RingCap int
}

// InitJournalAck reports the initialized journal projection.
type InitJournalAck struct {
	JournalEpoch int
	RingCap      int
}

// AppendEventRequest is the append command for one control-plane event.
type AppendEventRequest struct {
	EventID       string
	Name          string
	RunID         string
	NodeAddr      string
	TimestampUnix int64
	Data          string
	NowUnix       int64
}

// AppendEventResp reports the allocated sequence, cursor, and finite outcome.
type AppendEventResp struct {
	Seq          int
	EventID      string
	Cursor       string
	Outcome      AppendOutcome
	JournalEpoch int
}

// PruneExpiredRequest asks for one TTL eviction step at the injected clock.
type PruneExpiredRequest struct {
	NowUnix int64
}

// PruneExpiredAck reports the prune outcome and resulting window projection.
type PruneExpiredAck struct {
	Outcome      PruneOutcome
	Remaining    int
	OldestSeq    int
	NextSeq      int
	JournalEpoch int
}

// BumpEpochRequest advances the journal epoch to fence stale cursors.
type BumpEpochRequest struct {
	NowUnix int64
}

// BumpEpochAck reports the new journal epoch.
type BumpEpochAck struct {
	JournalEpoch int
}

// QueryEventsRequest asks for one cursor-paged read of the journal.
type QueryEventsRequest struct {
	Cursor    string
	MaxEvents int
	NowUnix   int64
}

// QueryEventsResp reports one page plus gap and continuation fences.
type QueryEventsResp struct {
	Events       []Entry
	Cursor       string
	HasMore      bool
	Truncated    bool
	JournalEpoch int
}

// EncodeCursor renders the canonical v1:<epoch>:<seq> wire cursor.
func EncodeCursor(epoch, seq uint64) string {
	return CursorVersion + ":" + strconv.FormatUint(epoch, 10) + ":" + strconv.FormatUint(seq, 10)
}

// DecodeCursor parses a canonical v1:<epoch>:<seq> cursor without regex or
// fallback: any malformed value returns ErrMalformedCursor.
func DecodeCursor(raw string) (CursorParts, error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 || parts[0] != CursorVersion {
		return CursorParts{}, ErrMalformedCursor
	}
	if !isDecimalDigits(parts[1]) || !isDecimalDigits(parts[2]) {
		return CursorParts{}, ErrMalformedCursor
	}
	epoch, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		return CursorParts{}, ErrMalformedCursor
	}
	seq, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil {
		return CursorParts{}, ErrMalformedCursor
	}
	return CursorParts{Epoch: epoch, Seq: seq}, nil
}

func isDecimalDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}
