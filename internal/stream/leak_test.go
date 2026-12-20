package stream

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// TestMain fails the package if any goroutine running this package's handler
// or hub outlives the tests: every test server must be closed by its owner
// (Server.Close, or the test's own cancel and Close).
func TestMain(m *testing.M) {
	code := m.Run()
	deadline := time.Now().Add(3 * time.Second)
	n := streamGoroutines()
	for n > 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		n = streamGoroutines()
	}
	if n > 0 && code == 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d stream goroutine(s) outlived their test servers\n", n)
		code = 1
	}
	os.Exit(code)
}
