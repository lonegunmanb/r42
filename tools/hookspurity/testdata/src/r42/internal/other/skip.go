package other

import (
	"os"
	"sync"
	"time"
)

func skipped() {
	var mu sync.Mutex
	mu.Lock()
	mu.Unlock()
	_, _ = os.Open("ignored")
	_ = time.Now()
}
