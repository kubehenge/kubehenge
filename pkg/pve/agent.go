package pve

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/luthermonson/go-proxmox"
	"golang.org/x/text/encoding/charmap"
)

const (
	PollFirst   = 100 * time.Millisecond
	PollLongest = 2 * time.Second
	pollGrowth  = 2
)

func Backoff(interval time.Duration) time.Duration {
	return min(pollGrowth*interval, PollLongest)
}

// ExecStatus replaces go-proxmox's own type, which declares err-truncated and signal as bools, which Proxmox VE sends as numbers,
// so a command that writes to standard error fails to decode there.
type ExecStatus struct {
	Exited   int    `json:"exited"`
	ExitCode int    `json:"exitcode"`
	Signal   int    `json:"signal"`
	OutData  string `json:"out-data"`
	ErrData  string `json:"err-data"`
}

func (s *ExecStatus) Output() string {
	return strings.TrimSpace(s.OutData + "\n" + s.ErrData)
}

func (s *ExecStatus) Failure() string {
	switch {
	case s.Signal != 0:
		return fmt.Sprintf("was killed by signal %d", s.Signal)
	case s.ExitCode != 0:
		return fmt.Sprintf("exited %d", s.ExitCode)
	}
	return ""
}

func GuestExec(ctx context.Context, c *proxmox.Client, vm *proxmox.VirtualMachine, command []string, input string, timeout time.Duration) (*ExecStatus, error) {
	pid, err := vm.AgentExec(ctx, command, input)
	if err != nil {
		return nil, fmt.Errorf("starting it through the guest agent: %w", err)
	}
	deadline := time.Now().Add(timeout)
	for interval := PollFirst; ; interval = Backoff(interval) {
		var status ExecStatus
		path := fmt.Sprintf("/nodes/%s/qemu/%d/agent/exec-status?pid=%d", vm.Node, vm.VMID, pid)
		if err := c.Get(ctx, path, &status); err != nil {
			return nil, fmt.Errorf("reading its status from the guest agent: %w", err)
		}
		if status.Exited != 0 {
			return &status, nil
		}
		// Reached is enough: on a coarse clock a read can end on the deadline's own tick.
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("still running after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for it to end: %w", ctx.Err())
		case <-time.After(interval):
		}
	}
}

type guestFile struct {
	Content   string `json:"content"`
	Truncated any    `json:"truncated"`
}

func GuestFileRead(ctx context.Context, c *proxmox.Client, node string, vmid int64, file string, limit int) (string, bool, error) {
	query := url.Values{"file": {file}, "count": {strconv.Itoa(limit)}}
	var f guestFile
	if err := c.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/agent/file-read?%s", url.PathEscape(node), vmid, query.Encode()), &f); err != nil {
		return "", false, fmt.Errorf("reading %s through the guest agent: %w", file, err)
	}
	truncated := false
	switch t := f.Truncated.(type) {
	case bool:
		truncated = t
	case float64:
		truncated = t != 0
	case string:
		truncated = t == "1" || t == "true"
	}
	return fileBytes(f.Content), truncated, nil
}

// Proxmox VE sends a UTF-8 file encoded twice, its multi-byte characters as U+0080 to U+00FF.
// Taken back to one byte per character, the content is the file's own bytes.
func fileBytes(content string) string {
	raw, err := charmap.ISO8859_1.NewEncoder().String(content)
	if err != nil {
		return content
	}
	return strings.ToValidUTF8(raw, string(utf8.RuneError))
}
