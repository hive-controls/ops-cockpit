package bus

import (
	"fmt"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestRestartKeepsEverything: stop the server and start another on the same
// data directory. Messages, claims, completions, read marks and attempts are
// all there; a cursor minted before the restart still works after it; a
// send repeated across the restart is a duplicate; a claim in progress is
// still fenced.
func TestRestartKeepsEverything(t *testing.T) {
	first := newEnv(t)
	for i := 0; i < 9; i++ {
		m := env1(fmt.Sprintf("rs-%c", 'a'+i), "proj")
		m.CreatedAt = stamp(first.clock.Now().Add(-time.Duration(i) * time.Minute))
		first.sendOK(m)
	}
	mustStatus(t, first.claim(first.tokB, "rs-a", worker), 200)
	mustStatus(t, first.claim(first.tokB, "rs-b", worker), 200)
	mustStatus(t, first.complete(first.tokB, "rs-b", worker, "failed"), 200)
	mustStatus(t, first.claim(first.tokB, "rs-c", worker), 200)
	mustStatus(t, first.release(first.tokB, "rs-c", worker), 200)
	mustStatus(t, first.post(first.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"rs-d"}}), 200)

	page := first.list("to_project=proj&include_read=true&limit=4")
	if page.NextCursor == "" {
		t.Fatal("no cursor")
	}
	all := first.list("to_project=proj&include_read=true&limit=500")
	instance, err := first.svcInstance()
	if err != nil {
		t.Fatal(err)
	}
	dir, creds, clk := first.dir, first.creds, first.clock
	first.close()

	second := newEnv(t, inDir(dir, creds, clk))
	if got := second.list("to_project=proj&include_read=true&limit=500"); !reflect.DeepEqual(got, all) {
		t.Fatalf("after a restart:\n before %+v\n after  %+v", all, got)
	}
	// The cursor from before the restart continues the same walk.
	rest := second.list("to_project=proj&include_read=true&limit=4&cursor=" + url.QueryEscape(page.NextCursor))
	if want := all.Messages[4:8]; !reflect.DeepEqual(rest.Messages, want) {
		t.Fatalf("a cursor from before the restart gave %v, want %v", ids(rest.Messages), ids(want))
	}
	if got, err := second.svcInstance(); err != nil || got != instance {
		t.Errorf("instance id changed across a restart: %q then %q (%v)", instance, got, err)
	}
	// A repeated send is a duplicate and the claim is still fenced.
	if got := second.one("rs-a"); got.ClaimedBy != worker || got.Status != "in_progress" {
		t.Fatalf("claim lost: %+v", got)
	}
	repeat := cockpitapi.BusEnvelope{ID: "rs-a", FromProject: "sender", ToProject: "proj", Kind: "note", Subject: "subject rs-a", Body: "body of rs-a"}
	mustStatus(t, second.post(second.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{repeat}), 200)
	if got := second.one("rs-a"); got.Status != "in_progress" {
		t.Fatalf("a repeat after the restart reset the message: %+v", got)
	}
	mustStatus(t, second.complete(second.tokA, "rs-a", other, "done"), 409)
	mustStatus(t, second.complete(second.tokB, "rs-a", worker, "done"), 200)
}
