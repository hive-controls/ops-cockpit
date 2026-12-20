package auth

import (
	"errors"
	"strings"
	"testing"
)

// TestBindMachine is the contract table: every kind x {empty, matching,
// different, malformed} body machine_id.
func TestBindMachine(t *testing.T) {
	const bound, other, bad = "m-1", "m-2", "has space"
	type want struct {
		id     string
		status int // 0: accepted
	}
	kinds := []struct {
		name string
		p    Principal
		rows map[string]want
	}{
		{"bound machine", Principal{Kind: KindMachine, MachineID: bound}, map[string]want{
			"": {bound, 0}, bound: {bound, 0}, other: {"", 403}, bad: {"", 400}}},
		{"unbound machine", Principal{Kind: KindMachine}, map[string]want{
			"": {"", 400}, bound: {bound, 0}, other: {other, 0}, bad: {"", 400}}},
		{"admin", Principal{Kind: KindAdmin}, map[string]want{
			"": {"", 400}, bound: {bound, 0}, other: {other, 0}, bad: {"", 400}}},
		{"read", Principal{Kind: KindRead}, map[string]want{
			"": {"", 403}, bound: {"", 403}, other: {"", 403}, bad: {"", 403}}},
		{"human", Principal{Kind: KindHuman}, map[string]want{
			"": {"", 403}, bound: {"", 403}, other: {"", 403}, bad: {"", 403}}},
		{"anonymous", Principal{}, map[string]want{
			"": {"", 403}, bound: {"", 403}, other: {"", 403}, bad: {"", 403}}},
		{"unknown kind bound to a machine", Principal{Kind: "superuser", MachineID: bound}, map[string]want{
			"": {"", 403}, bound: {"", 403}, other: {"", 403}, bad: {"", 403}}},
	}
	for _, k := range kinds {
		for body, w := range k.rows {
			t.Run(k.name+"/"+body, func(t *testing.T) {
				got, err := BindMachine(k.p, body)
				if got != w.id {
					t.Fatalf("id %q, want %q", got, w.id)
				}
				if w.status == 0 {
					if err != nil {
						t.Fatalf("unexpected error %v", err)
					}
					return
				}
				if err == nil || BindingStatus(err) != w.status {
					t.Fatalf("err %v (status %d), want status %d", err, BindingStatus(err), w.status)
				}
			})
		}
	}
	// The typed errors carry what the caller needs.
	_, err := BindMachine(Principal{Kind: KindMachine, MachineID: bound}, other)
	var me *MachineMismatchError
	if !errors.As(err, &me) || me.Bound != bound || me.Claimed != other || !errors.Is(err, ErrMachineMismatch) {
		t.Fatalf("mismatch error %#v", err)
	}
	_, err = BindMachine(Principal{Kind: KindAdmin}, "")
	var ie *MachineIDError
	if !errors.As(err, &ie) || !errors.Is(err, ErrMachineIDInvalid) {
		t.Fatalf("missing id error %#v", err)
	}
	if BindingStatus(errors.New("other")) != 500 {
		t.Fatal("unknown error not 500")
	}
}

func TestValidMachineID(t *testing.T) {
	for _, id := range []string{"m-1", "host.example:7", "a@b+c~d_e", strings.Repeat("x", 128)} {
		if !ValidMachineID(id) {
			t.Errorf("%q refused", id)
		}
	}
	for _, id := range []string{"", ".", "..", "has space", "a/b", "é", strings.Repeat("x", 129)} {
		if ValidMachineID(id) {
			t.Errorf("%q accepted", id)
		}
	}
}

func TestForbiddenErrorEndsChain(t *testing.T) {
	forbid := &fakeProfile{err: &ForbiddenError{Hint: "h"}}
	later := &fakeProfile{p: Principal{Kind: KindAdmin}}
	_, err := Chain{forbid, later}.Verify(nil)
	if !errors.Is(err, ErrForbidden) || later.asked {
		t.Fatalf("err = %v, later asked = %v", err, later.asked)
	}
}

// TestMachineIDErrorTextIsBounded: the text of a MachineIDError does not grow
// with the caller's input and cannot carry a control character, an escape
// sequence or a non-ASCII byte (negative control: the old text echoed the
// whole value through %q).
func TestMachineIDErrorTextIsBounded(t *testing.T) {
	huge := strings.Repeat("a", 1<<20) + "!"
	control := "ok\x1b[31m\r\nsplit\x00\u202e\u00e9"
	for name, claimed := range map[string]string{"oversized": huge, "control": control, "invalid utf8": "a\xff\xfeb c"} {
		t.Run(name, func(t *testing.T) {
			_, err := BindMachine(Principal{Kind: KindAdmin}, claimed)
			var ie *MachineIDError
			if !errors.As(err, &ie) {
				t.Fatalf("err %#v, want *MachineIDError", err)
			}
			text := err.Error()
			if len(text) > 256 {
				t.Fatalf("error text is %d bytes for a %d byte value", len(text), len(claimed))
			}
			for i := 0; i < len(text); i++ {
				if c := text[i]; c < 0x20 || c >= 0x7f {
					t.Fatalf("error text holds byte %#x: %q", c, text)
				}
			}
			if !strings.Contains(text, MachineIDRule) {
				t.Fatalf("the rule is missing: %q", text)
			}
		})
	}
	// A short, well-formed-looking value is still shown, so the operator sees what was refused.
	err := (&MachineIDError{Claimed: "bad id"}).Error()
	if !strings.Contains(err, "bad?id") {
		t.Fatalf("short value not shown: %q", err)
	}
	// A cut value says so.
	if err := (&MachineIDError{Claimed: strings.Repeat("a", 100)}).Error(); !strings.Contains(err, strings.Repeat("a", maxEchoBytes)+"...") {
		t.Fatalf("cut value not marked: %q", err)
	}
}
