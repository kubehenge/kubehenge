package appliance

import (
	"strings"
	"testing"
)

func TestEgressWarnings(t *testing.T) {
	t.Parallel()
	s := &Settings{}
	if got := s.EgressWarnings(); len(got) != 0 {
		t.Errorf("no proxy: %v", got)
	}
	s.Proxy = &Proxy{URL: "http://proxy.example.org:3128", User: "u", Password: "p"}
	if got := s.EgressWarnings(); len(got) != 1 || !strings.Contains(got[0], "needs none") {
		t.Errorf("a proxy with credentials: %v", got)
	}
	s.Proxy = &Proxy{URL: "http://proxy.example.org:3128"}
	s.ReleaseMirror = &ReleaseMirror{URL: "https://10.1.1.1/releases"}
	if got := s.EgressWarnings(); len(got) != 1 || !strings.Contains(got[0], "10.1.1.1") {
		t.Errorf("an internal release mirror: %v", got)
	}
	s.Proxy.NoProxy = []string{"10.1.1.0/24"}
	if got := s.EgressWarnings(); len(got) != 0 {
		t.Errorf("a mirror in the exceptions: %v", got)
	}
}
