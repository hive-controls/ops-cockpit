//go:build windows

package testproc

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

func prepare(*exec.Cmd) {}

// jobTree is a job object that kills its processes when its handle closes.
type jobTree struct {
	mu  sync.Mutex
	job windows.Handle // 0 once released
}

// adopt puts the started process in a new kill-on-close job. A process it
// starts from now on joins the job too. (The window between Start and the
// assignment is a few microseconds; a program does not start a child that
// early.)
func adopt(cmd *exec.Cmd) (tree, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("OpenProcess: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	return &jobTree{job: job}, nil
}

// processIDList is JOBOBJECT_BASIC_PROCESS_ID_LIST with room for 64 ids.
type processIDList struct {
	Assigned uint32
	InList   uint32
	IDs      [64]uintptr
}

func (j *jobTree) left() []leftover {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job == 0 {
		return nil
	}
	var l processIDList
	err := windows.QueryInformationJobObject(j.job, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&l)), uint32(unsafe.Sizeof(l)), nil)
	if err != nil && err != windows.ERROR_MORE_DATA {
		return []leftover{{image: fmt.Sprintf("(cannot list the job's processes: %v)", err)}}
	}
	var out []leftover
	for i := uint32(0); i < l.InList && i < uint32(len(l.IDs)); i++ {
		pid := uint32(l.IDs[i])
		out = append(out, leftover{pid: int(pid), image: imageName(pid)})
	}
	if l.Assigned > l.InList {
		out = append(out, leftover{image: fmt.Sprintf("%d more", l.Assigned-l.InList)})
	}
	return out
}

func (j *jobTree) kill() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.job == 0 {
		return
	}
	_ = windows.TerminateJobObject(j.job, 1)
	_ = windows.CloseHandle(j.job)
	j.job = 0
}

func imageName(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:n]))
}
