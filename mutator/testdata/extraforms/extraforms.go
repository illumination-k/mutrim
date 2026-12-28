// Package extraforms holds the forms of code external mutants are tried on.
package extraforms

import (
	"io"
	"strings"
	"sync"
)

type color int

const (
	red color = iota
	blue
)

func Locked(mu *sync.RWMutex, n *int) int {
	mu.Lock()
	defer mu.Unlock()
	return *n
}

func Closed(a, b io.Closer) {
	defer b.Close()
	a.Close()
}

func Joined(xs []string) string { return strings.Join(xs, ", ") }

func Case(x int) (y int) {
	switch x {
	case 1:
		y = 1
	case 2:
		y = 2
	}
	return y
}

func Receive(a, b chan int) int {
	select {
	case v := <-a:
		return v
	case v := <-b:
		return -v
	}
}

func Keyed() []string { return []string{red: "r", 5: "x"} }
