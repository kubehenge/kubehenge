package cli

import "testing"

func TestTemplateFlagsTakeProxmoxVENames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		flags map[string]string
		ok    bool
	}{
		{map[string]string{"node": "pve1", "storage": "local-lvm", "bridge": "vmbr0", "pool": "kubehenge-templates"}, true},
		{map[string]string{"node": "pve1, pve2", "storage": "", "pool": ""}, true},
		{map[string]string{"node": "pve1/../x"}, false},
		{map[string]string{"node": "pve1,-x"}, false},
		{map[string]string{"storage": "a b"}, false},
		{map[string]string{"bridge": "vmbr0?x"}, false},
		{map[string]string{"pool": "../p"}, false},
	} {
		if err := checkNames(c.flags); (err == nil) != c.ok {
			t.Errorf("%v: %v, want ok %v", c.flags, err, c.ok)
		}
	}
}
