package config

import (
	"flag"
	"io"
	"strings"
	"testing"
)

// TestRetentionIsOffByDefault: with no setting every kind is 0 (kept for ever).
func TestRetentionIsOffByDefault(t *testing.T) {
	cfg, err := load(t, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Retention.On() {
		t.Fatalf("retention on by default: %v", cfg.Retention)
	}
	for _, k := range RetentionKinds {
		if d, ok := cfg.Retention[k]; !ok || d != 0 {
			t.Errorf("%s: %d %v, want 0", k, d, ok)
		}
	}
}

// TestRetentionSettings: flag, then variable, then off; the minimum, the
// maximum and a negative age are refused; a flag wins over a bad variable.
func TestRetentionSettings(t *testing.T) {
	cfg, err := load(t, []string{"--retain-bus-days", "30"}, map[string]string{"OPS_COCKPIT_RETAIN_MEMORY_DAYS": "90", "OPS_COCKPIT_RETAIN_BUS_DAYS": "8"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Retention[RetainBus] != 30 || cfg.Retention[RetainMemory] != 90 || cfg.Retention[RetainRooms] != 0 || !cfg.Retention.On() {
		t.Fatalf("retention %v", cfg.Retention)
	}
	if cfg, err := load(t, []string{"--retain-rooms-days", "7"}, map[string]string{"OPS_COCKPIT_RETAIN_ROOMS_DAYS": "soon"}); err != nil || cfg.Retention[RetainRooms] != 7 {
		t.Fatalf("a flag over a bad variable: %v %v", cfg.Retention, err)
	}
	for _, c := range []struct {
		args []string
		env  map[string]string
		want string
	}{
		{[]string{"--retain-bus-days", "6"}, nil, "shorter than the minimum of 7 days"},
		{[]string{"--retain-memory-days", "-1"}, nil, "negative"},
		{[]string{"--retain-rooms-days", "3651"}, nil, "longer than 3650 days"},
		{nil, map[string]string{"OPS_COCKPIT_RETAIN_BUS_DAYS": "1"}, "shorter than the minimum"},
		{nil, map[string]string{"OPS_COCKPIT_RETAIN_MEMORY_DAYS": "30d"}, "not a whole number of days"},
	} {
		if _, err := load(t, c.args, c.env); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v %v: %v, want %q", c.args, c.env, err, c.want)
		}
	}
}

// TestPruneReadsTheSameSettings: the command's loader reads the variables
// serve reads.
func TestPruneReadsTheSameSettings(t *testing.T) {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	env := map[string]string{"OPS_COCKPIT_RETAIN_ROOMS_DAYS": "14"}
	loadAges := BindRetentionFlags(fs, func(k string) string { return env[k] })
	if err := fs.Parse([]string{"--retain-bus-days", "7"}); err != nil {
		t.Fatal(err)
	}
	r, err := loadAges()
	if err != nil || r[RetainBus] != 7 || r[RetainRooms] != 14 || r[RetainMemory] != 0 {
		t.Fatalf("%v %v", r, err)
	}
}
