package pve

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
)

const (
	// TaskLogRead: Proxmox VE hands a task's log out from its start only, and a download or an import logs a progress line every few seconds.
	TaskLogRead = 2000
	taskLogTail = 15
)

type TaskError struct {
	UPID       string
	ExitStatus string
	Log        []string
}

func (e *TaskError) Error() string {
	msg := fmt.Sprintf("Proxmox VE task %s failed: %s", e.UPID, e.ExitStatus)
	if len(e.Log) == 0 {
		return msg
	}
	return msg + "; its log ends:\n" + strings.Join(e.Log, "\n")
}

// CreateNeverStarted means the task was killed before it ran, after the VM's configuration was written and locked. Only root can remove that VM.
func CreateNeverStarted(err error) bool {
	return err != nil && strings.Contains(err.Error(), "got no worker upid")
}

func LockedVMHint(vmid int) string {
	return fmt.Sprintf("Proxmox VE left VM %d locked after a create that never started. Remove it as root with `qm unlock %d && qm destroy %d`.", vmid, vmid, vmid)
}

type Getter func(ctx context.Context, path string, out any) error

func TaskFailed(ctx context.Context, get Getter, node, upid, exitStatus string) *TaskError {
	var lines []struct {
		N int    `json:"n"`
		T string `json:"t"`
	}
	path := fmt.Sprintf("/nodes/%s/tasks/%s/log?start=0&limit=%d", url.PathEscape(node), url.PathEscape(upid), TaskLogRead)
	if err := get(ctx, path, &lines); err != nil {
		return &TaskError{UPID: upid, ExitStatus: exitStatus}
	}
	byLine := make(map[int]string, len(lines))
	for _, l := range lines {
		byLine[l.N] = l.T
	}
	return &TaskError{UPID: upid, ExitStatus: exitStatus, Log: TaskLogEnd(byLine)}
}

func TaskLogEnd(log map[int]string) []string {
	numbers := slices.Sorted(maps.Keys(log))
	numbers = numbers[max(0, len(numbers)-taskLogTail):]
	end := make([]string, 0, len(numbers))
	for _, n := range numbers {
		end = append(end, log[n])
	}
	return end
}
