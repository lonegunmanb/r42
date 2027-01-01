package domain

import (
	"errors"
	"log/slog"
	"net/url"
	"time"

	_ "github.com/lonegunmanb/sofa/nib/model"
)

var ErrInvalid = errors.New("invalid")

type Snapshot struct {
	Values  []string
	Lookup  map[string]int
	Updated time.Time
}

func (s Snapshot) Len() int {
	return len(s.Values)
}

type nested struct {
	Label string
}

type PureService struct {
	Count  int
	Scale  [2]int
	State  nested
	Logger *slog.Logger
}

func (s *PureService) Describe(input string) (*url.URL, error) {
	if s.Count > 0 {
		return url.Parse(input)
	}
	return nil, nil
}

func after(later, earlier time.Time) bool {
	return later.After(earlier)
}

func advance(now time.Time, duration time.Duration) time.Time {
	return now.Add(duration)
}

func logger(entry *slog.Logger) *slog.Logger {
	return entry
}
