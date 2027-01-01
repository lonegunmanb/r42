package domain

import (
	"sync"
	"testing"
	"time"
)

func TestFixtureExempt(t *testing.T) {
	var mu sync.Mutex
	mu.Lock()
	defer mu.Unlock()
	_ = time.Now()
	t.Log("analyzer must skip this test file")
}
