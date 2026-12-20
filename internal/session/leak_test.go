package session

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// flusherFrame names the activity flusher in a goroutine stack.
const flusherFrame = "session.(*activity).run("

// liveFlushers counts goroutines running the activity flusher, waiting up
// to wait for them to end.
func liveFlushers(wait time.Duration) int {
	deadline := time.Now().Add(wait)
	for {
		buf := make([]byte, 1<<20)
		for {
			n := runtime.Stack(buf, true)
			if n < len(buf) {
				buf = buf[:n]
				break
			}
			buf = make([]byte, 2*len(buf))
		}
		n := strings.Count(string(buf), flusherFrame)
		if n == 0 || time.Now().After(deadline) {
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestMain fails the package if any activity flusher outlives the tests:
// every test server must be closed (Server.Close) by its owner.
func TestMain(m *testing.M) {
	code := m.Run()
	if n := liveFlushers(2 * time.Second); n > 0 && code == 0 {
		fmt.Fprintf(os.Stderr, "FAIL: %d session activity flusher(s) outlived their test servers\n", n)
		code = 1
	}
	os.Exit(code)
}

// TestNoFlusherOutlivesClosedServer: each of three test servers has exactly
// one activity flusher while it is up, and none once Server.Close and
// Service.Close have returned. The count is the service's own
// (Service.flushing): a process-wide goroutine dump cannot say whether this
// server's flusher goroutine has been scheduled yet, and sees the other
// subtests' goroutines. TestMain still dumps goroutines once, after every
// test, to catch a flusher that belongs to no counted service.
func TestNoFlusherOutlivesClosedServer(t *testing.T) {
	for i := 0; i < 3; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			e := newEnv(t)
			e.signIn()
			if n := e.svc.flushing.Load(); n != 1 {
				t.Fatalf("%d flushers while the server is up, want 1", n)
			}
			e.srv.Close()
			e.svc.Close()
			if n := e.svc.flushing.Load(); n != 0 {
				t.Fatalf("%d flushers after the server and service were closed, want 0", n)
			}
		})
	}
}
