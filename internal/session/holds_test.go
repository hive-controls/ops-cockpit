package session

import (
	"context"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/config"
)

// TestHoldsCountsEveryTokenAMachineEverHad: an id holds a machine token once
// one was issued for it, and still holds after the token is revoked or after
// every token is revoked; an id never issued one does not. Before Open the
// service answers "holds", so a caller refuses rather than admits.
func TestHoldsCountsEveryTokenAMachineEverHad(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	holds := func(id string) bool {
		t.Helper()
		ok, err := e.svc.HoldsMachineToken(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if holds("m-1") {
		t.Fatal("m-1 holds a token before any was issued")
	}
	rec, _ := e.issue("m-1")
	if !holds("m-1") {
		t.Fatal("m-1 does not hold the token just issued")
	}
	if _, err := NewTokenStore(e.db).Revoke(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	if !holds("m-1") {
		t.Fatal("m-1 no longer holds a token once it is revoked")
	}
	e.issue("m-2")
	if _, err := NewTokenStore(e.db).RevokeAll(ctx); err != nil {
		t.Fatal(err)
	}
	if !holds("m-2") || holds("m-3") || holds("M-1") {
		t.Fatal("after revoke-all: m-2 must hold, m-3 and M-1 must not")
	}
	unopened := New(config.Config{})
	if ok, err := unopened.HoldsMachineToken(ctx, "m-9"); err != nil || !ok {
		t.Fatalf("before Open: %v, %v; want holds", ok, err)
	}
}
