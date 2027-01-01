package domain

import (
	crand "crypto/rand"
	"errors"
	"fmt"
	"regexp"
	_ "sync" // want `\[HP001\]`
	t "time"

	_ "github.com/lonegunmanb/sofa/nib/actorrt" // want `\[HP002\]`
	_ "github.com/lonegunmanb/sofa/nib/client"  // want `\[HP002\]`
	_ "github.com/lonegunmanb/sofa/nib/turnrt"  // want `\[HP002\]`
)

var (
	ErrBad     = errors.New("bad")
	ErrWrapped = fmt.Errorf("wrapped")          // want `\[HP003\]`
	compiled   = regexp.MustCompile("compiled") // want `\[HP003\]`
	mutable    = []int{1}                       // want `\[HP003\]`
)

func concurrency(work func()) {
	ch := make(chan int) // want `\[HP001\]`
	go work()            // want `\[HP001\]`
	func() {
		go work() // want `\[HP001\]`
	}()
	ch <- 1  // want `\[HP001\]`
	select { // want `\[HP001\]`
	case <-ch: // want `\[HP001\]`
	default:
	}
}

func nondeterminism() {
	_ = t.Now()                              // want `\[HP004\]`
	_ = t.Tick(t.Nanosecond)                 // want `\[HP004\]`
	_ = t.AfterFunc(t.Nanosecond, func() {}) // want `\[HP004\]`
	var buf [1]byte
	_, _ = crand.Reader.Read(buf[:]) // want `\[HP004\]`
}

func mutateSentinel() {
	ErrBad = nil // want `\[HP003\]`
	_ = &ErrBad  // want `\[HP003\]`
	var errs []error
	for _, ErrBad = range errs { // want `\[HP003\]`
	}
}

type service struct {
	Count int
	Items []string // want `\[HP005\]`
}

func (s *service) update() {
	s.Count = 1  // want `\[HP005\]`
	s.Count++    // want `\[HP005\]`
	_ = &s.Count // want `\[HP005\]`
	var values []int
	for s.Count = range values { // want `\[HP005\]`
	}
}
