package provisioner

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestFindingsLine(t *testing.T) {
	got := findingsLine([]scanFinding{
		{namespace: "a", high: 2},
		{namespace: "b", critical: 1},
		{namespace: "b", high: 1},
		{namespace: "c", high: 1},
		{namespace: "d", high: 1},
		{namespace: "e"},
	})
	want := "1 critical and 5 high with a fix, in b (1 critical, 1 high), a (0 critical, 2 high), c (0 critical, 1 high), 1 more namespaces"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := findingsLine([]scanFinding{{namespace: "a"}}); got != "no critical or high vulnerability with a fix" {
		t.Errorf("a clean cluster: %q", got)
	}
}

func TestVulnerabilityCondition(t *testing.T) {
	now := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
	found := []scanFinding{{namespace: "a", critical: 1}}
	for name, c := range map[string]struct {
		reports []scanFinding
		updated time.Time
		shared  bool
		status  metav1.ConditionStatus
		says    string
	}{
		"fresh":       {found, now.Add(-time.Hour), false, metav1.ConditionTrue, "in a (1 critical, 0 high)"},
		"old list":    {found, now.Add(-96 * time.Hour), false, metav1.ConditionTrue, "The vulnerability list is old, from 2027-01-06"},
		"server gone": {found, time.Time{}, true, metav1.ConditionTrue, "Waiting for the shared scanner on the services cluster"},
		"nothing yet": {nil, time.Time{}, false, metav1.ConditionUnknown, "waiting for the vulnerability list from the scanner"},
	} {
		got := vulnerabilityCondition(c.reports, c.updated, c.shared, now)
		if got.Status != c.status || !strings.Contains(got.Message, c.says) {
			t.Errorf("%s: %s %q", name, got.Status, got.Message)
		}
	}
}

func TestScanningSources(t *testing.T) {
	trivy := map[string]any{}
	scanningSources(trivy, []RegistryMirror{{Registry: "*", Endpoints: []string{"http://mirror.test:5000/v2/all"}}})
	if trivy["dbRegistry"] != "mirror.test:5000" || trivy["dbRepository"] != "all/aquasecurity/trivy-db" || trivy["dbRepositoryInsecure"] != "true" {
		t.Errorf("the list comes from %v/%v", trivy["dbRegistry"], trivy["dbRepository"])
	}
}
