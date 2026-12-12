package ui

import "testing"

func TestProxmoxAccessRefusedLinksTheTokenDocs(t *testing.T) {
	t.Parallel()
	const want = "https://kubehenge.dev/troubleshooting#a-proxmox-ve-token-is-refused-or-lacks-a-privilege"
	if proxmoxAccessDocs != want {
		t.Errorf("proxmoxAccessDocs = %q", proxmoxAccessDocs)
	}
}
