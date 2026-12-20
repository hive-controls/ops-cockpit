package testproc_test

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/testproc"
)

// This test binary plays every program the tests need, chosen by the
// TESTPROC_HELPER variable:
//
//	sleep            sleeps for three minutes (a process that would outlive a test)
//	spawn            starts "sleep" with plain os/exec, prints its pid, and exits
//	spawn-and-stay   starts "sleep" the same way, prints its pid, and sleeps
//
// and two helper tests run it inside testproc: TestHelperRunSpawn and
// TestHelperStartAndDie.
const helperVar = "TESTPROC_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperVar) {
	case "sleep":
		time.Sleep(3 * time.Minute)
		os.Exit(0)
	case "spawn", "spawn-and-stay":
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), helperVar+"=sleep")
		if err := cmd.Start(); err != nil {
			fmt.Println("start:", err)
			os.Exit(2)
		}
		fmt.Println("grandchild", cmd.Process.Pid)
		if os.Getenv(helperVar) == "spawn-and-stay" {
			time.Sleep(3 * time.Minute)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func self(mode string, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), helperVar+"="+mode)
	return cmd
}

// TestHelperRunSpawn runs "spawn" with testproc.Run, which must fail this
// (helper) test for the process "spawn" left behind.
func TestHelperRunSpawn(t *testing.T) {
	if os.Getenv(helperVar) != "run-spawn" {
		t.Skip("helper only")
	}
	out, err := testproc.CombinedOutput(t, self("spawn"))
	fmt.Print(string(out))
	if err != nil {
		t.Fatal(err)
	}
}

// TestHelperStartAndDie starts "sleep" with testproc.Start and then exits at
// once, running no cleanup, as a test process does when it panics on its
// timeout or is killed.
func TestHelperStartAndDie(t *testing.T) {
	if os.Getenv(helperVar) != "start-and-die" {
		t.Skip("helper only")
	}
	cmd := self("sleep")
	testproc.Start(t, cmd)
	fmt.Println("grandchild", cmd.Process.Pid)
	os.Exit(3)
}

// runHelperTest runs one helper test of this binary in a child process and
// returns its output, its error and the grandchild pid it printed.
func runHelperTest(t *testing.T, mode, test string) (string, error, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+test+"$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), helperVar+"="+mode)
	b, err := cmd.CombinedOutput()
	out := string(b)
	pid := grandchild(t, out)
	t.Cleanup(func() { killPid(pid) }) // only if the test failed and it is still there
	return out, err, pid
}

func grandchild(t *testing.T, out string) int {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "grandchild "); ok {
			if pid, err := strconv.Atoi(rest); err == nil {
				return pid
			}
		}
	}
	t.Fatalf("no grandchild pid in:\n%s", out)
	return 0
}

// gone waits up to five seconds for pid to end.
func gone(pid int) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if !alive(pid) {
			return true
		}
	}
	return false
}

func killPid(pid int) {
	if p, err := os.FindProcess(pid); err == nil && alive(pid) {
		_ = p.Kill()
	}
}

// The grandchild a program leaves behind is reported, and killed.
func TestRunReportsAndKillsWhatAProgramLeavesBehind(t *testing.T) {
	out, err, pid := runHelperTest(t, "run-spawn", "TestHelperRunSpawn")
	if err == nil || !strings.Contains(out, "left 1 process(es) running after it ended") {
		t.Fatalf("Run did not fail the test for the process left behind (err %v):\n%s", err, out)
	}
	if !gone(pid) {
		t.Fatalf("the process left behind (pid %d) is still running", pid)
	}
}

// A program run to its end that leaves nothing behind passes.
func TestRunPassesAProgramThatLeavesNothing(t *testing.T) {
	if err := testproc.Run(t, exec.Command(os.Args[0], "-test.run=^$")); err != nil {
		t.Fatal(err)
	}
}

// Start kills the whole tree when the test ends, the program's own children
// included.
func TestStartKillsTheTreeWhenTheTestEnds(t *testing.T) {
	var pid, child int
	t.Run("start", func(t *testing.T) {
		cmd := self("spawn-and-stay")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Wait() }) // runs after Start's cleanup: reaps the killed program
		testproc.Start(t, cmd)
		child = cmd.Process.Pid
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		pid = grandchild(t, line)
	})
	t.Cleanup(func() { killPid(pid) }) // only if the test failed and it is still there
	if !gone(child) || !gone(pid) {
		t.Fatalf("after the test: the program (pid %d) alive %v, its child (pid %d) alive %v", child, alive(child), pid, alive(pid))
	}
}

// On Windows the tree dies with the test process itself, however it ends:
// the case of a test that panics on its timeout, where no cleanup runs.
func TestTheTreeDiesWithTheTestProcess(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows ties the tree to the test process; elsewhere the group is killed when the test ends")
	}
	out, err, pid := runHelperTest(t, "start-and-die", "TestHelperStartAndDie")
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		t.Fatalf("the helper did not exit as planned (%v):\n%s", err, out)
	}
	if !gone(pid) {
		t.Fatalf("the process the dead test started (pid %d) is still running", pid)
	}
}
