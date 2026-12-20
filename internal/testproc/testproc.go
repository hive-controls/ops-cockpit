// Package testproc starts the programs a test runs (go build, a shell script,
// a server, the kit's daemon) so that none of them outlives the test.
//
// Each program starts in a tree of its own, and everything it starts in turn
// joins that tree. On Windows the tree is a job object that kills its
// processes when its last handle closes: the handle belongs to the test
// process, so the tree dies with the test process however that ends, a
// timeout panic or a kill included. Elsewhere the tree is a process group,
// killed when the test ends. Killing a parent alone is not enough on Windows:
// its children go on running.
//
// Run waits for the program and then fails the test if anything in its tree
// is still running: a program that leaves a process behind is a defect, and
// the test says so instead of leaving the process to hold a pipe or a port
// until the CI job times out. One exception: the go command may leave its
// telemetry sidecar (a detached go process, at most once a day); a leftover
// go process is killed and logged, not failed.
package testproc

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitDelay bounds how long Wait waits for the program's output pipes to
// close after it exits (a process it started may still hold them).
const waitDelay = 10 * time.Second

// tree is the set of processes one program started.
type tree interface {
	// left lists the processes still running in the tree, none when empty.
	left() []leftover
	// kill kills every process in the tree and releases it. It may be called
	// more than once.
	kill()
}

// Start starts cmd in a tree of its own, killed when the test ends. Waiting
// for cmd is still the caller's: the cleanup only kills.
func Start(t testing.TB, cmd *exec.Cmd) {
	t.Helper()
	tr := start(t, cmd)
	t.Cleanup(tr.kill)
}

// Run runs cmd to its end in a tree of its own and returns what Wait
// returned. The test fails if cmd left any process running; those processes
// are killed.
func Run(t testing.TB, cmd *exec.Cmd) error {
	t.Helper()
	tr := start(t, cmd)
	defer tr.kill()
	err := cmd.Wait()
	var bad, sidecar []string
	for _, p := range tr.left() {
		if p.image == "go" || p.image == "go.exe" {
			sidecar = append(sidecar, p.String())
		} else {
			bad = append(bad, p.String())
		}
	}
	if len(sidecar) > 0 {
		t.Logf("%s left %s running, taken for the go command's telemetry sidecar (killed now)", name(cmd), strings.Join(sidecar, ", "))
	}
	if len(bad) > 0 {
		t.Errorf("%s left %d process(es) running after it ended: %s (killed now)", name(cmd), len(bad), strings.Join(bad, ", "))
	}
	return err
}

// leftover is a process still running in a tree. image is the base name of
// its executable, "" when not known.
type leftover struct {
	pid   int
	image string
}

func (p leftover) String() string {
	switch {
	case p.pid == 0:
		return p.image
	case p.image == "":
		return fmt.Sprintf("pid %d", p.pid)
	}
	return fmt.Sprintf("%s (pid %d)", p.image, p.pid)
}

// CombinedOutput is Run with stdout and stderr collected together.
func CombinedOutput(t testing.TB, cmd *exec.Cmd) ([]byte, error) {
	t.Helper()
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := Run(t, cmd)
	return b.Bytes(), err
}

// Output is Run with stdout collected; stderr is in the error, as with
// exec.Cmd.Output.
func Output(t testing.TB, cmd *exec.Cmd) ([]byte, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := Run(t, cmd)
	if ee, ok := err.(*exec.ExitError); ok {
		ee.Stderr = errOut.Bytes()
	}
	return out.Bytes(), err
}

func start(t testing.TB, cmd *exec.Cmd) tree {
	t.Helper()
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = waitDelay
	}
	prepare(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting %s: %v", name(cmd), err)
	}
	tr, err := adopt(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("%s: cannot tie its processes to the test: %v", name(cmd), err)
	}
	return tr
}

func name(cmd *exec.Cmd) string {
	s := filepath.Base(cmd.Path)
	if len(cmd.Args) > 1 {
		s += " " + strings.Join(cmd.Args[1:], " ")
	}
	if len(s) > 120 {
		s = s[:120] + "..."
	}
	return s
}
