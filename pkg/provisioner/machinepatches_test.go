package provisioner

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

var updateMachinePatches = flag.Bool("update-machine-patches", false, "write machine-patches.json in testdata anew")

// scripts/keeps-machines.sh compares this file between releases.
const machinePatchesGolden = "testdata/machine-patches.json"

func TestMachinePatches(t *testing.T) {
	t.Parallel()
	const (
		nodeSite = `"files":[{"path":"/etc/kubehenge/node-site.sh","content":"\nKUBEHENGE_PROXY\n"}]`
		proxyEnv = `{"HTTPS_PROXY":"http://proxy.example.org:3128"}`
		extraEnv = `"clusterConfiguration":{"apiServer":{"extraEnvs":[{"name":"HTTPS_PROXY","value":"http://proxy.example.org:3128"}]}}`
	)
	talos := func(docs ...string) string {
		raw, err := json.Marshal(docs)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	machine := `{"kind":"ProxmoxMachineTemplate"}`
	got := map[string]json.RawMessage{}
	for _, d := range []struct {
		distribution          templates.Distribution
		version               string
		controlPlane, workers string
	}{
		{
			templates.Kubeadm, "v1.36.5",
			`{"kind":"KubeadmControlPlaneTemplate","spec":{"template":{"spec":{"kubeadmConfigSpec":{` + nodeSite + `,` + extraEnv + `}}}}}`,
			`{"kind":"KubeadmConfigTemplate","spec":{"template":{"spec":{` + nodeSite + `}}}}`,
		},
		{
			templates.RKE2, "v1.36.5+rke2r1",
			`{"kind":"RKE2ControlPlaneTemplate","spec":{"template":{"spec":{` + nodeSite + `}}}}`,
			`{"kind":"RKE2ConfigTemplate","spec":{"template":{"spec":{` + nodeSite + `}}}}`,
		},
		{
			templates.K3s, "v1.36.5+k3s1",
			`{"kind":"KThreesControlPlaneTemplate","spec":{"template":{"spec":{"kthreesConfigSpec":{` + nodeSite + `}}}}}`,
			`{"kind":"KThreesConfigTemplate","spec":{"template":{"spec":{` + nodeSite + `}}}}`,
		},
		{
			templates.Talos, "v1.36.5",
			`{"kind":"TalosControlPlaneTemplate","spec":{"template":{"spec":{"controlPlaneConfig":{"controlplane":{"strategicPatches":` +
				talos(`{"machine":{"env":`+proxyEnv+`}}`, `{"kind":"KubeAPIServerConfig","env":`+proxyEnv+`}`) + `}}}}}}`,
			`{"kind":"TalosConfigTemplate","spec":{"template":{"spec":{"strategicPatches":` + talos(`{"machine":{"env":`+proxyEnv+`}}`) + `}}}}`,
		},
	} {
		for _, site := range []string{"plain", "mirror and proxy"} {
			vars := map[string]string{NodeOSVariable: `{"family":"almalinux","release":"10"}`}
			if site != "plain" {
				vars["oidc"] = `[{"issuerURL":"https://sso.example.net","clientID":"kubernetes"}]`
			}
			c := settledCluster("golden", d.version, vars)
			c.Spec.Topology.ClassRef.Name = ClassPrefix + string(d.distribution)
			at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			c.Annotations = map[string]string{NodeImageAnnotation: at.Format(time.RFC3339), TalosImageAnnotation: "v1.13.12"}
			class := &clusterv1.ClusterClass{}
			class.Namespace, class.Name = "kubehenge-system", c.Spec.Topology.ClassRef.Name
			if d.distribution != templates.Talos {
				line, err := MachineLine(string(d.distribution), d.version, templates.DefaultNodeOS)
				if err != nil {
					t.Fatal(err)
				}
				builds, err := NodeImageBuilds{templates.LineKey(line): {at}}.Encode()
				if err != nil {
					t.Fatal(err)
				}
				class.Annotations = map[string]string{NodeImageBuildsAnnotation: builds}
			}
			scheme := runtime.NewScheme()
			for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, clusterv1.AddToScheme} {
				if err := add(scheme); err != nil {
					t.Fatal(err)
				}
			}
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(c, class).Build()
			releases := &ReleaseChecksums{Pins: ReleasePins{d.version: {File: strings.Repeat("a", 64), Script: strings.Repeat("b", 64)}}}
			h := &Hooks{Reader: kube, Client: kube, ClassNamespace: "kubehenge-system", Releases: releases}
			if site != "plain" {
				h.Egress = Egress{URL: credentialedProxy}
				releases.Mirror = func() ReleaseMirror {
					return ReleaseMirror{URL: "https://mirror.example.org", CABundle: "the mirror's authority\n"}
				}
			}
			raw, err := json.Marshal(map[string]any{
				"cluster":           map[string]any{"name": c.Name, "namespace": c.Namespace},
				"controlPlane":      map[string]any{"version": d.version},
				"machineDeployment": map[string]any{"version": d.version},
			})
			if err != nil {
				t.Fatal(err)
			}
			builtins := []runtimehooksv1.Variable{{Name: runtimehooksv1.BuiltinsName, Value: apiextensionsv1.JSON{Raw: raw}}}
			req := &runtimehooksv1.GeneratePatchesRequest{Variables: builtins}
			for role, object := range []string{d.controlPlane, d.workers, machine} {
				req.Items = append(req.Items, runtimehooksv1.GeneratePatchesRequestItem{
					UID:       types.UID([]string{"control plane", "workers", "machine"}[role]),
					Object:    runtime.RawExtension{Raw: []byte(object)},
					Variables: builtins,
				})
			}
			resp := &runtimehooksv1.GeneratePatchesResponse{}
			h.GeneratePatches(t.Context(), req, resp)
			if resp.Status != runtimehooksv1.ResponseStatusSuccess {
				t.Fatalf("%s, %s: %s", d.distribution, site, resp.Message)
			}
			for _, item := range resp.Items {
				got[string(d.distribution)+", "+site+", "+string(item.UID)] = item.Patch
			}
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(got); err != nil {
		t.Fatal(err)
	}
	if *updateMachinePatches {
		if err := os.WriteFile(machinePatchesGolden, out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(machinePatchesGolden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Error("this change replaces every such machine on upgrade. If meant: go test ./pkg/provisioner -run TestMachinePatches -update-machine-patches")
	}
}
