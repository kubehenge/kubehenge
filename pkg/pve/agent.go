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

// Most tasks and commands, such as a configuration change, end within a fraction of a second. A
// download or a disk import takes minutes. So polling asks again soon at first and less often the
// longer one runs.
const (
	PollFirst   = 100 * time.Millisecond
	PollLongest = 2 * time.Second
	pollGrowth  = 2
)

// Backoff is the wait before the next poll after one of interval.
func Backoff(interval time.Duration) time.Duration {
	return min(pollGrowth*interval, PollLongest)
}

// ExecStatus is the guest agent's report on a command. go-proxmox's own type declares
// err-truncated and signal bools, which Proxmox VE sends as numbers, so any command that writes to
// standard error, or is killed by a signal, fails to decode there.
type ExecStatus struct {
	Exited   int    `json:"exited"`
	ExitCode int    `json:"exitcode"`
	Signal   int    `json:"signal"`
	OutData  string `json:"out-data"`
	ErrData  string `json:"err-data"`
}

// Output is what the command printed, on standard output and standard error.
func (s *ExecStatus) Output() string {
	return strings.TrimSpace(s.OutData + "\n" + s.ErrData)
}

// Failure says how the command failed, or is empty when it exited 0. A command killed by a signal
// has no exit code in the report.
func (s *ExecStatus) Failure() string {
	switch {
	case s.Signal != 0:
		return fmt.Sprintf("was killed by signal %d", s.Signal)
	case s.ExitCode != 0:
		return fmt.Sprintf("exited %d", s.ExitCode)
	}
	return ""
}

// ErrGuestAgentDown is Proxmox VE saying a VM's guest agent is not running, passed on as text, as
// a token Job does.
var ErrGuestAgentDown = errors.New("the guest agent is down")

// GuestAgentDown tells whether err says a VM's guest agent is not running.
func GuestAgentDown(err error) bool {
	if errors.Is(err, ErrGuestAgentDown) {
		return true
	}
	apiErr, ok := errors.AsType[*proxmox.APIError](err)
	return ok && apiErr.StatusCode == http.StatusInternalServerError && strings.Contains(apiErr.Message, "QEMU guest agent is not running")
}

// GuestExec runs a command in a VM through its QEMU guest agent, with input on its standard input,
// and waits for it to end. Proxmox VE asks VM.GuestAgent.Unrestricted on the VM for it, which is a
// root shell there.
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

// guestFile is the guest agent's answer to a file read. Proxmox VE sends truncated as a number.
type guestFile struct {
	Content   string `json:"content"`
	Truncated any    `json:"truncated"`
}

// GuestFileRead reads up to limit bytes from the start of a file in a VM on node through its QEMU
// guest agent, and tells whether the file goes on past them. Proxmox VE asks only
// VM.GuestAgent.FileRead on the VM for it, and the guest's own policy decides which files the
// agent may open.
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

// fileBytes turns the content Proxmox VE sends back into the file's text. Proxmox VE decodes the
// agent's base64 into bytes and encodes them into its JSON one character per byte, so that a UTF-8
// file arrives encoded twice, its multi-byte characters as runs of U+0080 to U+00FF, among them C1
// control characters. Taken back to one byte per character, the content is the file's own bytes.
// A character cut in half where the read stopped, or a file that is not UTF-8, is then replaced by
// U+FFFD. Content with a character beyond U+00FF was not sent that way, and is left as it is.
func fileBytes(content string) string {
	raw, err := charmap.ISO8859_1.NewEncoder().String(content)
	if err != nil {
		return content
	}
	return strings.ToValidUTF8(raw, string(utf8.RuneError))
}
