package cli

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/luthermonson/go-proxmox"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	addonsv1 "sigs.k8s.io/cluster-api/api/addons/v1beta2"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimecatalog "sigs.k8s.io/cluster-api/api/runtime/catalog"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
	"sigs.k8s.io/cluster-api/utils/runtimesdk/server"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/kubehenge/kubehenge/pkg/backupstore"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	// One replica runs. The lease only hands over during a rollout, which releasing it on shutdown
	// makes immediate. Renewing every 10 s rather than 2 s spares etcd a write every other second,
	// and a 40 s deadline rides out a management API server that stalls for some seconds instead of
	// restarting every controller.
	leaseDuration = 60 * time.Second
	renewDeadline = 40 * time.Second
	retryPeriod   = 10 * time.Second

	defaultUpgradeInterval = 5 * time.Minute
	defaultExtensionPort   = 9443

	// placementInterval is how soon a node that goes down is left out of the clusters' placement:
	// well inside the minutes a machine health check waits before replacing a VM it ran.
	placementInterval = 15 * time.Second
	// nodeProbeTTL is how long a node's answer to the status call is reused, so the reads of the
	// online nodes within one reconcile cost one call per node.
	nodeProbeTTL = 5 * time.Second
	// templateVersionsInterval is how soon a kubeadm template just built is offered in the interface.
	templateVersionsInterval = 30 * time.Second
	// haRulesInterval is how soon an HA rule made in Proxmox VE is offered to cluster creators.
	haRulesInterval = 30 * time.Second
	// proxmoxReachInterval is how often the controller asks whether the Proxmox VE API answers it.
	proxmoxReachInterval = time.Minute
	// firewallSourcesInterval is how soon a new address of the appliance reaches the clusters'
	// ProxmoxClusters, after the appliance's own check.
	firewallSourcesInterval = 15 * time.Second
	// credentialOrphansInterval is how often a credential stored ahead of its cluster is looked at,
	// and credentialOrphansGrace how long its cluster has to appear: a create request makes the
	// cluster seconds after the credential.
	credentialOrphansInterval = time.Minute
	credentialOrphansGrace    = 10 * time.Minute
	// specSecretsInterval is how often the Secrets labelled for a cluster are recorded for the
	// interface, which cannot list them.
	specSecretsInterval = 30 * time.Second
	// certificateWatchInterval is how often the clusters' certificates are looked at, a few reads
	// each: they are renewed weeks before they run out, and RKE2 and k3s report theirs every half hour.
	certificateWatchInterval = 5 * time.Minute
	// certificateRenewingInterval is how soon they are looked at again while a cluster's are being
	// renewed, so that it shows them renewed within a minute of its machines being replaced.
	certificateRenewingInterval = time.Minute
	// vmWatchInterval is how often the VMs and storages are read, two reads of Proxmox VE's resource
	// list for every cluster: a VM out of the running state is reported within this of its grace
	// running out, and the report cleared within this of it running again.
	vmWatchInterval = 15 * time.Second
	// etcdWatchInterval is how often every control plane's etcd members are looked at. A host
	// reboot waits on a record at most provisioner.EtcdHealthStale old.
	etcdWatchInterval = 30 * time.Second
	// etcdLatencyInterval is how often each control plane's etcd members are asked how long their
	// write-ahead log syncs take. The figure covers the member's whole life, so it moves slowly.
	etcdLatencyInterval = 5 * time.Minute
	// vmInventoryInterval is how often the cluster list is compared with Proxmox VE's VMs, besides
	// once when the controller starts, which it does again after a restore of the management cluster.
	vmInventoryInterval = 24 * time.Hour
	// templateRequestsInterval is how soon a build asked for in the interface starts.
	templateRequestsInterval = 15 * time.Second
	// namespaceRequestsInterval is how soon a namespace asked for in the interface is made: a create
	// request waits for it.
	namespaceRequestsInterval = 2 * time.Second
	// talosUpgradeInterval is how soon a Talos node's upgrade starts after the one before, or after
	// its node came back.
	talosUpgradeInterval = 30 * time.Second
)

// controllerOptions are the controller command's flags.
type controllerOptions struct {
	r        provisioner.Reconciler
	settings provisioner.Settings
	port     int
	// extensionHost is the address the Runtime Extension server listens on. Empty, as in the pod,
	// is every interface.
	extensionHost     string
	managementAddrs   []string
	managementNodes   map[string]string
	managementBridge  string
	managementVLAN    int
	certDir           string
	healthAddr        string
	metricsAddr       string
	bootLogs          bool
	logs              logOptions
	leaderElect       bool
	ccmChart          string
	csiChart          string
	csiNewestChart    string
	snapshotChart     string
	image             string
	ciliumChart       string
	calicoChart       string
	headlampChart     string
	certManagerChart  string
	rancherChart      string
	rancherKubernetes string
	turtlesImage      string
	turtlesCAPIImage  string
	monitoringChart   string
	kubeRBACProxy     string
	lokiChart         string
	alloyChart        string
	alloyImage        string
	veleroChart       string
	veleroImage       string
	veleroPlugin      string
	kyvernoChart      string
	kyvernoPolicies   string
	istioChart        string
	istioBaseChart    string
	istioCNIChart     string
	istioZtunnelChart string
	traefikChart      string
	metalLBChart      string
	kubeVipChart      string
	kubeVipImage      string
	kubeVipCloudChart string
	argoCDChart       string
	fluxOperatorChart string
	chartValues       string
	chartMirrors      []string
	releaseMirror     provisioner.ReleaseMirror
	releaseMirrorCA   string
	siteCAFile        string
	timeZone          string
	egressProxy       string
	egressNoProxy     string
	podSecurityExempt string
	calicoImages      []string
	extensionConfig   string
	upgradeInterval   time.Duration
	classProviders    []string
	offerHARules      bool
	nodeImageSoak     time.Duration
	templateRefresh   bool
	// probeCapmox and probeBuilder are the Secrets, as <namespace>/<name>, of the tokens of Cluster
	// API's Proxmox VE provider and the template builder, which the controller tests though it does
	// not use them.
	probeCapmox  string
	probeBuilder string
	// tokenPlaces is the JSON of the pools, storages and builder places the tokens are tested on, and
	// places what it decodes to.
	tokenPlaces      string
	places           provisioner.Places
	connect          func(token string) (*proxmox.Client, error)
	proxmoxHA        bool
	etcdRestore      bool
	autoscaler       provisioner.AutoscalerReconciler
	autoscalerImages []string
	headlampSignIn   []string
	// fallbacks are the Proxmox VE API's further addresses, which the workload clusters' relays use.
	fallbacks []string
}

