package pve

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const MinMajor = 9

func MajorOf(version string) int {
	major, _, _ := strings.Cut(version, ".")
	n, err := strconv.Atoi(major)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

const MinAccessControl = "9.2.1"

var ErrAccessControlOld = errors.New("libpve-access-control is too old")

func (a *Accounts) CheckAccessControl(ctx context.Context, t *Ticket) error {
	var nodes []struct {
		Node string `json:"node"`
	}
	if err := a.get(ctx, t, "/cluster/resources?type=node", &nodes); err != nil {
		return fmt.Errorf("listing the nodes: %w", err)
	}
	if len(nodes) == 0 {
		return fmt.Errorf("%w: Proxmox VE lists no node", ErrAccessControlOld)
	}
	for _, n := range nodes {
		have, err := a.accessControlOn(ctx, t, n.Node)
		switch {
		case err != nil:
			return fmt.Errorf("%w: its version on %s is unreadable (%w). Update it to %s or newer", ErrAccessControlOld, n.Node, err, MinAccessControl)
		case versionLess(have, MinAccessControl):
			return fmt.Errorf("%w: %s has %s. Update it to %s or newer", ErrAccessControlOld, n.Node, have, MinAccessControl)
		}
	}
	return nil
}

func (a *Accounts) OldAccessControl(ctx context.Context, t *Ticket) []string {
	var nodes []struct {
		Node string `json:"node"`
	}
	if err := a.get(ctx, t, "/cluster/resources?type=node", &nodes); err != nil {
		return nil
	}
	var old []string
	for _, n := range nodes {
		if have, err := a.accessControlOn(ctx, t, n.Node); err == nil && versionLess(have, MinAccessControl) {
			old = append(old, fmt.Sprintf("%s has libpve-access-control %s. Update it to %s or newer", n.Node, have, MinAccessControl))
		}
	}
	return old
}

func (a *Accounts) accessControlOn(ctx context.Context, t *Ticket, node string) (string, error) {
	var pkgs []struct {
		Package    string `json:"Package"`
		OldVersion string `json:"OldVersion"`
	}
	if err := a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/apt/versions", &pkgs); err != nil {
		return "", err
	}
	for _, p := range pkgs {
		if p.Package == "libpve-access-control" && p.OldVersion != "" {
			return p.OldVersion, nil
		}
	}
	return "", errors.New("the package is not listed")
}

func versionLess(a, b string) bool {
	x, y := versionNumbers(a), versionNumbers(b)
	for i := range max(len(x), len(y)) {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p != q {
			return p < q
		}
	}
	return false
}

func versionNumbers(v string) []int {
	if _, rest, ok := strings.Cut(v, ":"); ok {
		v = rest
	}
	end := strings.IndexFunc(v, func(r rune) bool { return r != '.' && (r < '0' || r > '9') })
	if end >= 0 {
		v = v[:end]
	}
	var out []int
	for part := range strings.SplitSeq(v, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			break
		}
		out = append(out, n)
	}
	return out
}
