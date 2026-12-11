package installer

import "testing"

func TestAPIURLNeedsAHost(t *testing.T) {
	t.Parallel()
	for url, ok := range map[string]bool{
		"https://pve.example.org:8006": true, "https://pve.example.org": true, "https://192.0.2.10:8006": true, "https://[2001:db8::1]:8006": true,
		"https://-:::": false, "https://-": false, "https://a_b.example.org": false, "http://pve.example.org": false,
		"https://pve.example.org/": false, "https://pve.example.org:x": false, "https://": false, "pve.example.org": false,
	} {
		if got := validAPIURL(url); got != ok {
			t.Errorf("validAPIURL(%q) = %v, want %v", url, got, ok)
		}
	}
}
