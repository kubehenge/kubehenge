package templates

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Without Sigstore's answer the checks read the trusted root this package ships.
func TestTrustedRootFallsBackToTheShippedOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	trusted, err := trustedRoot(context.Background(), &Sources{}, filepath.Join(dir, "no-cosign"), dir)
	if err != nil || trusted.unfetched == nil {
		t.Fatalf("err %v, unfetched %v", err, trusted.unfetched)
	}
	got, err := os.ReadFile(trusted.path)
	if err != nil || !strings.Contains(string(got), "rekor.sigstore.dev") {
		t.Errorf("trusted root %q: %v", got, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = trustedRoot(cancelled, &Sources{}, filepath.Join(dir, "no-cosign"), dir); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled build: %v", err)
	}
}

// A failed fetch of the release metadata names the fetch and its address ahead of the TLS error.
func TestTUFErrorNamesTheFetch(t *testing.T) {
	t.Parallel()
	tls := "x509: certificate signed by unknown authority"
	for attempts, want := range map[int]string{
		0: "release metadata from https://tuf-repo-cdn.sigstore.dev refused: exit status 1: " + tls,
		5: "release metadata from https://tuf-repo-cdn.sigstore.dev unreachable after 5 tries: " + tls,
	} {
		if got := tufError(errors.New("exit status 1"), attempts, tls+"\n").Error(); got != want || !strings.Contains(got, tls) {
			t.Errorf("attempts %d: %q", attempts, got)
		}
	}
}
