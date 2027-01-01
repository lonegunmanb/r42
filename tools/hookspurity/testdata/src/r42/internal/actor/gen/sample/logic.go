package sample

import (
	_ "os" // want `\[HP002\]`
	"time"
)

var cache = []int{1} // want `\[HP003\]`

type Bridge struct {
	Value []string // want `\[HP005\]`
}

type GeneratedBacked struct {
	Items []string // want `\[HP005\]`
}

func (b *Bridge) Tick() {
	go func() {}() // want `\[HP001\]`
	b.Value = nil  // want `\[HP005\]`
	_ = time.Now() // want `\[HP004\]`
}
