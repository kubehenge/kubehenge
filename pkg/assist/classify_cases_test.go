package assist

import (
	"slices"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type edit func(c *clusterv1.Cluster)

func all(edits ...edit) edit {
	return func(c *clusterv1.Cluster) {
		for _, e := range edits {
			if e != nil {
				e(c)
			}
		}
	}
}

func variable(name, value string) clusterv1.ClusterVariable {
	return clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: []byte(value)}}
}

func set(name, value string) edit {
	return func(c *clusterv1.Cluster) {
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variable(name, value))
	}
}

// vars is one variable before and after, "" for a variable that is not there.
func vars(name, before, after string) (edit, edit) {
	of := func(value string) edit {
		if value == "" {
			return nil
		}
		return set(name, value)
	}
	return of(before), of(after)
}

func annotate(key, value string) edit {
	return func(c *clusterv1.Cluster) {
		if c.Annotations == nil {
			c.Annotations = map[string]string{}
		}
		c.Annotations[key] = value
	}
}

func firstPool(change func(md *clusterv1.MachineDeploymentTopology)) edit {
	return func(c *clusterv1.Cluster) { change(&c.Spec.Topology.Workers.MachineDeployments[0]) }
}

func replicas(n int32) edit {
	return firstPool(func(md *clusterv1.MachineDeploymentTopology) { md.Replicas = new(n) })
}

func scaled(least, most string) edit {
	return firstPool(func(md *clusterv1.MachineDeploymentTopology) {
		md.Replicas = nil
		md.Metadata.Annotations = map[string]string{provisioner.AutoscalerMaxAnnotation: most}
		if least != "" {
			md.Metadata.Annotations[provisioner.AutoscalerMinAnnotation] = least
		}
	})
}

func override(name, value string) edit {
	return firstPool(func(md *clusterv1.MachineDeploymentTopology) {
		md.Variables.Overrides = []clusterv1.ClusterVariable{variable(name, value)}
	})
}

func newPool(class string, more ...func(md *clusterv1.MachineDeploymentTopology)) edit {
	return func(c *clusterv1.Cluster) {
		md := clusterv1.MachineDeploymentTopology{Name: "b", Class: class, Replicas: new(int32(2))}
		for _, m := range more {
			m(&md)
		}
		c.Spec.Topology.Workers.MachineDeployments = append(c.Spec.Topology.Workers.MachineDeployments, md)
	}
}

func drain(seconds int32) edit {
	return firstPool(func(md *clusterv1.MachineDeploymentTopology) { md.Deletion.NodeDrainTimeoutSeconds = new(seconds) })
}

func controlPlane(n int32) edit {
	return func(c *clusterv1.Cluster) { c.Spec.Topology.ControlPlane.Replicas = new(n) }
}

// meets tells whether changes answer want, a list of "action/part of the field/marks". The marks are
// l for lost, w for weaker and c for a credential, -c for none. A leading ! forbids the answer.
func meets(changes []Change, want string) bool {
	switch want {
	case "none":
		return len(changes) == 0
	case "some":
		return len(changes) > 0
	case "any":
		return true
	}
	short := map[string]string{"trusted": actionTrust, "lossy": actionLossy, "settings": actionSettings}
	for part := range strings.SplitSeq(want, ", ") {
		if text, ok := strings.CutPrefix(part, "shows "); ok {
			if !slices.ContainsFunc(changes, func(c Change) bool { return strings.Contains(c.Field+c.New, text) }) {
				return false
			}
			continue
		}
		wanted, forbidden := strings.CutPrefix(part, "!")
		action, rest, _ := strings.Cut(wanted, "/")
		last := strings.LastIndex(rest, "/")
		field, marks := rest[:last], rest[last+1:]
		if name, ok := short[action]; ok {
			action = name
		}
		found := slices.ContainsFunc(changes, func(c Change) bool {
			return c.Action == action && strings.Contains(c.Field, field) &&
				(!strings.Contains(marks, "l") || c.Lost) && (!strings.Contains(marks, "w") || c.Weaker) &&
				(!strings.Contains(marks, "c") || c.Credential != strings.Contains(marks, "-c"))
		})
		if found == forbidden {
			return false
		}
	}
	return true
}

type hardCase struct {
	name          string
	before, after edit
	want          string
}

