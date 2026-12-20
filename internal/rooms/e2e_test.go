package rooms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/testproc"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The agent a daemon runs in the end-to-end test: a program called claude, found
// on the daemon's PATH before anything else. It writes what it was asked to a log,
// posts to the room as the seat the way an agent with the room tools would, and
// answers in the JSON the daemon reads.
const fakeAgentSource = `package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
)

func main() {
	in, _ := io.ReadAll(os.Stdin)
	rec, _ := json.Marshal(map[string]any{"args": os.Args[1:], "prompt": string(in)})
	f, err := os.OpenFile(os.Getenv("FAKE_AGENT_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = f.Write(append(rec, '\n'))
		_ = f.Close()
	}
	body, _ := json.Marshal(map[string]any{"room": os.Getenv("FAKE_ROOM"), "seat": os.Getenv("FAKE_SEAT"),
		"id": "fake-agent-1", "text": "hello from the fake agent", "doing": "answering in the end-to-end test"})
	req, _ := http.NewRequest("POST", os.Getenv("FAKE_URL")+"/v1/rooms/post", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+os.Getenv("FAKE_TOKEN"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		fmt.Println(` + "`" + `{"is_error":true,"error":"the post failed"}` + "`" + `)
		os.Exit(1)
	}
	fmt.Println(` + "`" + `{"result":"posted","session_id":"thread-e2e"}` + "`" + `)
}
`

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// waitResult is the data of the kit's wait.result envelope.
func waitResult(t *testing.T, out *bytes.Buffer) (r struct {
	Source   string   `json:"source"`
	Woken    bool     `json:"woken"`
	TimedOut bool     `json:"timed_out"`
	Waiting  []string `json:"waiting"`
}) {
	t.Helper()
	var env struct {
		Kind string          `json:"kind"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Kind != "wait.result" || json.Unmarshal(env.Data, &r) != nil {
		t.Fatalf("not a wait result: %v\n%s", err, out)
	}
	return r
}

// goTool runs the go command with the given environment additions and returns its output.
func goTool(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), append([]string{"GOWORK=off", "CGO_ENABLED=0", "GOFLAGS="}, env...)...)
	out, err := testproc.CombinedOutput(t, cmd)
	if err != nil {
		text := string(out)
		for _, offline := range []string{"dial tcp", "no such host", "proxy.golang.org", "connection refused", "i/o timeout"} {
			if strings.Contains(text, offline) {
				t.Skipf("go %s needs the network: %s", strings.Join(args, " "), text)
			}
		}
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, text)
	}
	return strings.TrimSpace(string(out))
}

// TestTheKitsWaitAndDaemonAgainstThisServer drives the kit's own programs against
// this server over HTTP, and nothing of the kit is written here: opskit wait (which
// asks the Cockpit when no daemon runs) is held and woken by a mention of a poll
// seat; and the real daemon claim loop (opskit daemon run) claims the turn of a t3
// seat on its machine, runs the agent adapter for its runtime, and reports done.
//
// The kit is built from the public module version this repository requires, with
// go install, never an installed copy. The daemon runs a program named claude that
// this test builds and puts first on PATH, so no agent, account or network beyond
// this server is used. The kit runs in a sandbox: its home, config and data
// directories are in the test's temp directory, and its environment holds nothing
// of this machine's.
func TestTheKitsWaitAndDaemonAgainstThisServer(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the kit's command: not in -short")
	}
	root := t.TempDir()
	binDir, fakeDir := filepath.Join(root, "bin"), filepath.Join(root, "fakebin")
	version := goTool(t, ".", nil, "list", "-m", "-f", "{{.Version}}", "github.com/hive-controls/ops-kit")
	goTool(t, root, []string{"GOBIN=" + binDir}, "install", "github.com/hive-controls/ops-kit/cmd/opskit@"+version)
	opskit := filepath.Join(binDir, exe("opskit"))
	agentSrc := filepath.Join(root, "fakeagent")
	if err := os.MkdirAll(agentSrc, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"main.go": fakeAgentSource, "go.mod": "module fakeagent\n\ngo 1.21\n"} {
		if err := os.WriteFile(filepath.Join(agentSrc, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	goTool(t, agentSrc, nil, "build", "-o", filepath.Join(fakeDir, exe("claude")), ".")

	// The server, over a real listener (the kit speaks HTTP), on the wall clock.
	e := newEnvAt(t, "127.0.0.1:0", withWait(15*time.Second, 5*time.Second))
	e.clock.live = true
	ts := httptest.NewServer(e.h)
	defer ts.Close()

	// The kit's sandbox.
	home, cfgDir, dataDir := filepath.Join(root, "home"), filepath.Join(root, "config"), filepath.Join(root, "data")
	for _, d := range []string{home, cfgDir, dataDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profile.yaml"), []byte("version: 1\ndaemon:\n  update_check: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agentLog := filepath.Join(root, "agent.log")
	poll := e.seat(cockpitapi.WakeKindPoll)
	req := e.takeReq(cockpitapi.WakeKindT3)
	req.Runtime, req.WakeAddress = "claude", "thread-e2e"
	w := e.post(e.tokA, cockpitapi.RouteRoomsSeatsTake, req)
	mustStatus(t, w, 200)
	agent := decode[cockpitapi.TakeSeatResponse](t, w).Seat.Handle
	room := e.room(poll, agent)
	env := []string{
		"PATH=" + fakeDir,
		"HOME=" + home, "USERPROFILE=" + home, "APPDATA=" + filepath.Join(home, "appdata"), "LOCALAPPDATA=" + filepath.Join(home, "local"),
		"XDG_CONFIG_HOME=" + cfgDir, "XDG_DATA_HOME=" + dataDir, "OPSKIT_CONFIG_DIR=" + cfgDir, "OPSKIT_DATA_DIR=" + dataDir,
		"OPSKIT_COCKPIT_API_URL=" + ts.URL, "OPSKIT_COCKPIT_MACHINE_ID=machine-a",
		"OPSKIT_COCKPIT_INGEST_TOKEN=" + e.tokA, "OPSKIT_COCKPIT_READ_TOKEN=" + e.creds.read,
		"FAKE_AGENT_LOG=" + agentLog, "FAKE_URL=" + ts.URL, "FAKE_TOKEN=" + e.tokA, "FAKE_ROOM=" + room, "FAKE_SEAT=" + agent,
	}
	for _, k := range []string{"SystemRoot", "windir", "TMP", "TEMP"} { // a Windows process needs these
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	command := func(ctx context.Context, args ...string) (*exec.Cmd, *bytes.Buffer) {
		cmd := exec.CommandContext(ctx, opskit, args...)
		cmd.Env, cmd.Dir = env, root
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		return cmd, &out
	}
	// The kit's processes end by their handle (exec.CommandContext) when the context ends,
	// and the context ends before go test's own timeout would panic past every cleanup:
	// at four minutes, or fifteen seconds before the test's deadline, whichever is first.
	// Each one also runs in a tree of its own (testproc), so nothing it starts outlives
	// the test, even when the test process itself dies.
	limit := 4 * time.Minute
	if d, ok := t.Deadline(); ok {
		limit = min(limit, time.Until(d)-15*time.Second)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)

	// 1. opskit wait, no daemon running: the kit asks this server. Nothing waits, so
	// it is held to its timeout; then a mention of the poll seat ends a held one.
	cmd, out := command(ctx, "wait", "--seat", poll, "--timeout", "2", "--json")
	start := time.Now()
	if err := testproc.Run(t, cmd); err != nil {
		t.Fatalf("opskit wait: %v\n%s", err, out)
	}
	if r, d := waitResult(t, out), time.Since(start); d < 1500*time.Millisecond || !r.TimedOut || r.Woken || r.Source != "cockpit" {
		t.Fatalf("a wait with nothing pending took %v and said %s", d, out)
	}
	cmd, out = command(ctx, "wait", "--seat", poll, "--timeout", "20", "--json")
	testproc.Start(t, cmd)
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	time.Sleep(700 * time.Millisecond)
	start = time.Now()
	e.say(room, "@"+poll+" are you there?")
	select {
	case err := <-finished:
		if r, d := waitResult(t, out), time.Since(start); err != nil || d > 5*time.Second || !r.Woken || r.Source != "cockpit" || len(r.Waiting) != 1 || r.Waiting[0] != room {
			t.Fatalf("a held wait ended after %v with %v: %s", d, err, out)
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("a held opskit wait was not woken by a mention: %s", out)
	}

	// 2. The daemon's claim loop. A mention of the t3 seat is claimed by the next
	// claim, the agent runs, and its result is reported.
	e.say(room, "@"+agent+" please take a look")
	dcmd, dout := command(ctx, "daemon", "run", "--poll-seconds", "1")
	t.Cleanup(func() { _ = dcmd.Wait() }) // runs after Start's cleanup has killed the daemon's tree
	testproc.Start(t, dcmd)
	deadline := time.Now().Add(60 * time.Second)
	for {
		if s, _ := e.last(room, agent); s == cockpitapi.TurnReplied {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the turn is %q after 60 s; the daemon said:\n%s", s, dout)
		}
		time.Sleep(200 * time.Millisecond)
	}
	logged, err := os.ReadFile(agentLog)
	if err != nil {
		t.Fatalf("the agent was never run: %v\n%s", err, dout)
	}
	var run struct {
		Args   []string `json:"args"`
		Prompt string   `json:"prompt"`
	}
	lines := strings.Split(strings.TrimSpace(string(logged)), "\n")
	if len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &run) != nil {
		t.Fatalf("the agent ran %d times: %q", len(lines), logged)
	}
	if got := strings.Join(run.Args, " "); got != "-p --output-format json --resume thread-e2e" || run.Prompt != wakePrompt(room, agent, cockpitapi.TurnTriggerMention) {
		t.Fatalf("the agent was run with %q and told %q", got, run.Prompt)
	}
	if got := texts(e.transcript(room, "").Messages); !strings.Contains(strings.Join(got, "\n"), "hello from the fake agent") {
		t.Fatalf("the agent post is not in the transcript: %q", got)
	}
	// The daemon went on claiming (its heartbeat), under one epoch: nothing failed
	// for a restart, and the seat is idle again.
	time.Sleep(2500 * time.Millisecond)
	if n := e.count(`SELECT COUNT(*) FROM rooms_turns WHERE status = 'failed'`); n != 0 {
		t.Fatalf("%d turns failed:\n%s", n, dout)
	}
	if n := e.count(`SELECT COUNT(*) FROM rooms_relays WHERE machine_id = 'machine-a' AND epoch <> ''`); n != 1 {
		t.Fatalf("the daemon left %d relay rows", n)
	}
	if m, _ := memberOf(e.detail(room), agent); m.State != cockpitapi.SeatStateIdle {
		t.Fatalf("the seat is %q (%q) after its turn", m.State, m.StateDetail)
	}
}
