package installer

import (
	"strings"
	"testing"
)

func TestCheckHostNeedsProxmoxVE9OnAmd64(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		version, arch, want string
	}{
		{"9.0.3\n", "amd64", ""},
		{"8.4.1", "amd64", "Proxmox VE 9"},
		{"", "amd64", "Proxmox VE 9"},
		{"9.0.3", "arm64", "amd64"},
	} {
		err := checkHost(tc.version, tc.arch)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%q on %s: %v", tc.version, tc.arch, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%q on %s: error %v, want one naming %q", tc.version, tc.arch, err, tc.want)
		}
	}
}
