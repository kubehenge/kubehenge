package pve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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

var ErrGuestAgentDown = errors.New("the guest agent is down")

func GuestAgentDown(err error) bool {
	if errors.Is(err, ErrGuestAgentDown) {
		return true
	}
	apiErr, ok := errors.AsType[*proxmox.APIError](err)
	return ok && apiErr.StatusCode == http.StatusInternalServerError && strings.Contains(apiErr.Message, "QEMU guest agent is not running")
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
	// Only file is sent: an older Proxmox VE 9 refuses any other parameter, count among them, and
	// answers with up to 16 MiB of the file.
	query := url.Values{"file": {file}}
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
	content := fileBytes(f.Content)
	if len(content) > limit {
		end := limit
		for end > 0 && !utf8.RuneStart(content[end]) {
			end--
		}
		content, truncated = content[:end], true
	}
	return content, truncated, nil
}

func fileBytes(content string) string {
	raw, err := charmap.ISO8859_1.NewEncoder().String(content)
	if err != nil {
		return content
	}
	return strings.ToValidUTF8(raw, string(utf8.RuneError))
}