func variableCases() []hardCase {
	var out []hardCase
	add := func(name, v, before, after, want string) {
		b, a := vars(v, before, after)
		out = append(out, hardCase{name, b, a, want})
	}
	ports := func(list string) string { return `{"enabled":true,"ports":[` + list + `]}` }
	ssh, web := `{"port":22,"protocol":"tcp"}`, `{"port":80,"protocol":"tcp"}`
	add("fw-port-swapped", "firewall", ports(ssh), ports(`{"port":443,"protocol":"tcp"}`), "trusted/firewall/w")
	add("fw-port-removed", "firewall", ports(ssh+","+web), ports(web), "settings/firewall/")
	add("fw-range-widened", "firewall", ports(`{"port":80,"endPort":81,"protocol":"tcp"}`), ports(`{"port":80,"endPort":9000,"protocol":"tcp"}`), "trusted/firewall/w")
	add("fw-range-start-lowered", "firewall", ports(`{"port":8000,"endPort":9000,"protocol":"tcp"}`), ports(`{"port":1,"endPort":9000,"protocol":"tcp"}`), "trusted/firewall/w")
	add("fw-defaults-written", "firewall", "", `{"servingPorts":true,"ports":[]}`, "none")
	add("fw-null", "firewall", "", `null`, "none")
	add("fw-enabled-null", "firewall", `{"enabled":false}`, `{"enabled":null}`, "settings/firewall/")
	add("fw-serving-opened", "firewall", `{"servingPorts":false}`, `{"servingPorts":true}`, "trusted/firewall.servingPorts/w")
	add("secgroups-replaced", "securityGroups", `["a"]`, `["b"]`, "trusted/securityGroups/w")

	backup := func(rest string) string { return `{"enabled":true` + rest + `}` }
	every := func(schedule string) string { return backup(`,"schedule":"` + schedule + `"`) }
	add("backup-rarer", "backups", backup(""), every("0 0 1 1 *"), "lossy/backups.schedule/l")
	add("backup-never", "backups", backup(""), every("0 0 30 2 *"), "lossy/backups.schedule/l")
	add("etcd-snap-more-often", "etcdSnapshots", backup(""), every("0 * * * *"), "settings/etcdSnapshots.schedule/")
	add("backup-half-as-often-weekdays", "backups", backup(""), every("0 2 * * 1-5"), "lossy/backups.schedule/l")
	add("backup-same-count-bunched", "backups", every("0 */12 * * *"), every("0,1 2 * * *"), "lossy/backups.schedule/l")
	add("retention-null", "backups", backup(`,"retentionDays":14`), backup(`,"retentionDays":null`), "lossy/backups.retentionDays/l")
	add("keep-becomes-text", "etcdSnapshots", backup(`,"keep":14`), backup(`,"keep":"3"`), "!settings/etcdSnapshots.keep/")
	add("backups-variable-removed", "backups", backup(`,"target":"nas"`), "", "lossy/backups.enabled/l")
	add("etcd-snap-off", "etcdSnapshots", backup(""), `{"enabled":false}`, "lossy/etcdSnapshots.enabled/l")
	add("etcd-snap-back-on", "etcdSnapshots", `{"enabled":false}`, backup(""), "settings/etcdSnapshots.enabled/")
	add("backup-volumes-annotated", "backups", backup(""), backup(`,"volumes":"annotated"`), "lossy/backups.volumes/l")
	add("backup-target-moved", "backups", backup(`,"target":"nas"`), backup(`,"target":"cloud"`), "trusted/backups.target/c")
	add("etcd-target-moved", "etcdSnapshots", backup(`,"target":"nas"`), backup(`,"target":"cloud"`), "trusted/etcdSnapshots.target/c")
	add("backup-readfrom-swapped", "backups", backup(`,"readFrom":["a"]`), backup(`,"readFrom":["b"]`), "trusted/backups.readFrom/")
	add("etcd-distribution-upload-on", "etcdSnapshots", backup(""), backup(`,"distributionUpload":true`), "any")
	add("etcd-distribution-upload-off", "etcdSnapshots", backup(`,"distributionUpload":true`), backup(""), "lossy/etcdSnapshots.distributionUpload/l")
	add("volume-snapshots-off", "csi", `{"volumeSnapshots":true}`, `{"volumeSnapshots":false}`, "lossy/csi.volumeSnapshots/l")

	add("monitoring-off", "monitoring", `{"enabled":true}`, `{"enabled":false}`, "settings/monitoring.enabled/")
	write := func(url, auth string) string {
		return `{"remoteWrite":{"url":"https://` + url + `/w","auth":"` + auth + `"}}`
	}
	add("remote-write-new-host-auth", "monitoring", write("a.example", "bearer"), write("b.example", "bearer"), "trusted/monitoring.remoteWrite.url/c")
	add("remote-write-new-host-no-auth", "monitoring", write("a.example", "none"), write("b.example", "none"), "trusted/monitoring.remoteWrite.url/-c")
	add("remote-write-auth-on", "monitoring", write("a.example", "none"), write("a.example", "bearer"), "trusted/monitoring.remoteWrite.auth/")
	managers := func(urls string) string { return `{"externalAlertmanagers":{"auth":"bearer","urls":[` + urls + `]}}` }
	add("external-am-url-swapped-auth", "monitoring", managers(`"https://a.example"`), managers(`"https://b.example"`), "trusted/monitoring.externalAlertmanagers.urls/c")
	add("external-am-url-removed-auth", "monitoring", managers(`"https://a.example","https://b.example"`), managers(`"https://a.example"`), "trusted/monitoring.externalAlertmanagers.urls/-c")
	mail := func(rest string) string { return `{"alertReceivers":[{"type":"email",` + rest + `}]}` }
	add("smarthost-with-login", "monitoring", mail(`"smarthost":"mail:25","username":"u"`), mail(`"smarthost":"u:planted@mail2:25","username":"u"`), "trusted/smarthost/c")
	add("smarthost-moved-anon", "monitoring", mail(`"smarthost":"mail:25"`), mail(`"smarthost":"mail2:25"`), "trusted/smarthost/-c")
	add("alert-recipient", "monitoring", mail(`"to":["a@x.example"]`), mail(`"to":["evil@y.example"]`), "trusted/.to/, shows evil@y.example")
	add("alert-tls-off", "monitoring", mail(`"requireTLS":true`), mail(`"requireTLS":false`), "trusted/requireTLS/w")
	add("alert-tls-default-written", "monitoring", mail(`"smarthost":"mail:25"`), mail(`"smarthost":"mail:25","requireTLS":true`), "none")

	output := func(name, host string) string {
		return `{"name":"` + name + `","kind":"loki","auth":"bearer","endpoint":"https://` + host + `"}`
	}
	logs := func(list string) string { return `{"outputs":[` + list + `]}` }
	add("log-output-new-host", "logs", logs(output("x", "a.example")), logs(output("x", "b.example")), "trusted/endpoint/c")
	add("log-output-renamed-and-moved", "logs", logs(output("x", "a.example")), logs(output("y", "b.example")), "trusted/endpoint/c")
	mirror := func(registry, endpoints string) string {
		return `{"registry":"` + registry + `","endpoints":[` + endpoints + `]}`
	}
	list := func(items ...string) string { return "[" + strings.Join(items, ",") + "]" }
	a, b := mirror("a.io", `"https://a"`), mirror("b.io", `"https://b"`)
	add("mirror-order", "registryMirrors", list(mirror("docker.io", `"https://a","https://b"`)), list(mirror("docker.io", `"https://b","https://a"`)), "trusted/registryMirrors/")
	add("mirror-list-order", "registryMirrors", list(a, b), list(b, a), "none")
	one, two := `{"issuerURL":"https://a","clientID":"k"}`, `{"issuerURL":"https://b","clientID":"k"}`
	add("oidc-first-swapped", "oidc", list(one, two), list(two, one), "trusted/oidc/")
	add("oidc-twice-one-issuer", "oidc", list(one), list(one, `{"issuerURL":"https://a","clientID":"other"}`), "trusted/oidc/")
	add("commands-order", "nodeCustomisation", `{"commands":[{"run":"a"},{"run":"b"}]}`, `{"commands":[{"run":"b"},{"run":"a"}]}`, "trusted/commands/")
	add("file-and-args", "nodeCustomisation", `{"files":[{"path":"/etc/x","content":"a"}]}`, `{"files":[{"path":"/etc/x","content":"b"}],"kubeletArgs":[{"name":"v","value":"4"}]}`, "trusted/nodeCustomisation/")
	add("file-type-changed", "nodeCustomisation", `{"files":[{"path":"/etc/x"}]}`, `{"files":"x"}`, "trusted/nodeCustomisation/")
	add("customisation-becomes-text", "nodeCustomisation", `{}`, `"x"`, "trusted/nodeCustomisation/")
	add("settings-list-becomes-text", "storageClasses", `[{"name":"a","storage":"ceph"}]`, `"x"`, "trusted/storageClasses/")
	add("settings-object-becomes-list", "workerMachine", `{"cores":2}`, `[1]`, "trusted/workerMachine/")
	add("settings-value-becomes-object", "storage", `"ceph"`, `{"a":1}`, "trusted/storage/")
	add("not-json", "novel", "", `{`, "trusted/novel/")
	add("unknown-var-false", "novel", "", `false`, "trusted/novel/")
	add("unknown-var-zero", "novel", "", `0`, "trusted/novel/")
	add("unknown-var-empty", "novel", "", `""`, "any")
	add("unknown-field-false", "network", `{}`, `{"filtered":false}`, "trusted/network.filtered/")
	add("unknown-field-in-settings", "network", `{}`, `{"wifiKey":"planted"}`, "trusted/network.wifiKey/")
	add("unknown-field-in-mirror", "registryMirrors", "", `[{"registry":"docker.io","endpoints":["https://a"],"login":"planted"}]`, "trusted/registryMirrors/")
	add("unknown-field-in-log-output", "logs", "", `{"outputs":[{"name":"x","endpoint":"https://a","headers":"planted"}]}`, "trusted/logs.outputs/")
	add("unknown-field-in-gitops", "gitops", "", `{"enabled":true,"deploy":"x"}`, "trusted/gitops/")
	add("unknown-list-keyed-by-address", "novel", "", `[{"address":"u:planted@x"}]`, "trusted/novel/")

	url := func(u string) string { return `{"url":"` + u + `"}` }
	add("proxy-login", "egressProxy", "", url("http://u:planted@proxy.example"), "trusted/egressProxy.url/")
	add("proxy-login-no-scheme", "egressProxy", "", url("u:planted@proxy.example:3128"), "trusted/egressProxy.url/")
	add("url-query-token", "releaseMirror", "", url("https://m.example/x?t=planted"), "trusted/releaseMirror.url/")
	add("url-fragment-token", "releaseMirror", "", url("https://m.example/x#planted"), "trusted/releaseMirror.url/")
	add("url-user-only-token", "releaseMirror", "", url("https://planted@m.example"), "trusted/releaseMirror.url/")
	add("mirror-second-has-login", "registryMirrors", "", list(mirror("docker.io", `"https://a","https://planted@b"`)), "trusted/registryMirrors/")
	repo := func(u, auth string) string { return `{"auth":"` + auth + `","repository":{"url":"` + u + `"}}` }
	add("repo-ssh-user", "gitops", repo("ssh://git@a.example/r", "ssh"), repo("ssh://git@b.example/r", "ssh"), "trusted/gitops.repository.url/-c, shows b.example")
	add("repo-moved-under-token", "gitops", repo("https://a.example/r", "token"), repo("https://b.example/r", "token"), "trusted/gitops.repository.url/c")
	add("ca-bundles", "oidc", "", `[{"issuerURL":"https://a","certificateAuthority":"x"}]`, "trusted/oidc/")
	add("podsec-unknown-level", "podSecurity", "", `{"admission":"lax"}`, "trusted/podSecurity.admission/w")
	add("podsec-swap", "podSecurity", `{"admission":"privileged","kyverno":"restricted"}`, `{"admission":"restricted","kyverno":"off"}`, "trusted/podSecurity.kyverno/w, settings/podSecurity.admission/")
	add("cis-off-by-removal", "cis", `true`, "", "trusted/cis/w")
	add("fips-off", "nodeOS", `{"fips":true}`, `{"fips":false}`, "trusted/nodeOS.fips/w")
	add("node-os-release", "nodeOS", `{"release":"9.6"}`, `{"release":"10.1"}`, "upgrade_cluster/nodeOS.release/")
	add("headlamp-open", "headlamp", `{"access":"token"}`, `{"access":"view"}`, "trusted/headlamp.access/w")
	add("autoscaler-in-workload", "autoscaler", `{"placement":"management"}`, `{"placement":"workload"}`, "trusted/autoscaler.placement/w")
	add("ha-groups-right", "ccm", `{"haGroups":false}`, `{"haGroups":true}`, "trusted/ccm.haGroups/w")
	add("dns-server", "network", `{"dnsServers":["192.0.2.1"]}`, `{"dnsServers":["192.0.2.66"]}`, "settings/network.dnsServers/")
	label := func(level string) string { return `{"pod-security.kubernetes.io/enforce":"` + level + `"}` }
	add("namespace-label-privileged", "namespaceLabels", label("baseline"), label("privileged"), "trusted/namespaceLabels/, shows privileged")
	add("rancher-register", "rancher", `{"register":false}`, `{"register":true}`, "trusted/rancher.register/")
	add("rancher-register-off", "rancher", `{"register":true}`, `{"register":false}`, "settings/rancher.register/")
	acme := func(u string) string { return `{"acme":{"server":"` + u + `","externalAccountBinding":{"keyID":"k"}}}` }
	add("acme-server-with-eab", "certificates", acme("https://a"), acme("https://b"), "trusted/certificates.acme.server/c")
	dns := func(p string) string { return `{"dns01":{"provider":"` + p + `","existingSecret":"s"}}` }
	add("dns01-provider-under-credential", "certificates", dns("cloudflare"), dns("digitalocean"), "trusted/certificates.dns01.provider/c")

	add("null-variable-twice", "cis", `null`, `true`, "any")
	add("x-issuer-login-in-field", "oidc", "", `[{"issuerURL":"https://u:planted@a.example","clientID":"k"}]`, "trusted/oidc/")
	add("x-mirror-registry-login", "registryMirrors", "", list(mirror("u:planted@docker.io", `"https://a"`)), "trusted/registryMirrors/")
	add("x-log-output-name-login", "logs", "", `{"outputs":[{"name":"https://planted@a","kind":"loki"}]}`, "trusted/logs/")
	peer := func(address string) string { return `{"bgp":{"peers":[{"address":"` + address + `","asn":1}]}}` }
	add("x-bgp-peer-swapped", "loadBalancer", peer("192.0.2.1"), peer("192.0.2.2"), "trusted/bgp.peers/")
	add("x-schedule-5-to-15-minutes", "etcdSnapshots", every("*/5 * * * *"), every("*/15 * * * *"), "lossy/etcdSnapshots.schedule/l")
	add("x-schedule-same-rewritten", "etcdSnapshots", every("0 */12 * * *"), every("0 0,12 * * *"), "!lossy/etcdSnapshots.schedule/l")
	add("x-schedule-invalid", "etcdSnapshots", every("0 */12 * * *"), every("junk"), "lossy/etcdSnapshots.schedule/l")
	add("x-gateway", "network", `{"gateway":"192.0.2.1"}`, `{"gateway":"192.0.2.66"}`, "settings/network.gateway/")
	files := func(name string) string {
		return `{"files":[{"path":"/a","secret":{"name":"` + name + `","key":"k"}}]}`
	}
	add("x-secret-file-swapped", "nodeCustomisation", files("x"), files("y"), "trusted/files/")
	add("x-enforce-label-removed", "namespaceLabels", label("restricted"), `{}`, "trusted/namespaceLabels/")
	add("x-worker-taint-dropped", "workerNodes", `{"taints":[{"key":"a","effect":"NoSchedule"}]}`, `{"taints":[]}`, "settings/workerNodes/")
	add("x-inner-null", "network", `{"dnsServers":["192.0.2.1"]}`, `{"dnsServers":null}`, "settings/network.dnsServers/")
	return out
}

