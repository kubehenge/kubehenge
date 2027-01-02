package provisioner

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestALocationWithoutATokenSaysWhetherItAnswers(t *testing.T) {
	t.Parallel()
	srv := berlinPVE(t)
	k, c := keeperOf(t, locationObject("berlin", srv.URL, nil))
	if err := k.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	l, err := ReadLocation(t.Context(), c, "kubehenge-system", "berlin")
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]metav1.ConditionStatus{LocationReachable: metav1.ConditionTrue, LocationTokenAccepted: metav1.ConditionFalse} {
		if got := meta.FindStatusCondition(l.Status.Conditions, kind); got == nil || got.Status != want {
			t.Errorf("%s = %+v, want %s", kind, got, want)
		}
	}
}
