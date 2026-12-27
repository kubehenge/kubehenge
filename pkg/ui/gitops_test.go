package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestGitOpsNeedsTheKubeconfigRight(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("default", "one"), cluster("default", "two"))
	on := `{"enabled":true,"repository":{"url":"https://git.example.org/a.git"}}`
	withGitOps := func(name string) string {
		return strings.Replace(strings.Replace(createBody, `"web"`, `"`+name+`"`, 1), `"storage":`, `"gitops":`+on+`,"storage":`, 1)
	}
	dev := h.browser()
	dev.signIn("dev@pve")
	rec := dev.do("POST", "/api/clusters", withGitOps("a"))
	expect(t, rec, http.StatusForbidden)
	if !strings.Contains(rec.Body.String(), "Sys.Modify on /pool/kubehenge") {
		t.Fatalf("refusal = %s", rec.Body)
	}
	expect(t, dev.do("POST", "/api/clusters", strings.Replace(createBody, `"storage":`, `"gitops":{"enabled":false},"storage":`, 1)), http.StatusCreated)
	admin := h.browser()
	admin.signIn("admin@pve")
	expect(t, admin.do("POST", "/api/clusters", withGitOps("b")), http.StatusCreated)

	// dev holds Sys.Modify on one's pool, not on two's. Switching off needs no more than a change.
	change := `{"variables":{"gitops":` + on + `}}`
	expect(t, dev.do("PATCH", "/api/clusters/default/one", change), http.StatusOK)
	expect(t, dev.do("PATCH", "/api/clusters/default/two", change), http.StatusForbidden)
	expect(t, admin.do("PATCH", "/api/clusters/default/two", change), http.StatusOK)
	expect(t, dev.do("PATCH", "/api/clusters/default/two", change), http.StatusOK)
	expect(t, dev.do("PATCH", "/api/clusters/default/two", `{"variables":{"gitops":{"enabled":true,"repository":{"url":"https://git.example.org/b.git"}}}}`), http.StatusForbidden)
	expect(t, dev.do("PATCH", "/api/clusters/default/two", `{"variables":{"gitops":{"enabled":false}}}`), http.StatusOK)
}

// Rotating needs the kubeconfig right, makes a new key and shows it waiting until the repository
// takes it. A cluster whose GitOps reads its repository another way has no key to rotate.
func TestRotatingTheDeployKey(t *testing.T) {
	t.Parallel()
	mk := func(name, gitops string) []client.Object {
		c := cluster("default", name)
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: gitopsVariable, Value: apiextensionsv1.JSON{Raw: []byte(gitops)}})
		keys := &corev1.Secret{
			Namespace: "default", Name: name + "-gitops",
			Data: map[string][]byte{
				"identity":     []byte("PRIVATE"),
				"identity.pub": []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl kubehenge default/" + name + "\n"),
			},
		}
		return []client.Object{c, keys}
	}
	const key = `{"enabled":true,"auth":"deployKey","repository":{"url":"ssh://git@git.example.org/a/b.git"}}`
	h := newHarness(t, append(mk("one", key), mk("two", `{"enabled":true,"auth":"none","repository":{"url":"https://git.example.org/b.git"}}`)...)...)
	accepted := false
	now := time.Now()
	h.server.deployKeyProbes.Now = func() time.Time { return now }
	h.server.ProbeDeployKey = func(context.Context, *provisioner.GitOps, []byte) (bool, error) { return accepted, nil }
	viewer, admin := h.browser(), h.browser()
	viewer.signIn("viewer@pve")
	admin.signIn("admin@pve")

	expect(t, viewer.do("POST", "/api/clusters/default/one/gitops/rotate-key", ""), http.StatusForbidden)
	expect(t, admin.do("POST", "/api/clusters/default/two/gitops/rotate-key", ""), http.StatusConflict)
	rec := admin.do("POST", "/api/clusters/default/one/gitops/rotate-key", "")
	expect(t, rec, http.StatusOK)
	var v deployKeyView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.State != "waiting" || !strings.HasPrefix(v.DeployKey, "ssh-ed25519 ") || strings.Contains(v.DeployKey, "IOMqqnkV") || !strings.HasSuffix(v.DeployKey, "kubehenge default/one") {
		t.Fatalf("after rotating: %+v", v)
	}
	if strings.Contains(rec.Body.String(), "PRIVATE") {
		t.Fatal("the deploy key's private half is shown")
	}

	accepted = true
	now = now.Add(time.Minute)
	rec = viewer.do("GET", "/api/clusters/default/one/gitops/key", "")
	expect(t, rec, http.StatusOK)
	var seen deployKeyView
	if err := json.Unmarshal(rec.Body.Bytes(), &seen); err != nil || seen.State != "accepted" || seen.DeployKey != v.DeployKey {
		t.Fatalf("once the forge takes it: %+v, %v", seen, err)
	}
	now = now.Add(time.Minute)
	h.server.ProbeDeployKey = func(context.Context, *provisioner.GitOps, []byte) (bool, error) {
		return false, errors.New("reaching the repository: connection refused")
	}
	if rec = viewer.do("GET", "/api/clusters/default/one/gitops/key", ""); !strings.Contains(rec.Body.String(), `"state":"unknown"`) {
		t.Fatalf("an unreachable host: %s", rec.Body)
	}
}

