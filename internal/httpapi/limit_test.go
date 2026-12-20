package httpapi

import (
	"net/http"
	"testing"
)

// TestHeldLimiterKeepsPlacesForIdentities: the callers without an identity
// (static tier tokens) take at most HeldTotal - HeldForIdentities places
// together; a signed-in person and a machine-bound token still get one, and a
// place given back is the crowd's again.
func TestHeldLimiterKeepsPlacesForIdentities(t *testing.T) {
	l := NewHeldLimiter()
	n := 0
	for {
		status, _ := l.Acquire("")
		if status != 0 {
			if status != http.StatusServiceUnavailable {
				t.Fatalf("the crowd refused with %d, want 503", status)
			}
			break
		}
		if n++; n > HeldTotal {
			t.Fatal("the crowd took more than the total")
		}
	}
	if want := HeldTotal - HeldForIdentities; n != want {
		t.Fatalf("callers without an identity took %d places, want %d", n, want)
	}
	for _, key := range []string{"human:s1", "machine:m1"} {
		if status, msg := l.Acquire(key); status != 0 {
			t.Fatalf("%s refused (%d %s) while the crowd held its part", key, status, msg)
		}
	}
	l.Release("")
	if status, _ := l.Acquire(""); status != 0 {
		t.Fatalf("a place the crowd gave back was refused: %d", status)
	}
	if HeldForIdentities < HeldPerIdentity || HeldForIdentities >= HeldTotal {
		t.Fatalf("HeldForIdentities %d is not between one identity's share and the total", HeldForIdentities)
	}
}

// TestNewLimiterReservesNothing: a Limiter made with NewLimiter lets the crowd
// take every place, as the tests that use small bounds expect.
func TestNewLimiterReservesNothing(t *testing.T) {
	l := NewLimiter(2, 1)
	for i := 0; i < 2; i++ {
		if status, _ := l.Acquire(""); status != 0 {
			t.Fatalf("place %d refused: %d", i+1, status)
		}
	}
	if status, _ := l.Acquire("human:s1"); status != http.StatusServiceUnavailable {
		t.Fatalf("over the total: %d, want 503", status)
	}
}
