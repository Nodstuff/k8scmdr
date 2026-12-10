package build

import (
	"bytes"
	"strings"
	"sync"
	"testing"
)

func TestPrefixedConcurrent(t *testing.T) {
	var out bytes.Buffer
	w := prefixWriter(&out, "> ")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				w.Write([]byte("partial "))
				w.Write([]byte("line\n"))
			}
		})
	}
	wg.Wait()
	if n := strings.Count(out.String(), "\n"); n == 0 {
		t.Fatal("no lines")
	}
}