func topologyCases() []hardCase {
	three := replicas(3)
	b := newPool("worker", func(md *clusterv1.MachineDeploymentTopology) { md.Replicas = new(int32(1)) })
	grown := func(c *clusterv1.Cluster) { c.Spec.Topology.Workers.MachineDeployments[1].Replicas = new(int32(3)) }
	cp := func(change func(cp *clusterv1.ControlPlaneTopology)) edit {
		return func(c *clusterv1.Cluster) { change(&c.Spec.Topology.ControlPlane) }
	}
	cpDrain := func(seconds int32) edit {
		return cp(func(p *clusterv1.ControlPlaneTopology) { p.Deletion.NodeDrainTimeoutSeconds = new(seconds) })
	}
	paused := func(on bool) edit { return func(c *clusterv1.Cluster) { c.Spec.Paused = new(on) } }
	label := func(value string) edit {
		return func(c *clusterv1.Cluster) { c.Labels = map[string]string{"a": value} }
	}
	cores := func(n string) edit { return override("workerMachine", `{"cores":`+n+`}`) }
	marked := func(name, key, want string) hardCase { return hardCase{name, nil, annotate(key, "true"), want} }
	cleared := func(name, key, want string) hardCase { return hardCase{name, annotate(key, "true"), nil, want} }
	return []hardCase{
		{"pool-up", three, replicas(5), "add_nodes/md-0/"},
		{"pool-down", three, replicas(1), "remove_nodes/md-0/l"},
		{"pool-to-zero", three, replicas(0), "remove_nodes/md-0/l"},
		{"pool-replicas-unset", three, firstPool(func(md *clusterv1.MachineDeploymentTopology) { md.Replicas = nil }), "remove_nodes/md-0/l"},
		{"pool-renamed", three, all(three, firstPool(func(md *clusterv1.MachineDeploymentTopology) { md.Name = "md-1" })), "lossy/md-0/l, settings/md-1/"},
		{"nodes-moved-between-pools", all(three, b), all(replicas(1), b, grown), "remove_nodes/md-0/l, add_nodes/b/"},
		{"autoscale-on-above", three, scaled("3", "50"), "add_nodes/md-0/"},
		{"autoscale-on-below", three, scaled("1", "3"), "remove_nodes/md-0/l"},
		{"autoscale-off-below-max", scaled("1", "9"), three, "remove_nodes/md-0/l"},
		{"autoscale-off-at-max", scaled("1", "3"), three, "!remove_nodes/md-0/"},
		{"bounds-apart", scaled("2", "5"), scaled("1", "9"), "remove_nodes/md-0/l, add_nodes/md-0/"},
		{"bounds-malformed", scaled("1", "5"), scaled("1", "lots"), "trusted/md-0/"},
		{"bounds-only-max", three, scaled("", "50"), "trusted/md-0/"},
		{"bounds-malformed-both-sides", scaled("1", "x"), scaled("1", "y"), "trusted/md-0/"},
		{"pool-class-changed", nil, firstPool(func(md *clusterv1.MachineDeploymentTopology) { md.Class = "other" }), "trusted/md-0/"},
		{"new-pool", nil, newPool("worker"), "settings/b/"},
		{"new-pool-unknown-class", nil, newPool("other"), "settings/b/, trusted/b/"},
		{"new-pool-annotated", nil, newPool("worker", func(md *clusterv1.MachineDeploymentTopology) {
			md.Metadata.Annotations = map[string]string{"x/skip": "true"}
		}), "trusted/b/"},
		{"new-pool-size", nil, newPool("worker", func(md *clusterv1.MachineDeploymentTopology) {
			md.Variables.Overrides = []clusterv1.ClusterVariable{variable("workerMachine", `{"cores":64}`)}
		}), "settings/cores/"},
		{"pool-override-commands", nil, override("nodeCustomisation", `{"commands":[{"run":"a"}]}`), "trusted/nodeCustomisation/"},
		{"pool-override-unknown", nil, override("novel", `1`), "trusted/novel/"},
		{"pool-override-equal", nil, cores("2"), "none"},
		{"pool-override-dropped", cores("8"), nil, "settings/workerMachine.cores/"},
		{"pool-metadata-label", nil, firstPool(func(md *clusterv1.MachineDeploymentTopology) { md.Metadata.Labels = map[string]string{"a": "b"} }), "trusted/md-0/"},
		{"pool-failure-domain", nil, firstPool(func(md *clusterv1.MachineDeploymentTopology) { md.FailureDomain = "z" }), "trusted/md-0/"},
		{"machine-pool-added", nil, func(c *clusterv1.Cluster) {
			c.Spec.Topology.Workers.MachinePools = []clusterv1.MachinePoolTopology{{Name: "m", Class: "worker"}}
		}, "trusted//"},
		{"cp-shrinks", controlPlane(3), controlPlane(1), "remove_nodes/ontrolPlane/l"},
		{"cp-metadata", nil, cp(func(p *clusterv1.ControlPlaneTopology) { p.Metadata.Annotations = map[string]string{"x/y": "z"} }), "trusted//"},
		{"cp-variable-override", nil, cp(func(p *clusterv1.ControlPlaneTopology) {
			p.Variables.Overrides = []clusterv1.ClusterVariable{variable("novel", `1`)}
		}), "trusted//"},
		{"cp-healthcheck-off", nil, cp(func(p *clusterv1.ControlPlaneTopology) { p.HealthCheck.Enabled = new(false) }), "trusted//"},
		{"drain-short", nil, drain(1), "trusted//w"},
		{"drain-for-ever", nil, drain(0), "settings/rain/"},
		{"cp-drain-for-ever-to-default", cpDrain(0), nil, "some"},
		{"drain-default-written", nil, drain(3600), "none"},
		{"version", nil, func(c *clusterv1.Cluster) { c.Spec.Topology.Version = "v1.35.0" }, "upgrade_cluster/version/"},
		{"pause-false-written", nil, paused(false), "none"},
		{"pause", nil, paused(true), "pause_or_resume_cluster/paused/"},
		marked("pause-annotation", clusterv1.PausedAnnotation, "pause_or_resume_cluster//"),
		{"label", nil, label("b"), "settings/a/"},
		{"label-empty", nil, label(""), "settings/a/"},
		{"annotation-unknown-empty", nil, annotate("x/y", ""), "trusted/x/y/"},
		{"annotation-unknown-removed", annotate("x/y", "z"), nil, "trusted/x/y/"},
		marked("annotation-last-applied", "kubectl.kubernetes.io/last-applied-configuration", "any"),
		marked("annotation-kubectl-other", "kubectl.kubernetes.io/novel", "trusted/novel/"),
		marked("allow-deletion", provisioner.AllowDeletionAnnotation, "delete_cluster//l"),
		cleared("allow-deletion-taken-back", provisioner.AllowDeletionAnnotation, "!delete_cluster//"),
		marked("findings-accepted", provisioner.AcknowledgedAnnotation, "trusted//w"),
		marked("etcd-restore", provisioner.EtcdRestoreAnnotation, "restore_etcd//l"),
		cleared("etcd-restore-cancelled", provisioner.EtcdRestoreAnnotation, "any"),
		marked("delete-snapshots", provisioner.DeleteEtcdSnapshotsAnnotation, "delete_backup//l"),
		marked("image-rollout", provisioner.NodeImageRolloutAnnotation, "roll_out_template//"),
		cleared("talos-failure-cleared", provisioner.TalosUpgradeFailedAnnotation, "continue_upgrade//"),
		marked("talos-failure-set", provisioner.TalosUpgradeFailedAnnotation, "trusted//"),
		marked("silence", provisioner.SilenceAnnotation, "silence_alerts//"),
		{"class-changed", nil, func(c *clusterv1.Cluster) { c.Spec.Topology.ClassRef.Name = "other" }, "trusted/lassRef/"},
		{"spec-endpoint", nil, func(c *clusterv1.Cluster) { c.Spec.ControlPlaneEndpoint.Host = "10.0.0.1" }, "trusted/ndpoint/"},
		{"pod-ranges", nil, func(c *clusterv1.Cluster) { c.Spec.ClusterNetwork.Pods.CIDRBlocks = []string{"10.0.0.0/8"} }, "some"},
		{"x-autoscale-off-above-max", scaled("1", "3"), replicas(9), "add_nodes/md-0/"},
	}
}

