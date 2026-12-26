package assist

import (
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

const (
	actionAdd          = "add_nodes"
	actionRemove       = "remove_nodes"
	actionSettings     = "change_settings"
	actionLossy        = "change_lossy_settings"
	actionTrust        = "change_trusted_settings"
	actionUpgrade      = "upgrade_cluster"
	actionPause        = "pause_or_resume_cluster"
	actionCreate       = "create_cluster"
	actionSilence      = "silence_alerts"
	actionContinue     = "continue_upgrade"
	actionDefrag       = "defragment_etcd"
	actionSnapshot     = "take_etcd_snapshot"
	actionReplace      = "replace_machine"
	actionDelete       = "delete_cluster"
	actionDeleteBackup = "delete_backup"
	actionRestoreEtcd  = "restore_etcd"
	actionAbandon      = "abandon_deletion"
	actionRollOut      = "roll_out_template"
	keyVersion         = "version"
	keyPaused          = "paused"
	keyMachine         = "machine"
)

const registryMirrorsVariable = "registryMirrors"

// rule classes one field of a variable.
type rule struct {
	judge func(was, is any) Change
	// hidden says that the value is or may hold a secret, a file or a command.
	hidden bool
	// credential tells whether a new value is an address that a stored credential goes to.
	credential func(parent, variables map[string]any) bool
}

// listKeys name the entries of the lists that are compared entry by entry.
var listKeys = map[string][]string{
	registryMirrorsVariable:                   {"registry"},
	"logs.outputs":                            {"name"},
	"monitoring.alertReceivers":               {"type"},
	"nodeCustomisation.files":                 {"path"},
	"nodeCustomisation.apiServerArgs":         {"name"},
	"nodeCustomisation.controllerManagerArgs": {"name"},
	"nodeCustomisation.kubeletArgs":           {"name"},
	"nodeCustomisation.schedulerArgs":         {"name"},
	"storageClasses":                          {"name"},
	"workerNodes.labels":                      {"key"},
	"workerNodes.taints":                      {"key", "effect"},
	"loadBalancer.bgp.peers":                  {"address"},
	"oidc":                                    {"issuerURL"},
}

// orderedLists are tried or run in their order, or their first entry counts.
var orderedLists = []string{"nodeCustomisation.commands", registryMirrorsVariable + ".endpoints", "securityGroups", "oidc"}

func verdict(action string) func(any, any) Change {
	return func(any, any) Change { return Change{Action: action} }
}

// lossyWhen is a setting that loses something when lost says so.
func lossyWhen(lost func(was, is any) bool) rule {
	return rule{judge: func(was, is any) Change {
		if lost(was, is) {
			return Change{Action: actionLossy, Lost: true}
		}
		return Change{Action: actionSettings}
	}}
}

// weakerWhen is a guard, trusted when it gets weaker.
func weakerWhen(weaker func(was, is any) bool) rule {
	return rule{judge: func(was, is any) Change {
		if weaker(was, is) {
			return Change{Action: actionTrust, Weaker: true}
		}
		return Change{Action: actionSettings}
	}}
}

func switchedOffNow(was, is any) bool { return as[bool](was) && !as[bool](is) }

func switchedOnNow(was, is any) bool { return !as[bool](was) && as[bool](is) }

func lower(was, is any) bool {
	a, ok1 := was.(float64)
	b, ok2 := is.(float64)
	return !ok1 || !ok2 || b < a
}

// rankedDown tells whether is comes before was in levels, the loosest first.
func rankedDown(levels ...string) func(was, is any) bool {
	return func(was, is any) bool {
		a, b := as[string](was), as[string](is)
		return slices.Index(levels, b) < slices.Index(levels, a)
	}
}

func becomes(value string) func(was, is any) bool {
	return func(_, is any) bool { return is == value }
}

// added tells whether a list gained an entry.
func added(was, is any) bool {
	a, b := as[[]any](was), as[[]any](is)
	old := map[string]bool{}
	for _, x := range a {
		old[jsonOf(x)] = true
	}
	return slices.ContainsFunc(b, func(x any) bool { return !old[jsonOf(x)] })
}

// runsOf counts a schedule's runs in a leap year and finds the longest wait between two, the year
// taken as a circle. A schedule that cannot be read never runs.
func runsOf(v any) (int, time.Duration) {
	s, err := cron.ParseStandard(as[string](v))
	if err != nil {
		return 0, 0
	}
	from := time.Date(2004, 1, 1, 0, 0, 0, 0, time.UTC)
	var count int
	var longest time.Duration
	var first, last time.Time
	for t := s.Next(from.Add(-time.Second)); !t.IsZero() && t.Before(from.AddDate(1, 0, 0)); t = s.Next(t) {
		if count == 0 {
			first = t
		} else {
			longest = max(longest, t.Sub(last))
		}
		last = t
		count++
	}
	if count > 0 {
		longest = max(longest, first.AddDate(1, 0, 0).Sub(last))
	}
	return count, longest
}

// fewerRuns tells whether a schedule runs less often than the one before, or waits longer between
// two runs.
func fewerRuns(was, is any) bool {
	before, wait := runsOf(was)
	after, longer := runsOf(is)
	return after < before || longer > wait
}

func valueAt(v map[string]any, path ...string) any {
	for _, key := range path[:len(path)-1] {
		v = as[map[string]any](v[key])
	}
	return v[path[len(path)-1]]
}

// as is v as a T, or the zero value of T.
func as[T any](v any) T {
	if t, ok := v.(T); ok {
		return t
	}
	var zero T
	return zero
}

func authenticates(parent, _ map[string]any) bool {
	return parent["auth"] != nil && parent["auth"] != "none"
}

func always(_, _ map[string]any) bool { return true }

func sends(credential func(parent, variables map[string]any) bool) rule {
	return rule{judge: verdict(actionTrust), credential: credential}
}

var (
	setting = rule{judge: verdict(actionSettings)}
	trusted = rule{judge: verdict(actionTrust)}
	secret  = rule{judge: verdict(actionTrust), hidden: true}
	upgrade = rule{judge: verdict(actionUpgrade)}
)

// rules class every field of every class variable, by the field's path.
var rules = fieldRules()

func fieldRules() map[string]rule {
	out := map[string]rule{}
	class := func(r rule, paths string) {
		for path := range strings.FieldsSeq(paths) {
			out[path] = r
		}
	}
	class(setting, `
		allowedNodes autoscaler.expander autoscaler.scaleDownDelayAfterAddMinutes autoscaler.scaleDownUnneededMinutes
		backups.timeZone cni controlPlaneEndpoint controlPlaneMachine.cores controlPlaneMachine.diskGiB controlPlaneMachine.memoryMiB csi.datastoreAllocate
		etcd.quotaGiB etcdSnapshots.timeZone headlamp.enabled headlamp.hostname headlamp.tlsSecret
		hostOutageGraceMinutes istio.enabled loadBalancer.addresses loadBalancer.bgp.asn loadBalancer.bgp.peers.asn
		loadBalancer.bgp.routerID loadBalancer.enabled loadBalancer.implementation loadBalancer.mode logs.collector logs.enabled
		logs.retentionDays logs.sizeGiB monitoring.enabled monitoring.hostname monitoring.tlsSecret network.addresses
		network.bridge network.dnsServers network.gateway network.ipFamilies network.ipv6.addresses network.ipv6.gateway
		network.ipv6.prefix network.ntp network.searchDomains
		network.mtu network.prefix network.queues network.vlan nodeNamePrefix proxmoxHA storage
		storageClasses.name storageClasses.storage upgrades.mode upgrades.nodeImages upgrades.window.durationMinutes
		upgrades.window.monthDays upgrades.window.start upgrades.window.timeZone upgrades.window.weekdays vmIDRange.end
		vmIDRange.start workerMachine.cores workerMachine.diskGiB workerMachine.memoryMiB workerNodes.labels.key
		workerNodes.labels.value workerNodes.taints.effect workerNodes.taints.key workerNodes.taints.value`)
	class(upgrade, "nodeOS.family nodeOS.release talosVersion")
	class(trusted, `
		backups.existingSecret backups.readFrom certificates.acme.email
		certificates.acme.staging certificates.dns01.akamai.serviceConsumerDomain certificates.dns01.azureDNS.clientID
		certificates.dns01.azureDNS.environment certificates.dns01.azureDNS.hostedZoneName
		certificates.dns01.azureDNS.resourceGroupName certificates.dns01.azureDNS.subscriptionID certificates.dns01.azureDNS.tenantID
		certificates.dns01.cloudDNS.hostedZoneName certificates.dns01.cloudDNS.project certificates.dns01.existingSecret
		certificates.dns01.nameservers certificates.dns01.rfc2136.tsigAlgorithm certificates.dns01.rfc2136.tsigKeyName
		certificates.dns01.route53.hostedZoneID certificates.dns01.route53.region certificates.dns01.sharedCredential
		certificates.domain certificates.enabled certificates.issuer certificates.issuerGroup certificates.issuerKind
		certificates.issuerName clusterMesh.enabled clusterMesh.peers egressProxy.disabled egressProxy.httpsUrl egressProxy.noProxy
		egressProxy.url gitops.admins gitops.auth gitops.enabled gitops.engine gitops.existingSecret
		gitops.hostname gitops.knownHosts gitops.repository.path gitops.repository.revision gitops.signIn.clientID
		gitops.signIn.clientSecret gitops.signIn.existingSecret gitops.tlsSecret gitops.ui logs.outputs.auth logs.outputs.kind
		logs.outputs.name logs.outputs.streams monitoring.alertReceivers.channel monitoring.alertReceivers.from
		monitoring.alertReceivers.to monitoring.alertReceivers.type monitoring.alertReceivers.username
		monitoring.externalAlertmanagers.auth monitoring.externalAlertmanagers.username monitoring.remoteWrite.auth
		monitoring.remoteWrite.username namespaceLabels.*
		nodeCustomisation.apiServerArgs.name nodeCustomisation.auditPolicy.configMap nodeCustomisation.auditWebhook.key
		nodeCustomisation.auditWebhook.secret nodeCustomisation.controllerManagerArgs.name nodeCustomisation.files.path
		nodeCustomisation.files.permissions nodeCustomisation.files.roles nodeCustomisation.files.secret.key
		nodeCustomisation.files.secret.name nodeCustomisation.kubeletArgs.name nodeCustomisation.schedulerArgs.name
		oidc.clientID oidc.groupsClaim oidc.groupsPrefix oidc.scopes oidc.usernameClaim oidc.usernamePrefix rancher.hostname
		rancher.install registryMirrors.endpoints registryMirrors.registry releaseMirror.url`)
	class(secret, `
		certificates.acme.caBundle certificates.acme.externalAccountBinding.keyID certificates.dns01.route53.accessKeyID
		gitops.repository.caBundle logs.outputs.caBundle nodeCustomisation.apiServerArgs.value nodeCustomisation.auditPolicy.policy
		nodeCustomisation.commands nodeCustomisation.controllerManagerArgs.value nodeCustomisation.files.content
		nodeCustomisation.kubeletArgs.value nodeCustomisation.schedulerArgs.value nodeCustomisationRevision.controlPlane
		nodeCustomisationRevision.worker oidc.certificateAuthority registryMirrors.caBundle releaseMirror.caBundle siteCAs
		trustedCAs`)

	// Registering with nobody trusts nobody.
	class(rule{judge: func(_, is any) Change {
		if as[bool](is) {
			return trusted.judge(nil, is)
		}
		return setting.judge(nil, is)
	}}, "rancher.register")

	class(sends(authenticates), "logs.outputs.endpoint monitoring.remoteWrite.url monitoring.externalAlertmanagers.urls")
	class(sends(func(parent, _ map[string]any) bool { return parent["username"] != nil }), "monitoring.alertReceivers.smarthost")
	class(sends(always), `backups.target etcdSnapshots.target certificates.dns01.provider certificates.dns01.acmeDNS.host
		certificates.dns01.rfc2136.nameserver`)
	class(sends(func(_, v map[string]any) bool {
		return valueAt(v, "certificates", "acme", "externalAccountBinding") != nil
	}), "certificates.acme.server")
	class(sends(func(_, v map[string]any) bool { return valueAt(v, "gitops", "auth") == "token" }), "gitops.repository.url")
	class(sends(func(_, v map[string]any) bool { return valueAt(v, "gitops", "signIn", "clientSecret") == "stored" }), "oidc.issuerURL")
	class(sends(func(_, v map[string]any) bool { return as[bool](valueAt(v, "loadBalancer", "bgp", "authenticated")) }), "loadBalancer.bgp.peers.address")

	class(lossyWhen(switchedOffNow), "backups.enabled etcdSnapshots.enabled csi.volumeSnapshots")
	class(lossyWhen(lower), "backups.retentionDays etcdSnapshots.keep")
	class(lossyWhen(becomes("annotated")), "backups.volumes")
	class(lossyWhen(fewerRuns), "backups.schedule etcdSnapshots.schedule")

	class(weakerWhen(switchedOffNow), "cis firewall.enabled nodeOS.fips loadBalancer.bgp.authenticated")
	class(weakerWhen(func(_, is any) bool {
		on, ok := is.(bool)
		return ok && !on
	}), "monitoring.alertReceivers.requireTLS")
	class(weakerWhen(switchedOnNow), "firewall.servingPorts ccm.haGroups")
	off, on := lossyWhen(switchedOffNow), weakerWhen(switchedOnNow)
	class(rule{judge: func(was, is any) Change {
		if switchedOffNow(was, is) {
			return off.judge(was, is)
		}
		return on.judge(was, is)
	}}, "etcdSnapshots.distributionUpload")
	class(weakerWhen(added), "firewall.ports firewall.ports[].port firewall.ports[].protocol firewall.ports[].endPort")
	class(trusted, "nodeCustomisation.commands[].run nodeCustomisation.commands[].roles")
	class(weakerWhen(func(any, any) bool { return true }), "securityGroups")
	class(weakerWhen(becomes("view")), "headlamp.access")
	class(weakerWhen(becomes("workload")), "autoscaler.placement")
	class(weakerWhen(rankedDown("privileged", "baseline", "restricted")), "podSecurity.admission")
	class(weakerWhen(rankedDown("off", "baseline", "restricted")), "podSecurity.kyverno")
	return out
}
