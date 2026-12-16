package provisioner

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

func relayProxy(fallbacks []string, image string) copyProxy {
	return copyProxy{
		on: true, image: image, owner: 4242, pool: "p", holders: "h",
		endpoint: Endpoint{URL: "https://pve1.example.org:8006", Fallbacks: fallbacks},
	}
}

func TestCloudControllerManagerReachesProxmoxThroughTheRelayOnlyWithFallbacks(t *testing.T) {
	t.Parallel()
	two := []string{"https://pve2.example.org:8006", "https://pve3.example.org"}
	for name, c := range map[string]struct {
		proxy     copyProxy
		wantRelay bool
	}{
		"one node":         {relayProxy(nil, testCSIProxy), false},
		"several nodes":    {relayProxy(two, testCSIProxy), true},
		"no image known":   {relayProxy(two, ""), false},
		"relay is for all": {relayProxy(two[:1], testCSIProxy), true},
	} {
		ccm, csi := proxmoxValues("local-lvm", &Addons{copyProxy: c.proxy})
		init, has := ccm["initContainers"].([]any)
		if has != c.wantRelay {
			t.Fatalf("%s: initContainers on the cloud controller manager = %v, want %v", name, has, c.wantRelay)
		}
		if has {
			relay, ok := init[0].(map[string]any)
			if !ok {
				t.Fatalf("%s: relay is %T", name, init[0])
			}
			if relay["name"] != pveRelayName || relay["restartPolicy"] != string(corev1.ContainerRestartPolicyAlways) || relay["image"] != testCSIProxy {
				t.Errorf("%s: relay = %v", name, relay)
			}
			if relay["startupProbe"] == nil || !slices.Contains(argsOf(t, relay), any("--listen="+pveRelayAddress)) {
				t.Errorf("%s: relay = %v", name, relay)
			}
			args := argsOf(t, relay)
			if args[0] != "pve-proxy" || !slices.Contains(args, any("--proxmox-fallback-urls="+strings.Join(c.proxy.endpoint.Fallbacks, ","))) {
				t.Errorf("%s: relay args = %v", name, args)
			}
		}
		creds := Credentials{TokenID: "t@pve!c", TokenSecret: "s", VolumeOwner: 4242, Region: "lab"}
		s, err := resourceSetSecret(cluster(), c.proxy.endpoint, creds, &Addons{copyProxy: c.proxy})
		if err != nil {
			t.Fatal(err)
		}
		var inner corev1.Secret
		if err = yaml.UnmarshalStrict(s.Data["kubehenge-proxmox.yaml"], &inner); err != nil {
			t.Fatal(err)
		}
		var cfg proxmoxConfig
		if err = yaml.UnmarshalStrict([]byte(inner.StringData["ccm.yaml"]), &cfg); err != nil {
			t.Fatal(err)
		}
		want := "https://pve1.example.org:8006/api2/json"
		if c.wantRelay {
			want = "http://127.0.0.1:18006/api2/json"
		}
		if cfg.Clusters[0].URL != want {
			t.Errorf("%s: ccm.yaml names %s, want %s", name, cfg.Clusters[0].URL, want)
		}
		csiInit, ok := csi["initContainers"].([]any)
		if !ok || len(csiInit) == 0 {
			t.Fatalf("%s: the CSI plugin has no initContainers", name)
		}
		proxyArgs := argsOf(t, csiInit[0])
		if got := slices.Contains(proxyArgs, any("--proxmox-fallback-urls="+strings.Join(c.proxy.endpoint.Fallbacks, ","))); got != (len(c.proxy.endpoint.Fallbacks) > 0) {
			t.Errorf("%s: the CSI proxy's fallback argument present = %v, args %v", name, got, proxyArgs)
		}
	}
}

func argsOf(t *testing.T, container any) []any {
	t.Helper()
	m, ok := container.(map[string]any)
	if !ok {
		t.Fatalf("container is %T", container)
	}
	args, ok := m["args"].([]any)
	if !ok {
		t.Fatalf("args are %T", m["args"])
	}
	return args
}

func TestCSIPluginGetsTheRelayWhenTheCopyProxyIsOff(t *testing.T) {
	t.Parallel()
	proxy := relayProxy([]string{"https://pve2.example.org:8006"}, testCSIProxy)
	proxy.on = false
	_, csi := proxmoxValues("local-lvm", &Addons{copyProxy: proxy})
	init, ok := csi["initContainers"].([]any)
	if !ok || len(init) != 1 {
		t.Fatalf("initContainers on the CSI plugin = %v", csi["initContainers"])
	}
	if args := argsOf(t, init[0]); args[0] != "pve-proxy" || !slices.Contains(args, any("--listen="+csiProxyAddress)) {
		t.Errorf("relay args = %v", args)
	}
	creds := Credentials{TokenID: "t@pve!c", TokenSecret: "s", VolumeOwner: 4242, Region: "lab"}
	s, err := resourceSetSecret(cluster(), proxy.endpoint, creds, &Addons{copyProxy: proxy})
	if err != nil {
		t.Fatal(err)
	}
	var inner corev1.Secret
	if err = yaml.UnmarshalStrict(s.Data["kubehenge-proxmox.yaml"], &inner); err != nil {
		t.Fatal(err)
	}
	var cfg proxmoxConfig
	if err = yaml.UnmarshalStrict([]byte(inner.StringData[csiConfigKey]), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Clusters[0].URL != csiRelayURL {
		t.Errorf("the CSI plugin's configuration names %s, want %s", cfg.Clusters[0].URL, csiRelayURL)
	}
}