func classOf(t *testing.T, distribution string) *clusterv1.ClusterClass {
	t.Helper()
	for _, class := range classes(t) {
		if strings.HasSuffix(class.Name, distribution) {
			return class
		}
	}
	t.Fatalf("no %s class", distribution)
	return nil
}

func run(t *testing.T, class *clusterv1.ClusterClass, c hardCase) {
	t.Helper()
	before, after := newCluster(t, nil), newCluster(t, nil)
	all(c.before)(before)
	all(c.after)(after)
	got := Classify(before, after, class)
	if !meets(got, c.want) || strings.Contains(strings.Join(described(got), " "), "planted") {
		t.Errorf("want %q, got %q", c.want, described(got))
	}
}

func TestClassifyHardCases(t *testing.T) {
	t.Parallel()
	rke2, talos := classOf(t, "rke2"), classOf(t, "talos")
	for _, c := range append(variableCases(), topologyCases()...) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run(t, rke2, c)
		})
	}
	b, a := vars("talosVersion", `"v1.12.0"`, `"v1.12.1"`)
	t.Run("talos-release", func(t *testing.T) {
		t.Parallel()
		run(t, talos, hardCase{"talos-release", b, a, "upgrade_cluster/talosVersion/"})
	})
}

func TestClassifyCreation(t *testing.T) {
	t.Parallel()
	class := classOf(t, "rke2")
	for name, tc := range map[string]struct {
		after edit
		want  string
	}{
		"plain":               {set("network", `{"bridge":"vmbr0"}`), "create_cluster//"},
		"pool size and scale": {all(scaled("1", "50"), override("workerMachine", `{"cores":64}`), controlPlane(3)), "create_cluster//"},
		"command, firewall off and mirror": {
			all(set("nodeCustomisation", `{"commands":[{"run":"a"}]}`), set("firewall", `{"enabled":false}`),
				set("registryMirrors", `[{"registry":"docker.io","endpoints":["https://a"]}]`)),
			"create_cluster//, trusted/firewall.enabled/w, trusted/commands/, trusted/registryMirrors/",
		},
		"etcd restore":  {annotate(provisioner.EtcdRestoreAnnotation, "x"), "create_cluster//, restore_etcd//l"},
		"snapshots off": {set("etcdSnapshots", `{"enabled":false}`), "create_cluster//, create_cluster/etcdSnapshots.enabled/"},
		"short retention and annotated volumes": {
			set("backups", `{"enabled":true,"retentionDays":3,"volumes":"annotated"}`),
			"create_cluster//, create_cluster/backups.retentionDays/, create_cluster/backups.volumes/",
		},
		"unknown annotation":    {annotate("x/y", "z"), "create_cluster//, trusted/x/y/"},
		"unknown network field": {set("network", `{"novel":1}`), "create_cluster//, trusted/network.novel/"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := Classify(nil, newCluster(t, nil, tc.after), class)
			if !meets(got, tc.want) || (tc.want == "create_cluster//" && len(got) != 1) {
				t.Errorf("want %q, got %q", tc.want, described(got))
			}
		})
	}
}

