package provisioner

import (
	"strings"
	"testing"
)

func TestDerivedSecretsOfClustersNamedAfterEachOtherDiffer(t *testing.T) {
	t.Parallel()
	owners := map[string]string{}
	for _, name := range []string{"web", "web-ingress", "web-proxmox", "web-ingress-ca", "web-proxmox-token"} {
		c := cluster()
		c.Name = name
		derived := make([]string, 0, len(providerSecretSuffixes)+2)
		derived = append(derived, IngressCAName(name), credentialsSecretName(c))
		for _, suffix := range providerSecretSuffixes {
			derived = append(derived, name+"-"+suffix)
		}
		for _, secret := range derived {
			if other, taken := owners[secret]; taken {
				t.Errorf("clusters %s and %s share the Secret %s", other, name, secret)
			}
			owners[secret] = name
		}
	}
}

func TestWorkloadPoolLengthHoldsTheUserID(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("a", MaxWorkloadPool)
	if err := ValidWorkloadPool(longest); err != nil {
		t.Fatal(err)
	}
	n, err := NamesFor(longest, "team-a", "web")
	if err != nil || len(n.User) > maxUserID {
		t.Errorf("user %q (%v)", n.User, err)
	}
	if err = ValidWorkloadPool(longest + "a"); err == nil {
		t.Error("a pool one character too long accepted")
	}
	nested := strings.Repeat("a", 20) + "/" + strings.Repeat("b", MaxWorkloadPool-21)
	if err = ValidWorkloadPool(nested); err != nil {
		t.Error(err)
	}
	if err = ValidWorkloadPool(nested + "b"); err == nil {
		t.Error("a nested pool one character too long accepted")
	}
}

func TestUserIDLimitCountsTheRealm(t *testing.T) {
	t.Parallel()
	// The user is kubehenge.<namespace>.<name>, so 10 + 1 + len(name) + 1 + len(namespace).
	for _, tc := range []struct {
		length int
		digest bool
	}{{length: maxUserID - len(userRealm), digest: false}, {length: maxUserID - len(userRealm) + 1, digest: true}} {
		name := strings.Repeat("a", tc.length-len("kubehenge.ns."))
		n, err := NamesFor("kubehenge", "ns", name)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(n.User, name); got == tc.digest {
			t.Errorf("a user of %d characters before the realm gave %q", tc.length, n.User)
		}
		if len(n.User) > maxUserID {
			t.Errorf("user %q is %d characters", n.User, len(n.User))
		}
	}
}

func TestLongestClusterNameKeepsEveryDerivedNameWithinALabel(t *testing.T) {
	t.Parallel()
	c := cluster()
	c.Name = strings.Repeat("a", MaxClusterName)
	proxies, err := helmChartProxies(c, &testCharts, "kubeadm", "local-lvm", CNI{}, &Addons{LoadBalancer: LoadBalancer{Enabled: true, Implementation: kubeVip, Addresses: []string{"10.0.0.100-10.0.0.120"}}})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range proxies {
		found = found || p.GetName() == kubeVipProviderProxy(c)
		if len(p.GetName()) > maxVMName {
			t.Errorf("proxy %s is %d characters", p.GetName(), len(p.GetName()))
		}
	}
	if !found {
		t.Error("kube-vip's provider proxy is not made")
	}
	for _, name := range []string{kubeVipProviderProxy(c), loadBalancerProxy(c), IngressCAName(c.Name), credentialsSecretName(c)} {
		if len(name) > maxVMName {
			t.Errorf("%s is %d characters", name, len(name))
		}
	}
}

func TestValidatorRefusesNamesAnIngressCannotHold(t *testing.T) {
	t.Parallel()
	for _, issuer := range []string{
		`"issuer": "ca"`,
		`"issuer": "acme-http01"`,
		`"issuer": "external", "issuerName": "vault"`,
	} {
		for domain, bad := range map[string]bool{
			"lab.example.org": false, "münchen.example.org": true, "Lab.example.org": false, "lab.example.org.": false, "xn--mnchen-3ya.example.org": false,
		} {
			errs := validateCertificates(certificatesCluster(`{"enabled": true, ` + issuer + `, "domain": "` + domain + `"}`))
			if (len(errs) > 0) != bad {
				t.Errorf("%s, domain %s: %v", issuer, domain, errs)
			}
		}
		for host, bad := range map[string]bool{"Grafana.Lab.Example.com.": false, "grafana.lab.example.org.": false, "grafana.münchen.org": true} {
			c := withAddons(certificatesCluster(`{"enabled": true, `+issuer+`, "domain": "lab.example.org"}`),
				map[string]string{headlampAddon: `{"enabled": true, "hostname": "` + host + `", "tlsSecret": "mine"}`})
			errs := validateCertificates(c)
			if (len(errs) > 0) != bad || (bad && !strings.Contains(errs.ToAggregate().Error(), "punycode")) {
				t.Errorf("%s, host name %s: %v", issuer, host, errs)
			}
		}
	}
}
