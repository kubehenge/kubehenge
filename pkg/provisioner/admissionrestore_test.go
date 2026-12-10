package provisioner

import (
	"strings"
	"testing"
)

func TestAdmissionRefusesAnotherEtcdRestoreWhileOneRuns(t *testing.T) {
	t.Parallel()
	old := storedCluster("team-a", "web", "ceph")
	old.Annotations = map[string]string{EtcdRestoreAnnotation: `{"snapshot":"a"}`}
	h, _ := hooksFor(t, old)
	c := old.DeepCopy()
	c.Annotations[EtcdRestoreAnnotation] = `{"snapshot":"b"}`
	if err := updateOf(t, h, old, c); err == nil || !strings.Contains(err.Error(), "an etcd restore is already running") {
		t.Errorf("a different restore request while one runs: %v", err)
	}
}

func TestAdmissionAdmitsWhatTheRestoreControllerWrites(t *testing.T) {
	t.Parallel()
	old := storedCluster("team-a", "web", "ceph")
	old.Annotations = map[string]string{EtcdRestoreAnnotation: `{"snapshot":"a"}`}
	h, _ := hooksFor(t, old)
	for name, change := range map[string]func(map[string]string){
		"the same request again": func(map[string]string) {},
		"the status recorded":    func(a map[string]string) { a[EtcdRestoreStatusAnnotation] = "{}" },
		"the request taken away": func(a map[string]string) { delete(a, EtcdRestoreAnnotation) },
		"the request emptied":    func(a map[string]string) { a[EtcdRestoreAnnotation] = "" },
	} {
		c := old.DeepCopy()
		change(c.Annotations)
		if err := updateOf(t, h, old, c); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

func TestAdmissionAdmitsARestoreAfterTheLastEnded(t *testing.T) {
	t.Parallel()
	old := storedCluster("team-a", "web", "ceph")
	old.Annotations = map[string]string{EtcdRestoreStatusAnnotation: "{}"}
	h, _ := hooksFor(t, old)
	c := old.DeepCopy()
	c.Annotations[EtcdRestoreAnnotation] = `{"snapshot":"b"}`
	if err := updateOf(t, h, old, c); err != nil {
		t.Errorf("a new restore after one ended: %v", err)
	}
}
