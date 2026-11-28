package installer

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestNodeTimeServers(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		conf, sources string
		want          []string
	}{
		"only Debian pools": {conf: "pool 2.debian.pool.ntp.org iburst\nserver 0.debian.pool.ntp.org\n"},
		"site servers, comments and repeats": {
			conf:    "# pool ignored.example\nserver ntp1.corp.example iburst\nserver ntp1.corp.example\npool 2.debian.pool.ntp.org iburst\n",
			sources: "server 192.0.2.123 iburst\npeer 127.0.0.1\n",
			want:    []string{"ntp1.corp.example", "192.0.2.123"},
		},
		"nothing": {},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if tt.conf != "" {
				writeTestFile(t, filepath.Join(root, chronyConf), []byte(tt.conf))
			}
			if tt.sources != "" {
				writeTestFile(t, filepath.Join(root, chronyDir, "site.sources"), []byte(tt.sources))
			}
			if got := (&Node{Root: root}).timeServers(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