func newControllerCommand(conn *pve.Config) *cobra.Command {
	o := &controllerOptions{}
	var useFallbacks func() error
	cmd := &cobra.Command{
		Use:   "controller",
		Short: "Run Kubehenge's controller in the management cluster",
		Long: `Run Kubehenge's controller in the management cluster.

It gives each cluster built from a Kubehenge ClusterClass its own Proxmox VE pool. In it, it makes a
user and API token for the cluster's cloud controller manager and CSI plugin, before Cluster API
creates any of its VMs (the BeforeClusterCreate hook of a Runtime Extension). It removes them once
the cluster's VMs are gone. It installs the add-ons each cluster switches on and registers every
cluster with the Rancher one of them installs. It runs a cluster autoscaler for each cluster with an
autoscaled pool. A distribution's Cluster API providers run only while a cluster uses it.

The API token is read from KUBEHENGE_PROXMOX_TOKEN. --proxmox-ca is required. With --proxmox-ha,
Proxmox VE HA keeps each cluster's control-plane VMs on separate nodes. With --etcd-restore, the
controller restores clusters' etcd from their snapshots through the VMs' guest agents. Both use a
token other than the controller's. Each HA write and each guest-agent command runs as a Job of the
chart's PodTemplate, the only pod that mounts that token.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := useFallbacks(); err != nil {
				return err
			}
			o.fallbacks = fallbackURLs(cmd.Flags())
			return o.run(cmd.Context(), conn)
		},
	}
	f := cmd.Flags()
	useFallbacks = proxmoxFlags(f, conn)
	f.StringVar(&o.r.WorkloadPool, "workload-pool", "kubehenge", "Proxmox VE pool the clusters' own pools nest under")
	f.StringVar(&o.r.ClassNamespace, "class-namespace", os.Getenv("POD_NAMESPACE"), "namespace of Kubehenge's ClusterClasses (env POD_NAMESPACE)")
	f.StringVar(&o.settings.Group, "cluster-group", "kubehenge-clusters", "Proxmox VE group the clusters' users join")
	f.StringVar(&o.settings.Role, "cluster-role", "kubehenge-cluster", "Proxmox VE role each cluster's user gets on its own pool")
	f.StringVar(&o.settings.Node, "volume-owner-node", "", "Proxmox VE node for the VMs that own clusters' volumes, else the first online node")
	f.StringVar(&o.settings.Region, "region", "", "region the clusters see Proxmox VE as, else the Proxmox VE cluster's name")
	o.addonFlags(f)
	o.addAutoscalerFlags(f)
	f.StringVar(&o.podSecurityExempt, "pod-security-exempt", "{}", "namespaces exempt from pod security, in Kyverno's policies and the ClusterClasses' Pod Security Admission alike, as a JSON object of lists keyed by what runs there: always, calico, monitoring, logs, backups, istio, metallb, rancher, rancherAgent")
	f.StringArrayVar(&o.classProviders, "class-providers", nil, "namespaces of the Cluster API providers that only one ClusterClass's clusters use, as CLASS=NAMESPACE,NAMESPACE. They run only while such a cluster exists (repeatable)")
	f.BoolVar(&o.offerHARules, "offer-ha-rules", false, "offer Proxmox VE's HA node-affinity rules, their names and nodes only, to those who may create a cluster but not read the rules, through the ConfigMap "+provisioner.HARulesName)
	f.StringVar(&o.managementBridge, "management-bridge", "", "the bridge the management cluster's nodes are on, as the network variable names it. With it, no cluster's addresses on that bridge and VLAN may be the management cluster's, its API's or the appliance's")
	f.IntVar(&o.managementVLAN, "management-vlan", 0, "the VLAN tag of the management cluster's nodes, 0 for none")
	f.StringToStringVar(&o.managementNodes, "management-nodes", nil, "the management cluster's nodes' names by address, as ADDRESS=NAME, for the refusal of an address one of them holds (comma-separated)")
	f.StringSliceVar(&o.managementAddrs, "management-addresses", nil, "the management cluster's node addresses, which the firewall of every firewalled cluster accepts beside the appliance's (comma-separated)")
	f.StringSliceVar(&o.headlampSignIn, "headlamp-sign-in-namespaces", nil, "the interface's namespaces whose clusters the appliance's shared Headlamp signs users in to as cluster-admin, if they may download the admin kubeconfig (comma-separated). Empty signs nobody in and removes the identities")
	f.DurationVar(&o.upgradeInterval, "upgrade-interval", defaultUpgradeInterval, "how often clusters are checked for an automatic upgrade due in their window")
	f.DurationVar(&o.nodeImageSoak, "node-image-soak", provisioner.DefaultNodeImageSoak, "how old a template build must be before clusters move to it, as the template refresh's --soak")
	f.DurationVar(&o.r.StallAfter, "stall-after", provisioner.DefaultStallAfter, "how long a cluster's new control plane may take to become ready, and a cluster's deletion may wait, before either counts as stalled")
	f.BoolVar(&o.templateRefresh, "template-refresh", false, "start the template refresh CronJob's Job for the builds asked for in the interface")
	f.BoolVar(&o.proxmoxHA, "proxmox-ha", false, "keep clusters' control-plane VMs on separate nodes with Proxmox VE HA, writing HA through Jobs of the PodTemplate "+provisioner.HAJobTemplate)
	f.BoolVar(&o.etcdRestore, "etcd-restore", false, "restore clusters' etcd through the VMs' guest agents, through Jobs of the PodTemplate "+provisioner.GuestJobTemplate)
	f.StringVar(&o.probeCapmox, "test-capmox-token", "", "NAMESPACE/NAME of the Secret with the token of Cluster API's Proxmox VE provider, to test it for the privileges it needs. Empty, it is not tested")
	f.StringVar(&o.probeBuilder, "test-template-builder-token", "", "NAMESPACE/NAME of the Secret with the template builder's token, to test it for the privileges it needs. Empty, it is not tested")
	f.StringVar(&o.tokenPlaces, "token-places", "{}", `the places the tokens are tested on, as a JSON object: "templatePool", "storages" (the clusters' storages) and "builder" with "node", "storage", "import" and "iso". The workload pool, the clusters' group and boot logs come from their own flags`)
	f.IntVar(&o.port, "extension-port", defaultExtensionPort, "port of the Runtime Extension server")
	f.StringVar(&o.extensionConfig, "extension-config", "kubehenge", "ExtensionConfig through which Cluster API calls this controller's hooks")
	f.StringVar(&o.certDir, "extension-cert-dir", "/etc/kubehenge/tls", "directory with tls.crt and tls.key for the Runtime Extension server")
	f.StringVar(&o.healthAddr, "health-address", ":8081", "address of the liveness and readiness probes")
	f.StringVar(&o.metricsAddr, "metrics-address", ":8443", "address of the Prometheus metrics, served over HTTPS to callers the API server authorises for /metrics, or 0 for none")
	o.logs.addFlags(f, "log in development mode, with stack traces from warnings up and a panic on what should never happen. Lines stay in JSON")
	f.BoolVar(&o.bootLogs, "boot-logs", true, "read the boot logs of kubeadm, RKE2 and k3s nodes through their guest agents with this controller's token, which then needs VM.GuestAgent.FileRead and VM.GuestAgent.Audit on the workload pool. The second lets it name the machines whose VMs lack their address")
	f.BoolVar(&o.leaderElect, "leader-elect", true, "elect one active controller among replicas")
	return cmd
}

// addonFlags names the charts and images Kubehenge installs into clusters, and the values beneath
// them. Every chart and image is required, so that a controller installs only what its release pins.
func (o *controllerOptions) addonFlags(f *pflag.FlagSet) {
	f.StringVar(&o.ccmChart, "ccm-chart", "", "cloud controller manager chart, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.csiChart, "csi-chart", "", "CSI plugin chart, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	o.grantFlags(f)
	f.StringVar(&o.ciliumChart, "cilium-chart", "", "Cilium chart, for distributions without a CNI of their own, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.calicoChart, "calico-chart", "", "Calico's operator chart, for distributions without a CNI of their own, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.headlampChart, "headlamp-chart", "", "Headlamp chart, for clusters that switch it on, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringSliceVar(&o.calicoImages, "calico-images", nil, "the images the Tigera operator runs Calico from, all at its release, as REGISTRY/REPOSITORY:TAG@sha256:DIGEST (comma-separated)")
	f.StringVar(&o.chartValues, "chart-values", "{}", "Helm values for each chart, beneath Kubehenge's own and naming its images by digest, as a JSON object keyed by the chart flag's name without -chart, such as {\"cert-manager\":{...}}")
	f.StringArrayVar(&o.chartMirrors, "chart-mirror", nil, "a mirror of a chart repository, as HOST=ADDRESS, such as ghcr.io=oci://registry.example.org/ghcr or docs.tigera.io=https://charts.example.org/tigera. It serves the same charts under the same digests (repeatable)")
	f.StringVar(&o.releaseMirror.URL, "release-mirror", "", "a mirror of the RKE2 and k3s releases, such as https://mirror.example.org/github, which serves them on GitHub's paths beneath it: MIRROR/REPOSITORY/releases/download/VERSION/FILE and MIRROR/REPOSITORY/raw/VERSION/install.sh. Nodes download from it in place of GitHub, and still install only the pinned files")
	f.StringVar(&o.releaseMirrorCA, "release-mirror-ca", "", "a PEM file with the authority of a --release-mirror the usual authorities do not sign, which the nodes trust for their download")
	f.StringVar(&o.siteCAFile, "site-ca", "", "a PEM file with the site CA. Nodes of clusters without their own trustedCAs trust it, and so does an https release mirror without its own authority")
	f.StringVar(&o.timeZone, "time-zone", provisioner.DefaultTimeZone, "the IANA time zone that schedules without one of their own run in, such as a cluster's etcd snapshots")
	f.StringVar(&o.egressProxy, "egress-proxy", os.Getenv("HTTPS_PROXY"), "the proxy the add-ons of clusters that set none of their own go through (env HTTPS_PROXY). An address with credentials is not passed on")
	f.StringVar(&o.egressNoProxy, "egress-no-proxy", os.Getenv("NO_PROXY"), "the exceptions to --egress-proxy, comma-separated (env NO_PROXY)")
	f.StringVar(&o.certManagerChart, "cert-manager-chart", "", "cert-manager chart, installed with Rancher, monitoring, logs and certificates, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.rancherChart, "rancher-chart", "", "Rancher chart, for the cluster that installs it, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.rancherKubernetes, "rancher-kubernetes", "", "Kubernetes minor versions the Rancher chart runs on, as MIN-MAX, such as 34-36")
	f.StringVar(&o.turtlesImage, "rancher-turtles-image", "", "the image of the Turtles release Rancher installs, as REGISTRY/REPOSITORY:TAG@sha256:DIGEST")
	f.StringVar(&o.turtlesCAPIImage, "rancher-cluster-api-image", "", "the Cluster API controller image that Turtles runs, as REGISTRY/REPOSITORY:TAG@sha256:DIGEST")
	f.StringVar(&o.monitoringChart, "monitoring-chart", "", "kube-prometheus-stack chart, for clusters that switch monitoring on, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.kubeRBACProxy, "kube-rbac-proxy-image", "", "kube-rbac-proxy image, in front of the metrics monitoring scrapes and of Loki, as REGISTRY/REPOSITORY:TAG@sha256:DIGEST")
	f.StringVar(&o.lokiChart, "loki-chart", "", "Loki chart, for clusters that switch logs on, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.alloyChart, "alloy-chart", "", "Grafana Alloy chart, which collects the logs of clusters that switch logs on, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.alloyImage, "alloy-image", "", "Grafana Alloy image, as REGISTRY/REPOSITORY:TAG@sha256:DIGEST")
	f.StringVar(&o.veleroChart, "velero-chart", "", "Velero chart, for clusters that switch backups on, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.veleroImage, "velero-image", "", "Velero image, as REGISTRY/REPOSITORY:TAG@sha256:DIGEST")
	f.StringVar(&o.veleroPlugin, "velero-plugin-image", "", "image of Velero's plugin for S3, as REGISTRY/REPOSITORY:TAG@sha256:DIGEST")
	f.StringVar(&o.kyvernoChart, "kyverno-chart", "", "Kyverno chart, for clusters that have Kyverno enforce pod security, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.kyvernoPolicies, "kyverno-policies-chart", "", "Kyverno's Pod Security Standards policies chart, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.istioChart, "istio-chart", "", "Istio's istiod chart, for clusters that switch Istio on, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.istioBaseChart, "istio-base-chart", "", "Istio's base chart, with its CRDs, at istiod's version, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.istioCNIChart, "istio-cni-chart", "", "Istio's cni chart at istiod's version, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.istioZtunnelChart, "istio-ztunnel-chart", "", "Istio's ztunnel chart at istiod's version, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.traefikChart, "traefik-chart", "", "Traefik chart, the ingress controller of distributions without one of their own, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.metalLBChart, "metallb-chart", "", "MetalLB chart, for clusters whose load balancer is MetalLB, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.kubeVipChart, "kube-vip-chart", "", "kube-vip chart, for clusters whose load balancer is kube-vip, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.kubeVipImage, "kube-vip-image", "", "kube-vip image, as REGISTRY/REPOSITORY:TAG@sha256:DIGEST")
	f.StringVar(&o.kubeVipCloudChart, "kube-vip-cloud-provider-chart", "", "kube-vip's cloud provider chart, which hands kube-vip's Services their addresses, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.argoCDChart, "argocd-chart", "", "Argo CD chart, for clusters whose GitOps engine is Argo CD, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.fluxOperatorChart, "flux-operator-chart", "", "Flux Operator chart, for clusters whose GitOps engine is Flux, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.r.Charts.FluxVersion, "flux-version", "", "Flux release the Flux Operator installs from its own image, as MAJOR.MINOR.PATCH")
	for _, flag := range []string{"ccm-chart", "csi-chart", "csi-newest-chart", "snapshot-controller-chart", "cilium-chart", "calico-chart", "calico-images", "headlamp-chart", "cert-manager-chart", "rancher-chart", "rancher-kubernetes", "rancher-turtles-image", "rancher-cluster-api-image", "monitoring-chart", "kube-rbac-proxy-image", "loki-chart", "alloy-chart", "alloy-image", "velero-chart", "velero-image", "velero-plugin-image", "kyverno-chart", "kyverno-policies-chart", "istio-chart", "istio-base-chart", "istio-cni-chart", "istio-ztunnel-chart", "traefik-chart", "metallb-chart", "kube-vip-chart", "kube-vip-image", "kube-vip-cloud-provider-chart", "argocd-chart", "flux-operator-chart", "flux-version"} {
		_ = cobra.MarkFlagRequired(f, flag)
	}
}

// grantFlags are those that let clusters' tokens hold more than their pools: Datastore.Allocate
// for the CSI plugin's newest release, Sys.Audit on / for the cloud controller manager's HA group
// labels, and the proxy that copies the volumes of clusters taking volume snapshots.
func (o *controllerOptions) grantFlags(f *pflag.FlagSet) {
	f.StringVar(&o.image, "image", "", "Kubehenge's own image, as REPOSITORY@sha256:DIGEST. Volume snapshots need it, and so do etcd restores from the backup volume on kubeadm, RKE2 and k3s")
	f.StringVar(&o.snapshotChart, "snapshot-controller-chart", "", "the volume snapshot controller's chart, with its CRDs and the VolumeSnapshotClass, for clusters that take volume snapshots, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.settings.SysAuditGroup, "sys-audit-group", "", "Proxmox VE group holding Sys.Audit on /, joined by the user of each cluster that asks for the cloud controller manager's HA rule labels. Empty, no cluster joins it")
	f.StringVar(&o.csiNewestChart, "csi-newest-chart", "", "the CSI plugin's newest release, for clusters whose token holds Datastore.Allocate on their storage, as REPOSITORY/NAME:VERSION@sha256:DIGEST")
	f.StringVar(&o.settings.DatastoreRole, "datastore-allocate-role", "", "Proxmox VE role holding Datastore.Allocate, given on its storage to each cluster that asks for it. Empty, no cluster holds it")
	f.StringSliceVar(&o.r.DatastoreAllocate.Management, "management-storages", nil, "storages the management cluster uses, on which no cluster may hold Datastore.Allocate (comma-separated)")
}

// addAutoscalerFlags adds the flags of the cluster autoscalers the controller runs. Their images
// are required, as the add-ons' are.
func (o *controllerOptions) addAutoscalerFlags(f *pflag.FlagSet) {
	f.StringVar(&o.autoscaler.Namespace, "autoscaler-namespace", provisioner.DefaultAutoscalerNamespace, "namespace of the cluster autoscalers that run in the management cluster, with their accounts, tokens and the admission policy's ConfigMap")
	f.StringSliceVar(&o.autoscalerImages, "autoscaler-images", nil, "the cluster autoscaler's images, one for each Kubernetes minor version, as REGISTRY/REPOSITORY:v1.MINOR.PATCH@sha256:DIGEST (comma-separated)")
	f.StringVar(&o.autoscaler.Management.Server, "management-endpoint", "", "the management cluster's API as workload clusters reach it, such as https://192.0.2.10:6443. Autoscalers that run inside their cluster need it")
	_ = cobra.MarkFlagRequired(f, "autoscaler-images")
}

// readPlaces decodes --token-places and adds the places the other flags name.
func (o *controllerOptions) readPlaces() error {
	if o.tokenPlaces != "" {
		if err := json.Unmarshal([]byte(o.tokenPlaces), &o.places); err != nil {
			return fmt.Errorf("--token-places: %w", err)
		}
	}
	o.places.WorkloadPool, o.places.ClusterGroup, o.places.BootLogs = o.r.WorkloadPool, o.settings.Group, o.bootLogs
	return nil
}

// controllerEndpoint is how the workload clusters reach the Proxmox VE API.
func controllerEndpoint(conn *pve.Config, ca string, fallbacks []string) provisioner.Endpoint {
	return provisioner.Endpoint{URL: strings.TrimSuffix(conn.URL, "/"), CA: ca, Insecure: conn.Insecure, Fallbacks: fallbacks}
}

func (o *controllerOptions) run(ctx context.Context, conn *pve.Config) error {
	if conn.CAFile == "" {
		return errors.New("--proxmox-ca is required: workload clusters are given the CA to verify the Proxmox VE API with")
	}
	if err := provisioner.ValidWorkloadPool(o.r.WorkloadPool); err != nil {
		return fmt.Errorf("--workload-pool: %w", err)
	}
	if err := o.readPlaces(); err != nil {
		return err
	}
	o.connect = func(token string) (*proxmox.Client, error) {
		return pve.Connect(pve.Config{URL: conn.URL, Token: token, CAFile: conn.CAFile, Insecure: conn.Insecure})
	}
	ca, err := os.ReadFile(conn.CAFile)
	if err != nil {
		return fmt.Errorf("--proxmox-ca: %w", err)
	}
	cloud, err := o.newCloud(conn)
	if err != nil {
		return err
	}
	rancherMinors, providers, err := o.parseFlags()
	if err != nil {
		return err
	}
	distributions := &provisioner.Distributions{ClassNamespace: o.r.ClassNamespace, Providers: providers}
	o.completeReconciler(cloud, controllerEndpoint(conn, string(ca), o.fallbacks), rancherMinors)

	logger, err := o.logs.zapLogger()
	if err != nil {
		return err
	}
	setControllerLogger(logger)
	scheme, err := controllerScheme()
	if err != nil {
		return err
	}
	extensions, err := o.newExtensionServer()
	if err != nil {
		return err
	}
	mgr, err := o.newManager(scheme, extensions, distributions)
	if err != nil {
		return err
	}
	remotes := &provisioner.Remotes{Reader: mgr.GetClient()}
	registrar := &provisioner.Registrar{Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, Remotes: remotes}
	if err = o.setUpControllers(mgr, registrar, distributions, cloud); err != nil {
		return err
	}
	if err = o.addReclaimer(mgr, conn, cloud, remotes); err != nil {
		return err
	}
	holds := &provisioner.AddressHolds{
		Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, WorkloadPool: o.r.WorkloadPool,
		Proxmox: cloud.Client, AgentReads: o.bootLogs, Events: mgr.GetEventRecorder("kubehenge"),
	}
	if err = o.addPlacement(mgr, extensions, scheme, o.newHooks(mgr, registrar, cloud, rancherMinors), holds, cloud); err != nil {
		return err
	}
	if err = o.addUpgrader(mgr, cloud.Client, rancherMinors, remotes); err != nil {
		return err
	}
	if err = o.addWatches(mgr, remotes, cloud.Client, holds); err != nil {
		return err
	}
	if err = o.addProbes(mgr); err != nil {
		return err
	}
	if err = mgr.Start(ctx); err != nil {
		return fmt.Errorf("the controller manager: %w", err)
	}
	return nil
}

// newCloud connects to Proxmox VE with the controller's token, and signs clusters' users in there
// to create their own tokens.
func (o *controllerOptions) newCloud(conn *pve.Config) (*provisioner.Proxmox, error) {
	c, err := pve.Connect(*conn)
	if err != nil {
		return nil, fmt.Errorf("connecting to Proxmox VE: %w", err)
	}
	accounts, err := pve.NewAccounts(*conn)
	if err != nil {
		return nil, fmt.Errorf("connecting to Proxmox VE: %w", err)
	}
	connect := func(token string) (*proxmox.Client, error) {
		return pve.Connect(pve.Config{URL: conn.URL, Token: token, CAFile: conn.CAFile, Insecure: conn.Insecure})
	}
	return &provisioner.Proxmox{Client: c, Accounts: accounts, Settings: o.settings, ProbeTTL: nodeProbeTTL, Connect: connect}, nil
}

// newHooks makes the Runtime SDK hooks, which check a cluster against the same grants and pins as
// the reconciler.
func (o *controllerOptions) newHooks(mgr ctrl.Manager, registrar *provisioner.Registrar, cloud *provisioner.Proxmox, rancherMinors provisioner.KubernetesMinors) *provisioner.Hooks {
	return &provisioner.Hooks{
		Reader:            mgr.GetAPIReader(),
		Classes:           mgr.GetClient(),
		ClassNamespace:    o.r.ClassNamespace,
		Registrar:         registrar,
		RancherKubernetes: rancherMinors,
		Nodes:             cloud,
		Sites:             cloud,
		Bridges:           cloud,
		SecurityGroups:    cloud,
		APIReach:          cloud,
		Endpoint:          o.r.Endpoint.URL,
		Egress:            o.r.Egress,
		ManagementAPI:     o.autoscaler.Management.Server,
		Management: &provisioner.FirewallSources{
			Reader: mgr.GetAPIReader(), Namespace: o.r.ClassNamespace, Management: o.managementAddrs,
			API: o.autoscaler.Management.Server, Bridge: o.managementBridge, VLAN: o.managementVLAN, Nodes: o.managementNodes,
		},
		DatastoreAllocate: o.r.DatastoreAllocate,
		SysAuditGroup:     o.r.SysAuditGroup,
		VolumeSnapshots:   o.r.VolumeSnapshots,
		Releases:          o.releaseChecksums(mgr.GetAPIReader()),
		Client:            mgr.GetClient(),
		Soak:              o.nodeImageSoak,
		Now:               time.Now,
		SiteCA:            func() string { return o.r.SiteCA },
	}
}

// releaseChecksums reads the release pins and, from the mirror when one is set, the releases. The
// mirror's authority is its own, else the site CA.
func (o *controllerOptions) releaseChecksums(reader client.Reader) *provisioner.ReleaseChecksums {
	return &provisioner.ReleaseChecksums{
		Pins:   provisioner.DefaultReleasePins(),
		Store:  &provisioner.PinStore{Reader: reader, Namespace: o.r.ClassNamespace},
		Mirror: func() provisioner.ReleaseMirror { return o.releaseMirror },
		SiteCA: func() string { return o.r.SiteCA },
	}
}

// parseFlags reads the flags that hold more than one value in a string: the charts, the Pod
// Security exemptions, Rancher's Kubernetes versions and the classes' providers.
func (o *controllerOptions) parseFlags() (provisioner.KubernetesMinors, map[string][]string, error) {
	var none provisioner.KubernetesMinors
	if err := o.parseCharts(); err != nil {
		return none, nil, err
	}
	if err := strictJSON(o.podSecurityExempt, &o.r.Charts.PodSecurityExempt); err != nil {
		return none, nil, fmt.Errorf("--pod-security-exempt: %w", err)
	}
	rancherMinors, err := provisioner.ParseKubernetesMinors(o.rancherKubernetes)
	if err != nil {
		return none, nil, fmt.Errorf("--rancher-kubernetes: %w", err)
	}
	providers, err := provisioner.ParseClassProviders(o.classProviders)
	if err != nil {
		return none, nil, fmt.Errorf("--class-providers: %w", err)
	}
	return rancherMinors, providers, nil
}

// completeReconciler gives the reconciler what only the parsed flags and the connection make: the
// grants clusters may ask for are the Proxmox VE settings', so both read the same flags.
func (o *controllerOptions) completeReconciler(cloud *provisioner.Proxmox, endpoint provisioner.Endpoint, rancherMinors provisioner.KubernetesMinors) {
	o.r.Cloud = cloud
	o.r.DatastoreAllocate.Role = o.settings.DatastoreRole
	o.r.SysAuditGroup = o.settings.SysAuditGroup
	o.r.Endpoint = endpoint
	o.r.RancherKubernetes = rancherMinors
}

// newExtensionServer is the Runtime Extension server Cluster API calls the hooks through.
func (o *controllerOptions) newExtensionServer() (*server.Server, error) {
	catalog := runtimecatalog.New()
	if err := runtimehooksv1.AddToCatalog(catalog); err != nil {
		return nil, fmt.Errorf("the runtime hooks' catalog: %w", err)
	}
	extensions, err := server.New(server.Options{Host: o.extensionHost, Port: o.port, CertDir: o.certDir, Catalog: catalog})
	if err != nil {
		return nil, fmt.Errorf("the Runtime Extension server: %w", err)
	}
	return extensions, nil
}

// addReclaimer adds what deletes the volumes of clusters' released persistent volumes, signed in
// with each cluster's own token, and what snapshots and restores clusters' etcd.
func (o *controllerOptions) addReclaimer(mgr manager.Manager, conn *pve.Config, cloud *provisioner.Proxmox, remotes *provisioner.Remotes) error {
	if err := o.addEtcd(mgr, cloud.Client, remotes); err != nil {
		return err
	}
	if err := o.addBootLogs(mgr, cloud.Client); err != nil {
		return err
	}
	reclaimer := &provisioner.Reclaimer{
		Client:         mgr.GetClient(),
		ClassNamespace: o.r.ClassNamespace,
		Connect: func(token string) (*proxmox.Client, error) {
			return pve.Connect(pve.Config{URL: conn.URL, Token: token, CAFile: conn.CAFile, Insecure: conn.Insecure})
		},
		Mover:   cloud,
		Remotes: remotes,
		// The CSI plugin retries a released volume's deletion until this has deleted it.
		Interval: time.Minute,
	}
	if err := mgr.Add(reclaimer); err != nil {
		return fmt.Errorf("the reclaimer: %w", err)
	}
	return nil
}

// strictJSON decodes s into v, refusing a key v has no field for and anything after the value: a
// misspelt key, or the keys after a brace closed too early, would otherwise leave their namespaces
// held to the cluster's level without a word.
func strictJSON(s string, v any) error {
	d := json.NewDecoder(strings.NewReader(s))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("decoding: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("decoding: more follows after the first JSON value")
	}
	return nil
}

// parseCharts reads every chart flag, with the chart's values, into the reconciler's charts.
func (o *controllerOptions) parseCharts() error {
	var values map[string]map[string]any
	if err := json.Unmarshal([]byte(o.chartValues), &values); err != nil {
		return fmt.Errorf("--chart-values: %w", err)
	}
	for _, c := range []struct {
		flag  string
		value string
		chart *provisioner.Chart
	}{
		{"--ccm-chart", o.ccmChart, &o.r.Charts.CCM},
		{"--csi-chart", o.csiChart, &o.r.Charts.CSI},
		{"--csi-newest-chart", o.csiNewestChart, &o.r.Charts.CSINewest},
		{"--snapshot-controller-chart", o.snapshotChart, &o.r.Charts.SnapshotController},
		{"--cilium-chart", o.ciliumChart, &o.r.Charts.Cilium},
		{"--calico-chart", o.calicoChart, &o.r.Charts.Calico},
		{"--headlamp-chart", o.headlampChart, &o.r.Charts.Headlamp},
		{"--cert-manager-chart", o.certManagerChart, &o.r.Charts.CertManager},
		{"--rancher-chart", o.rancherChart, &o.r.Charts.Rancher},
		{"--monitoring-chart", o.monitoringChart, &o.r.Charts.Monitoring},
		{"--loki-chart", o.lokiChart, &o.r.Charts.Loki},
		{"--alloy-chart", o.alloyChart, &o.r.Charts.Alloy},
		{"--velero-chart", o.veleroChart, &o.r.Charts.Velero},
		{"--kyverno-chart", o.kyvernoChart, &o.r.Charts.Kyverno},
		{"--kyverno-policies-chart", o.kyvernoPolicies, &o.r.Charts.KyvernoPolicies},
		{"--istio-chart", o.istioChart, &o.r.Charts.Istio},
		{"--istio-base-chart", o.istioBaseChart, &o.r.Charts.IstioBase},
		{"--istio-cni-chart", o.istioCNIChart, &o.r.Charts.IstioCNI},
		{"--istio-ztunnel-chart", o.istioZtunnelChart, &o.r.Charts.IstioZtunnel},
		{"--traefik-chart", o.traefikChart, &o.r.Charts.Traefik},
		{"--metallb-chart", o.metalLBChart, &o.r.Charts.MetalLB},
		{"--kube-vip-chart", o.kubeVipChart, &o.r.Charts.KubeVip},
		{"--kube-vip-cloud-provider-chart", o.kubeVipCloudChart, &o.r.Charts.KubeVipCloudProvider},
		{"--argocd-chart", o.argoCDChart, &o.r.Charts.ArgoCD},
		{"--flux-operator-chart", o.fluxOperatorChart, &o.r.Charts.FluxOperator},
	} {
		var err error
		if *c.chart, err = provisioner.ParseChart(c.value); err != nil {
			return fmt.Errorf("%s: %w", c.flag, err)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(c.flag, "--"), "-chart")
		c.chart.Values = values[name]
		delete(values, name)
	}
	if len(values) > 0 {
		return fmt.Errorf("--chart-values: no chart is called %s", strings.Join(slices.Sorted(maps.Keys(values)), ", "))
	}
	if err := o.parseMirrors(); err != nil {
		return err
	}
	for _, i := range []struct {
		flag  string
		value string
		image *provisioner.Image
	}{
		{"--kube-rbac-proxy-image", o.kubeRBACProxy, &o.r.Charts.KubeRBACProxy},
		{"--alloy-image", o.alloyImage, &o.r.Charts.AlloyImage},
		{"--velero-image", o.veleroImage, &o.r.Charts.VeleroImage},
		{"--velero-plugin-image", o.veleroPlugin, &o.r.Charts.VeleroPlugin},
		{"--kube-vip-image", o.kubeVipImage, &o.r.Charts.KubeVipImage},
		{"--rancher-turtles-image", o.turtlesImage, &o.r.Charts.Turtles},
		{"--rancher-cluster-api-image", o.turtlesCAPIImage, &o.r.Charts.TurtlesClusterAPI},
	} {
		var err error
		if *i.image, err = provisioner.ParseImage(i.value); err != nil {
			return fmt.Errorf("%s: %w", i.flag, err)
		}
	}
	var err error
	if o.image != "" {
		if o.r.VolumeSnapshots.ProxyImage, err = provisioner.ParseCSIProxyImage(o.image); err != nil {
			return fmt.Errorf("--image: %w", err)
		}
	}
	if o.r.Charts.CalicoImages, err = provisioner.ParseCalicoImages(o.calicoImages); err != nil {
		return fmt.Errorf("--calico-images: %w", err)
	}
	if o.autoscaler.Images, err = provisioner.ParseAutoscalerImages(o.autoscalerImages); err != nil {
		return fmt.Errorf("--autoscaler-images: %w", err)
	}
	return nil
}

// parseMirrors reads the chart mirrors, which have to belong to the charts parsed, and the proxy
// the add-ons take by default.
func (o *controllerOptions) parseMirrors() error {
	mirrors, err := provisioner.ParseChartMirrors(o.chartMirrors)
	if err == nil {
		err = mirrors.Check(o.r.Charts.Pinned())
	}
	if err != nil {
		return fmt.Errorf("--chart-mirror: %w", err)
	}
	o.r.Charts.Mirrors = mirrors
	o.r.Egress = provisioner.Egress{URL: o.egressProxy, NoProxy: provisioner.SplitNoProxy(o.egressNoProxy)}
	return o.parseReleaseMirror()
}

// parseReleaseMirror reads the release mirror, the site CA and the site time zone. It refuses a
// mirror address a node could not be handed, or a file it cannot read, and leaves the rest to each
// cluster's report.
func (o *controllerOptions) parseReleaseMirror() error {
	if o.releaseMirrorCA != "" {
		ca, err := os.ReadFile(o.releaseMirrorCA)
		if err != nil {
			return fmt.Errorf("--release-mirror-ca: %w", err)
		}
		o.releaseMirror.CABundle = string(ca)
	}
	if o.timeZone != "" {
		// Schedules stay in UTC. A wrong zone is no reason to stop the controller, which the clusters'
		// upgrades, snapshots and deletions depend on. Each reconcile reports it on its cluster.
		if err := provisioner.SetDefaultTimeZone(o.timeZone); err != nil {
			o.r.SiteTimeZoneProblem = fmt.Sprintf("--time-zone: %v", err)
		}
	}
	if o.siteCAFile != "" {
		ca, err := os.ReadFile(o.siteCAFile)
		if err != nil {
			return fmt.Errorf("--site-ca: %w", err)
		}
		// A damaged authority, or one that has run out, is no reason to stop the controller, which the
		// clusters' upgrades, snapshots and deletions depend on. Each reconcile reports it on its
		// cluster, and a damaged one reaches no node. A sound one is given as the classes' schemas
		// take it, whatever is written between its certificates.
		plain, err := provisioner.NormaliseCertificateBundle(string(ca))
		if err == nil {
			err = provisioner.CheckCertificateBundle(plain, time.Time{})
		}
		if err != nil {
			o.r.SiteCAProblem = fmt.Sprintf("--site-ca: the authority %v", err)
		} else {
			o.r.SiteCA = strings.TrimSpace(plain)
		}
	}
	if err := o.releaseMirror.CheckAddress(); err != nil {
		return fmt.Errorf("--release-mirror: %w", err)
	}
	// A damaged or lapsed authority is no reason to stop the controller either. Only the nodes'
	// downloads from the mirror need it, and each reconcile reports it on its cluster.
	if err := o.releaseMirror.CheckAuthority(time.Now()); err != nil {
		o.r.ReleaseMirrorProblem = fmt.Sprintf("--release-mirror-ca: %v", err)
	}
	return nil
}

func controllerScheme() (*runtime.Scheme, error) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, clusterv1.AddToScheme, addonsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			return nil, fmt.Errorf("the controller's scheme: %w", err)
		}
	}
	return scheme, nil
}

// metricsOptions serve the metrics over HTTPS, to callers the API server authenticates and
// authorises to get /metrics, as the chart's kubehenge-metrics-reader role allows. They are served
// with the Runtime Extension server's certificate, which names the metrics Service too, so that a
// scraper verifies the controller against the CA in its Secret. HTTP/2 is off: its rapid reset and
// stream floods reach a server whatever the authorisation behind it.
func (o *controllerOptions) metricsOptions() metricsserver.Options {
	return metricsserver.Options{
		BindAddress:    o.metricsAddr,
		SecureServing:  true,
		CertDir:        o.certDir,
		FilterProvider: filters.WithAuthenticationAndAuthorization,
		TLSOpts:        []func(*tls.Config){func(c *tls.Config) { c.NextProtos = []string{"http/1.1"} }},
	}
}

func (o *controllerOptions) newManager(scheme *runtime.Scheme, extensions *server.Server, distributions *provisioner.Distributions) (manager.Manager, error) {
	lease, renew, retry := leaseDuration, renewDeadline, retryPeriod
	ofClass, err := labels.NewRequirement(provisioner.ClassLabel, selection.Exists, nil)
	if err != nil {
		return nil, fmt.Errorf("the ClusterClass label's selector: %w", err)
	}
	controlPlane, err := labels.NewRequirement(clusterv1.MachineControlPlaneLabel, selection.Exists, nil)
	if err != nil {
		return nil, fmt.Errorf("the control-plane label's selector: %w", err)
	}
	configMaps := map[string]cache.Config{o.r.ClassNamespace: {}}
	// The admission policy's ConfigMap alone, whose deletion the autoscaler reconciler answers. A
	// shared class namespace keeps its own selector.
	if o.autoscaler.Namespace != o.r.ClassNamespace {
		configMaps[o.autoscaler.Namespace] = cache.Config{
			LabelSelector: labels.Everything(),
			FieldSelector: fields.OneTermEqualSelector("metadata.name", provisioner.AutoscalerPolicy),
		}
	}
	cached := map[client.Object]cache.ByObject{
		&clusterv1.ClusterClass{}: {Namespaces: map[string]cache.Config{o.r.ClassNamespace: {}}},
		// Watched for Proxmox VE HA, which takes part only for control-plane VMs.
		&clusterv1.Machine{}: {Label: labels.NewSelector().Add(*controlPlane)},
		&corev1.ConfigMap{}:  {Namespaces: configMaps, Label: labels.NewSelector().Add(*ofClass)},
	}
	// Only the chart's own webhook configurations, which is also all the controller may list.
	cached[&admissionv1.ValidatingWebhookConfiguration{}] = cache.ByObject{Field: fields.OneTermEqualSelector("metadata.name", provisioner.ValidatingWebhookName)}
	cached[&admissionv1.MutatingWebhookConfiguration{}] = cache.ByObject{Field: fields.OneTermEqualSelector("metadata.name", provisioner.MutatingWebhookName)}
	// The providers' Deployments, and the cluster autoscalers' that run in the management cluster.
	deployments := map[string]cache.Config{o.autoscaler.Namespace: {}}
	for _, ns := range distributions.Namespaces() {
		deployments[ns] = cache.Config{}
	}
	cached[&appsv1.Deployment{}] = cache.ByObject{Namespaces: deployments}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                        scheme,
		LeaderElection:                o.leaderElect,
		LeaderElectionID:              "kubehenge-controller",
		LeaderElectionReleaseOnCancel: true,
		LeaseDuration:                 &lease,
		RenewDeadline:                 &renew,
		RetryPeriod:                   &retry,
		HealthProbeBindAddress:        o.healthAddr,
		Metrics:                       o.metricsOptions(),
		WebhookServer:                 extensions,
		Cache: cache.Options{
			// Nothing here reads who last wrote which field.
			DefaultTransform: cache.TransformStripManagedFields(),
			ByObject:         cached,
		},
		// Secrets are read directly: caching them would mean watching every Secret in the
		// management cluster, and the same goes for the autoscalers' ServiceAccounts and
		// RoleBindings. Machines too: the cache holds only control-plane ones, and every Machine is
		// counted while a cluster is deleted.
		Client: client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{
			&corev1.Secret{}, &clusterv1.Machine{}, &corev1.ServiceAccount{}, &rbacv1.RoleBinding{},
		}}},
	})
	if err != nil {
		return nil, fmt.Errorf("the controller manager: %w", err)
	}
	return mgr, nil
}

// setUpControllers adds the reconciler, what marks clusters whose machines stalled, the
// registrar, what taints control-plane nodes, what approves kubeadm kubelets' serving
// certificates, what keeps the identities in the clusters, what runs their autoscalers and, when
// some distribution's providers run only while used, the controller that starts and stops them.
func (o *controllerOptions) setUpControllers(mgr manager.Manager, registrar *provisioner.Registrar, distributions *provisioner.Distributions, cloud *provisioner.Proxmox) error {
	o.r.Client = mgr.GetClient()
	o.r.Reader = mgr.GetAPIReader()
	o.r.Registrar = registrar
	o.r.Remotes = registrar.Remotes
	o.r.Events = mgr.GetEventRecorder("kubehenge")
	if err := o.r.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the cluster reconciler: %w", err)
	}
	progress := &provisioner.ProgressReconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, Events: o.r.Events}
	if err := progress.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the machine progress: %w", err)
	}
	if err := registrar.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the Rancher registrar: %w", err)
	}
	tainter := &provisioner.TaintReconciler{Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, Remotes: registrar.Remotes}
	if err := tainter.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the control-plane taints: %w", err)
	}
	silencer := &provisioner.SilenceReconciler{Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, Alertmanagers: registrar.Remotes.Alertmanager}
	if err := silencer.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the silences: %w", err)
	}
	approver := &provisioner.ServingCertApprover{
		Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, Remotes: registrar.Remotes, Events: mgr.GetEventRecorder("kubehenge"),
	}
	if err := approver.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the kubelet serving certificates: %w", err)
	}
	identities := &provisioner.WorkloadIdentities{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, MountNamespace: o.autoscaler.Namespace, Remotes: registrar.Remotes,
		HeadlampNamespaces: o.headlampSignIn,
	}
	if err := identities.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the workload identities: %w", err)
	}
	bundle, err := provisioner.LoadGatewayAPI()
	if err != nil {
		return fmt.Errorf("the Gateway API: %w", err)
	}
	gatewayAPI := &provisioner.GatewayAPIReconciler{Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, Remotes: registrar.Remotes, Bundle: bundle}
	if err = gatewayAPI.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the Gateway API: %w", err)
	}
	firewall := &provisioner.FirewallSources{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Namespace: o.r.ClassNamespace,
		Management: o.managementAddrs, Interval: firewallSourcesInterval, Datacenter: cloud,
		Events: mgr.GetEventRecorder("kubehenge"),
	}
	if err = mgr.Add(firewall); err != nil {
		return fmt.Errorf("the firewall sources: %w", err)
	}
	vmFirewall := &provisioner.VMFirewall{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, WorkloadPool: o.r.WorkloadPool,
		Proxmox: cloud.Client, Sources: firewall, Events: mgr.GetEventRecorder("kubehenge"),
	}
	if err = vmFirewall.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the VM firewall: %w", err)
	}
	if err = addSweeps(mgr); err != nil {
		return err
	}
	for _, refresh := range []*provisioner.WebhookRefresh{
		{New: func() client.Object { return &admissionv1.ValidatingWebhookConfiguration{} }, Name: provisioner.ValidatingWebhookName},
		{New: func() client.Object { return &admissionv1.MutatingWebhookConfiguration{} }, Name: provisioner.MutatingWebhookName},
	} {
		refresh.Client, refresh.Reader = mgr.GetClient(), mgr.GetAPIReader()
		if err = refresh.SetupWithManager(mgr); err != nil {
			return fmt.Errorf("the webhook refresh: %w", err)
		}
	}
	if err = o.addAutoscalers(mgr, registrar.Remotes); err != nil {
		return err
	}
	if len(distributions.Providers) == 0 {
		return nil
	}
	distributions.Client = mgr.GetClient()
	if err = distributions.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the distributions' providers: %w", err)
	}
	return nil
}

// addSweeps adds the periodic checks of the credentials and Secrets stored ahead of their clusters.
func addSweeps(mgr manager.Manager) error {
	if err := mgr.Add(&provisioner.CredentialOrphans{Client: mgr.GetClient(), Interval: credentialOrphansInterval, Grace: credentialOrphansGrace}); err != nil {
		return fmt.Errorf("the credentials stored ahead of their clusters: %w", err)
	}
	if err := mgr.Add(&provisioner.SpecSecrets{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Interval: specSecretsInterval}); err != nil {
		return fmt.Errorf("the record of the Secrets labelled for clusters: %w", err)
	}
	return nil
}

// addAutoscalers adds what runs a cluster autoscaler for every cluster with an autoscaled pool. One
// that runs inside its cluster trusts the management cluster's API with the CA the controller's own
// account trusts it with.
func (o *controllerOptions) addAutoscalers(mgr manager.Manager, remotes *provisioner.Remotes) error {
	a := &o.autoscaler
	a.Client = mgr.GetClient()
	a.ClassNamespace = o.r.ClassNamespace
	a.Remotes = remotes
	a.Events = mgr.GetEventRecorder("kubehenge")
	if a.Management.Server != "" {
		cfg := mgr.GetConfig()
		a.Management.CA = cfg.CAData
		if len(a.Management.CA) == 0 && cfg.CAFile != "" {
			ca, err := os.ReadFile(cfg.CAFile)
			if err != nil {
				return fmt.Errorf("the management cluster's CA: %w", err)
			}
			a.Management.CA = ca
		}
	}
	if err := a.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the cluster autoscalers: %w", err)
	}
	return nil
}

// addPlacement serves the hooks, among them the patch naming the nodes capmox may use, and adds the
// Placer that keeps the online nodes those come from recorded on every cluster, and what keeps
// control-plane VMs apart with Proxmox VE HA.
func (o *controllerOptions) addPlacement(mgr manager.Manager, extensions *server.Server, scheme *runtime.Scheme, hooks *provisioner.Hooks, holds *provisioner.AddressHolds, cloud *provisioner.Proxmox) error {
	if err := addHooks(extensions, scheme, hooks, holds); err != nil {
		return err
	}
	placer := &provisioner.Placer{
		Client:         mgr.GetClient(),
		ClassNamespace: o.r.ClassNamespace,
		Nodes:          cloud,
		Sites:          cloud,
		Interval:       placementInterval,
		Events:         mgr.GetEventRecorder("kubehenge"),
		WorkloadPool:   o.r.WorkloadPool,
		Soak:           o.nodeImageSoak,
	}
	if hooks.Registrar != nil {
		placer.Workload = hooks.Registrar.Remotes.Workload
	}
	if err := mgr.Add(placer); err != nil {
		return fmt.Errorf("the placer: %w", err)
	}
	rules := &provisioner.HARules{
		Reader:    mgr.GetAPIReader(),
		Client:    mgr.GetClient(),
		Namespace: o.r.ClassNamespace,
		Proxmox:   cloud.Client,
		Offer:     o.offerHARules,
		Interval:  haRulesInterval,
	}
	if err := mgr.Add(rules); err != nil {
		return fmt.Errorf("the HA rules offered: %w", err)
	}
	reach := &provisioner.ProxmoxReach{
		Reader:    mgr.GetAPIReader(),
		Client:    mgr.GetClient(),
		Namespace: o.r.ClassNamespace,
		Proxmox:   cloud.Client,
		Interval:  proxmoxReachInterval,
		Tokens:    o.tokenProbes(mgr, cloud.Client),

		Unreachable: cloud.Unreachable,
	}
	if err := mgr.Add(reach); err != nil {
		return fmt.Errorf("the Proxmox VE reachability check: %w", err)
	}
	return o.addHA(mgr, cloud)
}

// addUpgrader adds what upgrades clusters automatically in their windows, what upgrades Talos
// clusters' nodes in place to their Talos release, and what records the templates there are, which
// the upgraders and the interface go by.
func (o *controllerOptions) addUpgrader(mgr manager.Manager, c *proxmox.Client, rancherMinors provisioner.KubernetesMinors, remotes *provisioner.Remotes) error {
	versions := &provisioner.TemplateVersions{
		Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, Proxmox: c, Interval: templateVersionsInterval,
		Soak: o.nodeImageSoak, Now: time.Now,
	}
	if o.templateRefresh {
		versions.Reader = mgr.GetAPIReader()
	}
	if err := mgr.Add(versions); err != nil {
		return fmt.Errorf("the template versions: %w", err)
	}
	talosPins := provisioner.DefaultReleasePins().Talos()
	upgrader := &provisioner.Upgrader{
		Client:         mgr.GetClient(),
		ClassNamespace: o.r.ClassNamespace,
		Releases: &provisioner.ChannelServer{
			HTTP:    &http.Client{Timeout: time.Minute},
			URLs:    provisioner.DefaultChannelURLs,
			Proxmox: c,
			Pins:    provisioner.DefaultReleasePins(),
			Store:   &provisioner.PinStore{Reader: mgr.GetAPIReader(), Namespace: o.r.ClassNamespace},
		},
		RancherKubernetes: rancherMinors,
		Interval:          o.upgradeInterval,
		Soak:              o.nodeImageSoak,
		TalosImages:       templates.DefaultSources(talosPins),
		Checker:           &provisioner.IdentityChecker{Reader: mgr.GetAPIReader(), Now: time.Now},
		Events:            mgr.GetEventRecorder("kubehenge"),
		Now:               time.Now,
		Informers:         mgr.GetCache(),
	}
	if err := mgr.Add(upgrader); err != nil {
		return fmt.Errorf("the upgrader: %w", err)
	}
	talos := &provisioner.TalosUpgrader{
		Client:         mgr.GetClient(),
		Reader:         mgr.GetAPIReader(),
		ClassNamespace: o.r.ClassNamespace,
		Images:         templates.DefaultSources(talosPins),
		Dial:           provisioner.DialTalos,
		Nodes:          &provisioner.RemoteDrainer{Remotes: remotes},
		Events:         mgr.GetEventRecorder("kubehenge"),
		Interval:       talosUpgradeInterval,
		Now:            time.Now,
	}
	if err := mgr.Add(talos); err != nil {
		return fmt.Errorf("the Talos upgrader: %w", err)
	}
	namespaces := &provisioner.NamespaceRequests{
		Client:    mgr.GetClient(),
		Reader:    mgr.GetAPIReader(),
		Namespace: o.r.ClassNamespace,
		Interval:  namespaceRequestsInterval,
	}
	if err := mgr.Add(namespaces); err != nil {
		return fmt.Errorf("the namespace requests: %w", err)
	}
	if !o.templateRefresh {
		return nil
	}
	requests := &provisioner.TemplateRequests{
		Client:    mgr.GetClient(),
		Reader:    mgr.GetAPIReader(),
		Namespace: o.r.ClassNamespace,
		Interval:  templateRequestsInterval,
		Now:       time.Now,
	}
	if err := mgr.Add(requests); err != nil {
		return fmt.Errorf("the template requests: %w", err)
	}
	return nil
}

// addEtcd adds what snapshots clusters' etcd into their backup targets or the backup volume, and
// what restores it from a snapshot through the VMs' guest agents, with --etcd-restore, in Jobs that
// alone hold the restore token. Without it every restore of kubeadm, RKE2 and k3s is done by hand.
func (o *controllerOptions) addEtcd(mgr manager.Manager, c *proxmox.Client, remotes *provisioner.Remotes) error {
	kube, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		return fmt.Errorf("a client for the backup volume: %w", err)
	}
	volume := &backupstore.Volume{
		Kube: kube, VMs: backupstore.ProxmoxVMs(o.connect),
		Log: slog.New(logr.ToSlogHandler(mgr.GetLogger().WithName("backup-volume"))),
	}
	if err = mgr.Add(&backupstore.Sleeper{Volume: volume, Every: time.Minute}); err != nil {
		return fmt.Errorf("the backup volume's sleeper: %w", err)
	}
	targets := &provisioner.ClusterTargets{
		Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, OpenStore: provisioner.OpenTarget,
		Volume: volume,
	}
	dialer := &provisioner.EtcdDialer{Reader: mgr.GetAPIReader(), Remotes: remotes, Talos: provisioner.DialTalos}
	snapshotter := &provisioner.EtcdSnapshotter{
		Client:         mgr.GetClient(),
		Reader:         mgr.GetAPIReader(),
		ClassNamespace: o.r.ClassNamespace,
		Etcd:           dialer,
		Targets:        targets,
		Events:         mgr.GetEventRecorder("kubehenge"),
	}
	if err := snapshotter.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the etcd snapshotter: %w", err)
	}
	maintainer := &provisioner.EtcdMaintainer{
		Client:         mgr.GetClient(),
		Reader:         mgr.GetAPIReader(),
		ClassNamespace: o.r.ClassNamespace,
		Etcd:           dialer,
		Events:         mgr.GetEventRecorder("kubehenge"),
	}
	if err := maintainer.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the etcd maintainer: %w", err)
	}
	restorer := &provisioner.EtcdRestorer{
		Client:         mgr.GetClient(),
		Reader:         mgr.GetAPIReader(),
		ClassNamespace: o.r.ClassNamespace,
		Targets:        targets,
		Etcd:           snapshotter.Etcd,
		Talos:          provisioner.DialTalos,
		APIs:           remotes,
		Workloads:      remotes,
		ReceiverImage:  o.r.VolumeSnapshots.ProxyImage,
		Events:         mgr.GetEventRecorder("kubehenge"),
	}
	if o.etcdRestore {
		restorer.Guests = &provisioner.JobGuests{Jobs: o.tokenJob(mgr, provisioner.GuestJobTemplate), Proxmox: c}
	}
	if err := restorer.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the etcd restorer: %w", err)
	}
	return nil
}

// addWatches adds what looks at every cluster for what Cluster API does not see through: a roll of
// a single control plane that stalled, certificates about to run out, VMs that do not run and
// storage nearly full.
func (o *controllerOptions) addWatches(mgr manager.Manager, remotes *provisioner.Remotes, c *proxmox.Client, holds *provisioner.AddressHolds) error {
	rolls := &provisioner.RollWatch{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, APIs: remotes, Events: mgr.GetEventRecorder("kubehenge"),
		Interval: time.Minute, StallAfter: o.r.StallAfter,
	}
	if err := mgr.Add(rolls); err != nil {
		return fmt.Errorf("the roll watch: %w", err)
	}
	certificates := &provisioner.CertificateWatch{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, Workload: remotes.Workload, Events: mgr.GetEventRecorder("kubehenge"),
		Interval: certificateWatchInterval, RenewingInterval: certificateRenewingInterval,
	}
	if err := mgr.Add(certificates); err != nil {
		return fmt.Errorf("the certificate watch: %w", err)
	}
	vms := &provisioner.VMWatch{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, WorkloadPool: o.r.WorkloadPool,
		Proxmox: c, Workloads: remotes, Events: mgr.GetEventRecorder("kubehenge"),
		Interval: vmWatchInterval, Holds: holds,
	}
	if o.bootLogs {
		vms.Files = &provisioner.ProxmoxGuestFiles{Client: c}
	}
	if err := mgr.Add(vms); err != nil {
		return fmt.Errorf("the VM watch: %w", err)
	}
	etcd := &provisioner.EtcdWatch{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, Proxmox: c, APIs: remotes, Workload: remotes.Workload,
		Talos: provisioner.DialTalos, Events: mgr.GetEventRecorder("kubehenge"), Interval: etcdWatchInterval,
	}
	if err := mgr.Add(etcd); err != nil {
		return fmt.Errorf("the etcd watch: %w", err)
	}
	etcdLatency := &provisioner.EtcdLatencyWatch{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, Events: mgr.GetEventRecorder("kubehenge"),
		Etcd:     &provisioner.EtcdDialer{Reader: mgr.GetAPIReader(), Remotes: remotes, Talos: provisioner.DialTalos},
		Interval: etcdLatencyInterval,
	}
	if err := mgr.Add(etcdLatency); err != nil {
		return fmt.Errorf("the etcd latency watch: %w", err)
	}
	inventory := &provisioner.VMInventory{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, WorkloadPool: o.r.WorkloadPool,
		Proxmox: c, Events: mgr.GetEventRecorder("kubehenge"), Interval: vmInventoryInterval,
	}
	if err := mgr.Add(inventory); err != nil {
		return fmt.Errorf("the VM inventory: %w", err)
	}
	return nil
}

// addBootLogs adds what reads nodes' boot logs: files through the guest agent, with the
// controller's own token, or a Talos node's logs through its API.
func (o *controllerOptions) addBootLogs(mgr manager.Manager, c *proxmox.Client) error {
	r := &provisioner.BootLogReconciler{
		Client:         mgr.GetClient(),
		Reader:         mgr.GetAPIReader(),
		ClassNamespace: o.r.ClassNamespace,
		Talos:          provisioner.DialTalosLogs,
	}
	if o.bootLogs {
		r.Files = &provisioner.ProxmoxGuestFiles{Client: c}
	}
	if err := r.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the boot log reader: %w", err)
	}
	return nil
}

// addHA adds the reconciler that has Proxmox VE HA keep clusters' control-plane VMs apart, with
// --proxmox-ha. It writes HA in Jobs that alone hold the HA token. Without it, the reconciler takes
// back the hooks it set before.
func (o *controllerOptions) addHA(mgr manager.Manager, cloud *provisioner.Proxmox) error {
	r := &provisioner.HAReconciler{
		Client:         mgr.GetClient(),
		Machines:       mgr.GetCache(),
		ClassNamespace: o.r.ClassNamespace,
		WorkloadPool:   o.r.WorkloadPool,
		Proxmox:        cloud.Client,
		Nodes:          cloud,
		Events:         mgr.GetEventRecorder("kubehenge"),
	}
	if o.proxmoxHA {
		r.HA = &provisioner.HAJobs{Jobs: o.tokenJob(mgr, provisioner.HAJobTemplate)}
	}
	if err := r.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("the Proxmox VE HA reconciler: %w", err)
	}
	return nil
}

// tokenProbes tests the controller's own token and every other token that exists: the HA and restore
// tokens through their Jobs, Cluster API's and the template builder's from their Secrets, and each
// cluster's.
func (o *controllerOptions) tokenProbes(mgr manager.Manager, c *proxmox.Client) *provisioner.TokenProbes {
	t := &provisioner.TokenProbes{
		Reader: mgr.GetAPIReader(), Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace,
		Places: o.places, Controller: c, Connect: o.connect,
	}
	if o.proxmoxHA {
		t.HA = o.tokenJob(mgr, provisioner.HAJobTemplate)
	}
	if o.etcdRestore {
		t.Restore = o.tokenJob(mgr, provisioner.GuestJobTemplate)
	}
	for _, s := range []struct {
		name, ref string
		needs     []provisioner.Need
	}{
		{"Cluster API provider", o.probeCapmox, provisioner.CapmoxNeeds(&o.places)},
		{"Template builder", o.probeBuilder, provisioner.TemplateBuilderNeeds(&o.places)},
	} {
		if namespace, name, ok := strings.Cut(s.ref, "/"); ok {
			t.Secrets = append(t.Secrets, provisioner.SecretProbe{Name: s.name, Namespace: namespace, From: name, Needs: s.needs})
		}
	}
	return t
}

// tokenJob runs requests in Jobs of the chart's PodTemplate template, beside the controller.
func (o *controllerOptions) tokenJob(mgr manager.Manager, template string) *provisioner.TokenJob {
	return &provisioner.TokenJob{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Namespace: o.r.ClassNamespace, Template: template}
}

// addHooks serves the Runtime Extension's hooks and the Cluster validation.
func addHooks(extensions *server.Server, scheme *runtime.Scheme, hooks *provisioner.Hooks, holds *provisioner.AddressHolds) error {
	handlers := []server.ExtensionHandler{
		{Hook: runtimehooksv1.BeforeClusterCreate, Name: "before-cluster-create", HandlerFunc: provisioner.Measured("before-cluster-create", hooks.BeforeClusterCreate)},
		{Hook: runtimehooksv1.BeforeClusterUpgrade, Name: "before-cluster-upgrade", HandlerFunc: provisioner.Measured("before-cluster-upgrade", hooks.BeforeClusterUpgrade)},
		{Hook: runtimehooksv1.BeforeClusterDelete, Name: "before-cluster-delete", HandlerFunc: provisioner.Measured("before-cluster-delete", hooks.BeforeClusterDelete)},
		{Hook: runtimehooksv1.GeneratePatches, Name: "generate-patches", HandlerFunc: provisioner.Measured("generate-patches", hooks.GeneratePatches)},
	}
	for i := range handlers {
		if err := extensions.AddExtensionHandler(handlers[i]); err != nil {
			return fmt.Errorf("hook %s: %w", handlers[i].Name, err)
		}
	}
	for path, h := range provisioner.AdmissionWebhooks(scheme, hooks, holds) {
		extensions.Register(path, h)
	}
	return nil
}

// addProbes adds the liveness and readiness checks, and the announcer that tells Cluster API the
// hooks are served.
func (o *controllerOptions) addProbes(mgr manager.Manager) error {
	if err := mgr.AddHealthzCheck("ping", healthz.Ping); err != nil {
		return fmt.Errorf("the liveness check: %w", err)
	}
	// The manager runs its webhook server, here the Runtime Extension server, only once something
	// has asked for it.
	serving := mgr.GetWebhookServer().StartedChecker()
	if err := mgr.AddReadyzCheck("extensions", serving); err != nil {
		return fmt.Errorf("the readiness check: %w", err)
	}
	announcer := &provisioner.Announcer{
		Client:          mgr.GetClient(),
		ExtensionConfig: o.extensionConfig,
		Serving:         func() error { return serving(nil) },
		Version:         os.Getenv("POD_NAME"),
	}
	if err := mgr.Add(announcer); err != nil {
		return fmt.Errorf("the announcer: %w", err)
	}
	return nil
}
