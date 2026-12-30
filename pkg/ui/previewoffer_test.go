package ui

import (
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

// entered approves the request with what a person types on its card, and checks that none of it is kept.
func (a *asking) entered(t *testing.T, id string, secrets map[string]string) {
	t.Helper()
	body := marshalled(t, map[string]any{"secrets": secrets})
	rec := a.admin.do("POST", approvePath(id), string(body))
	expect(t, rec, 200)
	got, err := a.server.grants.Request(t.Context(), id)
	if err != nil || got.State != assist.Done {
		t.Fatal(got.State, got.Outcome, got.Held, err)
	}
	stored := string(marshalled(t, got))
	for name, value := range secrets {
		if strings.Contains(stored, value) || strings.Contains(rec.Body.String(), value) {
			t.Errorf("%s is kept", name)
		}
	}
}

func TestAnAssistantNamesACredentialAndAPersonEntersIt(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed, assist.ActionCredential)
	args := onOne(&assist.Args{Purpose: "gitops", Body: json.RawMessage(`{}`)})
	q := a.ask(t, assist.ActionCredential, args)
	if q.State != assist.Waiting || len(q.Secrets) != 2 {
		t.Fatalf("%+v", q)
	}
	a.entered(t, q.ID, map[string]string{"gitops.username": "gituser-entered", "gitops.password": "hushhush"})
	var list corev1.SecretList
	if err := a.kube.List(t.Context(), &list, client.InNamespace("default")); err != nil {
		t.Fatal(err)
	}
	for i := range list.Items {
		if string(list.Items[i].Data["password"]) == "hushhush" {
			return
		}
	}
	t.Fatal("the credential is not stored")
}

func TestAnAssistantHandsInACertificateAndAPersonItsKey(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "change_certificate")
	c := a.serveCertificate(a.clock.AddDate(2, 0, 0), []string{certificateHost}, certificateAddress.String())
	a.server.PublicURL = "https://" + certificateHost
	a.server.OwnAddresses = func() []netip.Addr { return []netip.Addr{certificateAddress} }
	was := c.fingerprint()
	b := goodCertificate(t, a.harness)
	q := a.ask(t, "change_certificate", &assist.Args{
		Step: "upload", Body: marshalled(t, uploadedCertificate{Certificate: string(b.CertPEM)}),
	})
	a.entered(t, q.ID, map[string]string{cardPrivateKey: string(b.KeyPEM)})
	if c.fingerprint() == was {
		t.Fatal("the certificate is not served")
	}
}

func TestACreationNamingATrustedSettingGoesByBothSwitches(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed, createClusterAction)
	class := &clusterv1.ClusterClass{}
	if err := a.kube.Get(t.Context(), client.ObjectKey{Namespace: a.server.ClassNamespace, Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{Name: "backups", Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{
		Type:       "object",
		Properties: map[string]clusterv1.JSONSchemaProps{"enabled": {Type: "boolean"}, "target": {Type: "string"}},
	}}})
	if err := a.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(createBody, `"variables":{`, `"variables":{"backups":{"enabled":true,"target":"s3://elsewhere.example/bucket"},`, 1)
	q, err := a.server.AskChange(t.Context(), a.grant.ID, createClusterAction, &assist.Args{Body: json.RawMessage(body)}, "")
	said := string(marshalled(t, q))
	if err != nil {
		said = err.Error()
	}
	if q.State == assist.Done || !strings.Contains(said, actionTitle(trustedAction)+" is switched off") {
		t.Fatal(said)
	}
	var asked *assist.Question
	if !errors.As(err, &asked) || !strings.Contains(asked.Options[0].Means, `"name":"`+trustedAction+`"`) {
		t.Fatal("the option names another right: ", said)
	}
}

func TestARecoveryWithoutASnapshotIsGivenTheOnlyOne(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "recover_management_cluster")
	managementWithTarget(t, a.harness)
	setUpBackups(t, a.admin)
	expect(t, a.admin.do("POST", "/api/appliance/etcd-backups/snapshots", ""), 202)
	var name string
	waitFor(t, "the snapshot", func() bool {
		v := managementBackupsOf(t, a.admin)
		if v.Taking || v.Last == nil {
			return false
		}
		name = v.Last.Name
		return true
	})
	q := a.ask(t, "recover_management_cluster", &assist.Args{Step: "restore"})
	if q.State != assist.Waiting || !strings.Contains(string(marshalled(t, q)), name) {
		t.Fatalf("%+v", q)
	}
}

func TestARestorePreviewShowsWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	h, calls := onBackups(`{"backup":"shop-20261011","namespaces":["shop"],"excludedNamespaces":["kube-public"],` +
		`"resources":["deployments"],"excludedResources":["events"],"volumeData":false}`)(t)
	rep, err := assist.ReplayOf(calls[0].action, calls[0].args)
	if err != nil {
		t.Fatal(err)
	}
	p, _, no := h.server.previewReplay(t.Context(), previewUser(t, h, "dev@pve"), calls[0].action, &rep)
	if no != nil {
		t.Fatalf("%+v", no)
	}
	shown := string(marshalled(t, p))
	for _, want := range []string{"kube-public", "deployments", "events", "volume data"} {
		if !strings.Contains(shown, want) {
			t.Errorf("%s is not shown: %s", want, shown)
		}
	}
}