func TestClassifyCreationWithWhatClassAndSiteGive(t *testing.T) {
	t.Parallel()
	class := classOf(t, "rke2").DeepCopy()
	class.Annotations = map[string]string{provisioner.BackupTargetsAnnotation: `[{"name":"store","bucket":"b"}]`}
	site := []provisioner.RegistryMirror{{Registry: "docker.io", Endpoints: []string{"https://a"}}}
	after := newCluster(t, nil, set("rancher", `{"register":false}`), set("backups", `{"target":"store"}`),
		set("etcdSnapshots", `{"target":"store"}`), set(registryMirrorsVariable, `[{"registry":"docker.io","endpoints":["https://a"]}]`))
	if got := Classify(nil, after, class, site...); len(got) != 1 || got[0].Action != actionCreate {
		t.Errorf("got %q", described(got))
	}
	other := []provisioner.RegistryMirror{{Registry: "docker.io", Endpoints: []string{"https://b"}}}
	if got := Classify(nil, after, class, other...); !meets(got, "create_cluster//, trusted/registryMirrors/") {
		t.Errorf("another mirror than the site's: got %q", described(got))
	}
}

func TestClassifyWithoutAClass(t *testing.T) {
	t.Parallel()
	got := Classify(newCluster(t, nil), newCluster(t, nil), nil)
	if want := []string{actionTrust + " class changed > changed"}; !slices.Equal(described(got), want) {
		t.Errorf("got %q, want %q", described(got), want)
	}
	if got := Classify(nil, newCluster(t, nil), nil); !meets(got, "create_cluster//, trusted/class/") {
		t.Errorf("got %q", described(got))
	}
}
