//go:build !windows

package testproc

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
)

// prepare starts the program as the leader of a new process group; what it
// starts stays in that group unless it moves itself out.
func prepare(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// groupTree is the process group the program leads.
type groupTree struct {
	mu   sync.Mutex
	pgid int // 0 once killed
}

func adopt(cmd *exec.Cmd) (tree, error) {
	return &groupTree{pgid: cmd.Process.Pid}, nil
}

// left cannot name the processes (a group has no list); it says whether
// any is left. The go command's telemetry sidecar starts a session of its
// own, so it is never in the group.
func (g *groupTree) left() []leftover {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pgid == 0 || syscall.Kill(-g.pgid, 0) != nil {
		return nil
	}
	return []leftover{{image: fmt.Sprintf("a process in group %d", g.pgid)}}
}

func (g *groupTree) kill() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pgid == 0 {
		return
	}
	_ = syscall.Kill(-g.pgid, syscall.SIGKILL)
	g.pgid = 0
}