func TestTrustingANewHostKeyNeedsTheRightTheRepositoryDoes(t *testing.T) {
	t.Parallel()
	const offered = "git.example.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"
	shown := `{"fingerprints":["` + provisioner.HostKeyFingerprints([]byte(offered))[0] + `"]}`
	keys := &corev1.Secret{
		Namespace: "default", Name: "one-gitops",
		Data: map[string][]byte{"known_hosts": []byte("old"), "new_known_hosts": []byte(offered)},
	}
	h := newHarness(t, cluster("default", "one"), keys)
	viewer, admin := h.browser(), h.browser()
	viewer.signIn("viewer@pve")
	admin.signIn("admin@pve")
	const path = "/api/clusters/default/one/gitops/trust-host-key"
	expect(t, viewer.do("POST", path, shown), http.StatusForbidden)
	expect(t, admin.do("POST", path, `{"fingerprints":["SHA256:other"]}`), http.StatusConflict)
	expect(t, admin.do("POST", path, shown), http.StatusNoContent)
	got := &corev1.Secret{}
	if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(keys), got); err != nil {
		t.Fatal(err)
	}
	if string(got.Data["known_hosts"]) != offered || got.Data["new_known_hosts"] != nil {
		t.Errorf("Secret %q", got.Data)
	}
}

func TestClusterShowsItsDeployKey(t *testing.T) {
	t.Parallel()
	c := cluster("default", "one")
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: gitopsVariable, Value: apiextensionsv1.JSON{
		Raw: []byte(`{"enabled":true,"repository":{"url":"ssh://git@git.example.org/a.git"},"knownHosts":"git.example.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"}`),
	}})
	keys := &corev1.Secret{
		Namespace: "default", Name: "one-gitops",
		Data: map[string][]byte{
			"identity":     []byte("PRIVATE"),
			"url":          []byte("ssh://git@git.example.org/a.git"),
			"identity.pub": []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl kubehenge default/one\n"),
		},
	}
	h := newHarness(t, c, keys)
	v := h.browser()
	v.signIn("viewer@pve")
	rec := v.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "PRIVATE") {
		t.Fatal("the deploy key's private half is shown")
	}
	var view clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.GitOps == nil || !strings.HasPrefix(view.GitOps.DeployKey, "ssh-ed25519 ") || !strings.HasPrefix(view.GitOps.DeployKeyFingerprint, "SHA256:") ||
		len(view.GitOps.HostKeys) != 1 || view.GitOps.HostKeys[0] != "ssh-ed25519 "+view.GitOps.DeployKeyFingerprint {
		t.Errorf("GitOps %+v", view.GitOps)
	}
}

func TestClusterHidesADeployKeyMadeForAnotherRepository(t *testing.T) {
	t.Parallel()
	c := cluster("default", "one")
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: gitopsVariable, Value: apiextensionsv1.JSON{
		Raw: []byte(`{"enabled":true,"repository":{"url":"ssh://git@git.example.org/b.git"}}`),
	}})
	keys := &corev1.Secret{
		Namespace: "default", Name: "one-gitops",
		Data: map[string][]byte{
			"identity":     []byte("PRIVATE"),
			"identity.pub": []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl kubehenge default/one\n"),
			"url":          []byte("ssh://git@git.example.org/a.git"),
		},
	}
	h := newHarness(t, c, keys)
	v := h.browser()
	v.signIn("viewer@pve")
	rec := v.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	var view clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.GitOps != nil && view.GitOps.DeployKey != "" {
		t.Errorf("a key made for another repository is shown: %+v", view.GitOps)
	}
}

func TestAnUnreadableDeployKeyKeepsTheRestOfGitOps(t *testing.T) {
	t.Parallel()
	c := cluster("default", "one")
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: gitopsVariable, Value: apiextensionsv1.JSON{
		Raw: []byte(`{"enabled":true,"knownHosts":"git.example.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"}`),
	}})
	keys := &corev1.Secret{Namespace: "default", Name: "one-gitops", Data: map[string][]byte{"identity.pub": []byte("damaged")}}
	h := newHarness(t, c, keys)
	v := h.browser()
	v.signIn("viewer@pve")
	rec := v.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	var view clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.GitOps == nil || view.GitOps.KeyState != "Key unreadable" || view.GitOps.DeployKey != "" || len(view.GitOps.HostKeys) != 1 {
		t.Errorf("GitOps %+v", view.GitOps)
	}
}
