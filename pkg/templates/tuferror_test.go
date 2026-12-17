package templates

import (
	"errors"
	"strings"
	"testing"
)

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
