{{/*
Every ClusterClass shares the Proxmox VE side: the same variables, the same infrastructure templates and
the patches that fill them in. Cluster API's own templating uses the same braces as Helm's, so its
expressions are written here as Helm string literals.
*/}}

{{/*
Templates referenced by a ClusterClass are never edited in place (capmox refuses changes to a
ProxmoxMachineTemplate), so each name carries a hash of its spec and a changed spec is a new object.
Call with (dict "name" <base name> "spec" <rendered spec>).
*/}}
{{- define "kubehenge.hashedName" -}}
{{- printf "%s-%s" .name (.spec | sha256sum | trunc 8) -}}
{{- end -}}

{{- define "kubehenge.proxmoxClusterSpec" -}}
template:
  spec:
    # Placeholders: patches replace every value from the Cluster's variables.
    controlPlaneEndpoint:
      host: 192.0.2.1
      port: 6443
    ipv4Config:
      addresses:
        - 192.0.2.2-192.0.2.3
      prefix: 24
      gateway: 192.0.2.254
    dnsServers:
      - 192.0.2.253
    # capmox otherwise subtracts the configured memory of every guest, stopped ones too, from a
    # node's total, and places no VM on an overcommitted host. Proxmox VE refuses a start only for
    # memory really in use, which the Placer checks.
    schedulerHints:
      memoryAdjustment: 0
{{- end -}}

{{/*
Call with "tags", the tags of the template line to select, which stand in until the controller's
patch names the build each machine is cloned from (the cluster's kubehenge.dev/node-image), and
"serviceJoins" for distributions whose node joins through a systemd service that keeps retrying
(k3s, RKE2). Their cloud-init stops at the installer's first start of that service, so a join that
waits out a short outage of the control plane (another server restarting during a rolling upgrade)
leaves cloud-init in error although the service joins on its next try; capmox would fail such a
machine for good, and a control plane of one or two could then neither finish rolling nor
remediate it without losing etcd quorum. For those, capmox waits for the guest agent only, and a
node that never joins is replaced by the health check's startup timeout.
*/}}
{{- define "kubehenge.proxmoxMachineSpec" -}}
template:
  spec:
    full: true
    {{- with .bootstrapStorage }}
    cloudInitStorage: {{ . | quote }}
    {{- end }}
    templateSelector:
      matchTags: {{ toJson .tags }}
      matchPolicy: uniqueSubset
    {{- if .serviceJoins }}
    checks:
      skipCloudInitStatus: true
    {{- end }}
    numSockets: 1
    numCores: 2
    memoryMiB: 4096
    disks:
      bootVolume:
        disk: scsi0
        sizeGb: 30
    network:
      networkDevices:
        - name: net0
          model: virtio
          bridge: vmbr0
{{- end -}}

{{- define "kubehenge.machineSchema" -}}
type: object
default:
  cores: {{ .cores }}
  memoryMiB: {{ .memoryMiB }}
  diskGiB: {{ .diskGiB }}
properties:
  cores:
    type: integer
    minimum: {{ .minCores }}
    maximum: 512
    default: {{ .cores }}
  memoryMiB:
    type: integer
    minimum: {{ .minMemoryMiB }}
    maximum: 4194304
    multipleOf: 8
    default: {{ .memoryMiB }}
  diskGiB:
    type: integer
    description: Size of the boot disk. A disk only grows, so it is never below the template's.
    minimum: {{ .minDiskGiB }}
    maximum: 131072
    default: {{ .diskGiB }}
{{- end -}}

{{/*
Call with (dict "controlPlaneDiskGiB" <n> "workerDiskGiB" <n> "minDiskGiB" <n> "workerMinCores" <n> "workerMinMemoryMiB" <n> "clusters" .Values.clusters "sysAudit" <whether clusters may hold Sys.Audit on />), and "controlPlaneMemoryMiB" <n> where a control plane's default memory is above its minimum.
A control plane's minimum is the first row of the k3s and RKE2 server sizing guides, 2 vCPUs and
4 GiB; kubeadm, which documents no sizes past its 2 GiB to start, follows RKE2's, whose servers run
the same components. On less, an add-on's install crowds out the API server and etcd. A worker's is
never below its distribution's documented minimum for a node. A control plane's default holds the
node's own memory with every CNI the class offers, so that a cluster of the defaults is admitted.
*/}}
{{- define "kubehenge.proxmoxVariables" -}}
- name: controlPlaneEndpoint
  required: true
  schema:
    openAPIV3Schema:
      type: string
      description: >-
        Virtual IP address of the Kubernetes API, of the cluster's first address family. It moves
        between the control-plane nodes, so it is an unused address on the nodes' network and
        outside the node addresses.
      x-kubernetes-validations:
        - rule: isIP(self)
          message: The control-plane endpoint is an IPv4 or IPv6 address.
- name: network
  required: true
  schema:
    openAPIV3Schema:
      type: object
      required: [bridge, dnsServers]
      {{- /* ipFamilies has a default, which Cluster API sets before it validates; the rules read a
      missing one as that default, IPv4 alone. */}}
      x-kubernetes-validations:
        - rule: "!(has(self.ipFamilies) ? 'IPv4' in self.ipFamilies : true) || (has(self.addresses) && has(self.prefix) && has(self.gateway))"
          message: IPv4 needs addresses, prefix and gateway.
        - rule: "(has(self.ipFamilies) ? 'IPv4' in self.ipFamilies : true) || !(has(self.addresses) || has(self.prefix) || has(self.gateway))"
          message: addresses, prefix and gateway are IPv4 settings. Add IPv4 to ipFamilies or remove them.
        - rule: "!(has(self.ipFamilies) && 'IPv6' in self.ipFamilies) || has(self.ipv6)"
          message: IPv6 needs ipv6 with addresses, prefix and gateway.
        - rule: "(has(self.ipFamilies) && 'IPv6' in self.ipFamilies) || !has(self.ipv6)"
          message: ipv6 holds IPv6 settings. Add IPv6 to ipFamilies or remove it.
        {{- /* On the object, as Cluster API refuses oldSelf in a rule on the array itself. */}}
        - rule: "(has(self.ipFamilies) ? self.ipFamilies : ['IPv4']) == (has(oldSelf.ipFamilies) ? oldSelf.ipFamilies : ['IPv4'])"
          message: The address families are chosen when the cluster is created.
      properties:
        ipFamilies:
          type: array
          minItems: 1
          maxItems: 2
          default: [IPv4]
          description: >-
            The address families of the nodes, pods and services, the first one primary: [IPv4],
            [IPv6], or both for dual-stack. Fixed once the cluster exists.
          items:
            type: string
            enum: [IPv4, IPv6]
            maxLength: 4
          x-kubernetes-validations:
            - rule: self.size() < 2 || self[0] != self[1]
              message: Each address family once.
        bridge:
          type: string
          minLength: 1
          description: Proxmox VE bridge the nodes connect to.
          {{- with .clusters.bridges }}
          enum: {{ toJson . }}
          {{- end }}
        vlan:
          type: integer
          minimum: 1
          maximum: 4094
        mtu:
          type: integer
          minimum: 1280
          maximum: 65520
          description: >-
            MTU of the nodes' network interface, for a network that carries less than 1500 (VXLAN
            underlays) or more (jumbo frames). It sets the Proxmox VE interface and the node's own,
            and the CNI follows it. Unset, the interface keeps Proxmox VE's default of 1500.
        queues:
          type: integer
          minimum: 1
          maximum: 64
          description: Queues of the Proxmox VE network interface, one per vCPU at most. Unset, it has one.
        addresses:
          type: array
          minItems: 1
          description: IPv4 addresses the nodes take theirs from, as ranges (10.0.0.10-10.0.0.20), networks in CIDR notation or single addresses.
          items:
            type: string
            minLength: 1
        prefix:
          type: integer
          minimum: 1
          maximum: 32
          description: Prefix length of the nodes' IPv4 network.
        gateway:
          type: string
          format: ipv4
          description: IPv4 gateway of the nodes' network.
        ipv6:
          type: object
          required: [addresses, prefix, gateway]
          description: The nodes' IPv6 network, for a cluster whose ipFamilies hold IPv6.
          properties:
            addresses:
              type: array
              minItems: 1
              description: IPv6 addresses the nodes take theirs from, as ranges (2001:db8::10-2001:db8::20), networks in CIDR notation or single addresses.
              items:
                type: string
                minLength: 1
            prefix:
              type: integer
              minimum: 1
              maximum: 128
              description: Prefix length of the nodes' IPv6 network, usually 64.
            gateway:
              type: string
              format: ipv6
              description: IPv6 gateway of the nodes' network.
        dnsServers:
          type: array
          minItems: 1
          maxItems: 6
          description: >-
            DNS servers of the nodes, as addresses of the cluster's families. A dual-stack cluster
            names at least one of each.
          items:
            type: string
            minLength: 1
            {{- /* The longest written IPv6 address. Without bounds, the API server's cost estimate
            of the rule below exceeds its budget and Cluster API refuses the class. */}}
            maxLength: 45
            x-kubernetes-validations:
              - rule: isIP(self)
                message: A DNS server is an IPv4 or IPv6 address.
        searchDomains:
          type: array
          # glibc's resolver reads six.
          maxItems: 6
          description: >-
            Domains the nodes and the pods append to a name without dots, so that "git" finds
            git.example.com.
          items:
            type: string
            maxLength: 253
            pattern: '^([A-Za-z0-9]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?\.)*[A-Za-z0-9]([-A-Za-z0-9]{0,61}[A-Za-z0-9])?$'
        ntp:
          type: array
          maxItems: 8
          description: >-
            NTP servers the nodes keep their clocks with, as host names or IP addresses, on UDP 123.
            Unset, the nodes use their image's own public servers (Talos's time.cloudflare.com).
          items:
            type: string
            minLength: 1
            maxLength: 253
- name: storage
  required: true
  schema:
    openAPIV3Schema:
      type: string
      minLength: 1
      description: Proxmox VE storage for the nodes' disks and the cluster's persistent volumes.
      {{- with .clusters.storages }}
      enum: {{ toJson . }}
      {{- end }}
- name: storageClasses
  required: false
  schema:
    openAPIV3Schema:
      type: array
      maxItems: 16
      description: StorageClasses beside the default one, each on a Proxmox VE storage. Kubehenge keeps them in the cluster.
      items:
        type: object
        required: [name, storage]
        properties:
          name:
            type: string
            minLength: 1
            maxLength: 253
          storage:
            type: string
            minLength: 1
            {{- with .clusters.storages }}
            enum: {{ toJson . }}
            {{- end }}
- name: vmIDRange
  required: false
  schema:
    openAPIV3Schema:
      type: object
      required: [start, end]
      description: The VM IDs the cluster's VMs take, both ends included. A new cluster that sets none takes the site's, else Proxmox VE's next free ID.
      properties:
        start:
          type: integer
          minimum: 100
          maximum: 999999999
        end:
          type: integer
          minimum: 100
          maximum: 999999999
      x-kubernetes-validations:
        - rule: self.start <= self.end
          message: The range starts above its end.
- name: nodeNamePrefix
  required: false
  schema:
    openAPIV3Schema:
      type: string
      default: ""
      maxLength: 40
      pattern: '^([a-z]([-a-z0-9]*[a-z0-9])?)?$'
      description: >-
        What the names of the cluster's VMs and nodes start with in place of the cluster's name, such
        as kubehenge-dev for kubehenge-dev-cp-x7k2p. Empty takes the cluster's name. A change replaces
        every node.
- name: allowedNodes
  required: false
  schema:
    openAPIV3Schema:
      type: array
      description: Proxmox VE nodes the cluster's VMs may run on; every node when unset. New VMs go to those of them that are online.
      items:
        type: string
        minLength: 1
- name: hostOutageGraceMinutes
  required: false
  schema:
    openAPIV3Schema:
      type: integer
      default: 30
      minimum: 0
      maximum: 10080
      description: >-
        Minutes a machine whose Proxmox VE node is offline or in maintenance, or whose storage is
        unavailable, is kept from replacement. After that it is replaced. 0 waits for the host for
        as long as it is away.
      x-kubernetes-validations:
        - rule: self == 0 || self >= 5
          message: The grace is 0, for no ceiling, or at least 5 minutes.
- name: proxmoxHA
  required: false
  schema:
    openAPIV3Schema:
      type: boolean
      default: true
      description: >-
        Whether Proxmox VE HA keeps the control-plane VMs on separate nodes and restarts them on
        another node when theirs fails. It takes effect where Kubehenge's administrator has enabled
        Proxmox VE HA and the cluster's disks are on shared storage.
- name: csi
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: The Proxmox VE CSI plugin, which every cluster runs for its persistent volumes.
      properties:
        datastoreAllocate:
          type: boolean
          description: Has no effect, since every cluster runs the newest CSI plugin.
        volumeSnapshots:
          type: boolean
          default: false
          description: >-
            Take VolumeSnapshots of the cluster's persistent volumes, restore them and clone
            volumes. A proxy beside the plugin makes each copy with the cluster's own Proxmox VE
            token, as an unused disk of one of the cluster's holder VMs, and only of the cluster's
            own volumes. Only on storage local to each node (ZFS, LVM, LVM-thin, directory or
            btrfs), and a copy stays on its volume's node. Off, the snapshot components go and
            no more copies are made.
- name: ccm
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: The Proxmox VE cloud controller manager, which every cluster runs for its nodes.
      {{- /* A default at the top as well, since CAPI adds a missing variable only from one there. */}}
      {{- if .sysAudit }}
      default:
        haGroups: true
      {{- end }}
      properties:
        haGroups:
          type: boolean
          default: {{ .sysAudit }}
          description: >-
            Give the cluster's Proxmox VE token Sys.Audit on /, unpropagated, so that the cloud
            controller manager labels each node group.topology.proxmox.sinextra.dev/<group> for
            each Proxmox VE HA group, or node-affinity HA rule, its Proxmox VE node is in. The
            token may then also read the rest of the Proxmox VE cluster's own configuration
            (firewall, backup jobs, HA, corosync), but nothing of its guests, storages or nodes.
            On by default where Kubehenge's administrator lets clusters hold it, and only there.
- name: controlPlaneMachine
  required: false
  schema:
    openAPIV3Schema:
      {{- include "kubehenge.machineSchema" (dict "cores" 2 "minCores" 2 "memoryMiB" (.controlPlaneMemoryMiB | default 4096) "minMemoryMiB" 4096 "diskGiB" .controlPlaneDiskGiB "minDiskGiB" .minDiskGiB) | nindent 6 }}
- name: workerMachine
  required: false
  schema:
    openAPIV3Schema:
      {{- include "kubehenge.machineSchema" (dict "cores" 2 "minCores" .workerMinCores "memoryMiB" 6144 "minMemoryMiB" .workerMinMemoryMiB "diskGiB" .workerDiskGiB "minDiskGiB" .minDiskGiB) | nindent 6 }}
{{- end -}}

{{/*
The memory, in MiB, each add-on's pods use in a cluster, the same for every distribution: the
end-to-end tests' working sets once every add-on has started, with room to grow. Monitoring is
Prometheus, Alertmanager, Grafana, node-exporter and the metrics proxies, at 1.5 GiB as Prometheus
grows while it fills its first two-hour block; Rancher's own pod peaks at about 1.6 GiB as it
first starts, and with a cluster registered Rancher, Fleet and their controllers hold about 1.2 GiB.
Istio uses about 100 MiB, but istiod, the ztunnel and the CNI agent beside them ask for 484 MiB,
which the node they share has to have. The clustermesh-apiserver uses about 50 MiB. The load balancer is MetalLB's
controller and a node's speaker, or kube-vip and its cloud provider. In BGP mode frr-k8s adds the
requests of its controller, frr and exporters, and of the status cleaner (176 MiB). Logs are Loki, which asks for
256 MiB, the Alloy that reads the events and a node's Alloy. Backups are Velero's server and a
node's agent, which grow while a backup reads a volume. Argo CD is its application, ApplicationSet
and repository controllers, its server and Redis; Flux is the operator and Flux's four controllers.
Kyverno's four controllers, the admission controller twice, hold about 520 MiB. Scanning is the
operator, its Trivy server and one scan job.
*/}}
{{- define "kubehenge.addonMemory" -}}
kubehenge.dev/addon-memory: '{"headlamp":64,"monitoring":1536,"logs":512,"backups":384,"kyverno":640,"istio":488,"clusterMesh":128,"loadBalancer":128,"loadBalancerBGP":176,"certManager":192,"rancher":2048,"rancherAgent":512,"argocd":512,"flux":384,"scanning":1024}'
{{- end -}}

{{/*
The memory, in MiB, each add-on's pods request in a cluster, the same for every distribution: what
its charts ask for at their pinned versions with the values Kubehenge gives them, counting the pods
that run once and one node's share of those on every node, as the CPU figures count. The scheduler
places a pod only on a node with that much memory not yet requested, however little its pods use.
Headlamp asks for 64 MiB. Monitoring is Prometheus's 256 MiB, its operator's 64 MiB, Grafana's
128 MiB with two sidecars at 32 MiB, Prometheus's and Alertmanager's reloaders at 16 MiB,
Alertmanager's 32 MiB, kube-state-metrics' 64 MiB, a node's node-exporter at 32 MiB with its 16 MiB
proxy, and four metrics proxies at 16 MiB, a node's and a control plane's three. Logs are Loki's
256 MiB with its 16 MiB proxy, the events' Alloy at 64 MiB and a node's at 128 MiB. Backups are
Velero's 128 MiB and a node's agent at 64 MiB. Kyverno's admission controller asks for 128 MiB
twice and its other three controllers for 64 MiB each. Istio is istiod's 256 MiB, a node's ztunnel
at 128 MiB and its CNI agent at the chart's 100 MiB. Cluster Mesh is the clustermesh-apiserver's
three containers, 128 MiB together. The load balancer is MetalLB's controller and a node's speaker
at 64 MiB each, more than kube-vip's. cert-manager is its controller and CA injector at 64 MiB and
its webhook at 32 MiB. Rancher is Rancher's 128 MiB, its webhook's 64 MiB, Turtles' controller at
the chart's 128 MiB and Fleet's five containers at 64 MiB each. Rancher's agent is the cluster
agent, Fleet's agent and the webhook at 64 MiB each. Argo CD is its application controller's
128 MiB, its server, repository server and ApplicationSet controller at 64 MiB each and Redis at
32 MiB. Flux is its operator and its four controllers at 64 MiB each. In BGP mode frr-k8s adds its
controller, frr and exporters, and the status cleaner, 176 MiB together. Scanning is its
operator's 128 MiB, Trivy's server at 256 MiB and one scan job at 256 MiB.
*/}}
{{- define "kubehenge.addonMemoryRequests" -}}
kubehenge.dev/addon-memory-requests: '{"headlamp":64,"monitoring":752,"logs":464,"backups":192,"kyverno":448,"istio":484,"clusterMesh":128,"loadBalancer":128,"loadBalancerBGP":176,"certManager":160,"rancher":640,"rancherAgent":192,"argocd":352,"flux":320,"scanning":640}'
{{- end -}}

{{/*
The memory, in MiB, the pods requested once per cluster by a CNI that Kubehenge installs (kubeadm,
Talos and k3s). They tolerate the control-plane taint, yet the scheduler may put them all on one
worker. Cilium runs its one operator at 64. Calico runs the Tigera operator, Typha and its
controllers at 64 each, and its two webhooks at 32 each.
*/}}
{{- define "kubehenge.cniMemoryRequests" -}}
kubehenge.dev/cni-memory-requests: '{"cilium":64,"calico":256}'
{{- end -}}

{{/*
The memory, in MiB, each add-on adds to what each control plane uses itself, where the API server
runs as a pod of its own (kubeadm and RKE2; k3s has figures of its own): what the end-to-end tests
saw the highest working set of a control plane so far grow by as the add-on was switched on, the
more of kubeadm's and RKE2's, with a quarter on top as the node figures have, in steps of 8. RKE2's
working set dipped where the node reclaimed its caches, so it takes kubeadm's figures where those are
higher. It is mostly the API server holding the add-on's resource types and objects, and the
add-on's pods on the control planes. Flux's stayed within what the working set varies by. Rancher's
own cluster used 409 MiB more than an idle k3s control plane, and a cluster registered with it no
more than that, so Rancher's agent counts nothing here. A real RKE2 install with Istio, Kyverno and
its policies, monitoring, logs, Headlamp and kube-vip held its control planes at 3.6 to 3.7 GiB of a
bare 4 GiB, a working set the machine capped. Monitoring, logs, Kyverno, Istio, Headlamp and the load
balancer's kube-vip are raised to what that shows at least, with a quarter on top.
*/}}
{{- define "kubehenge.addonControlPlaneMemory" -}}
kubehenge.dev/addon-control-plane-memory: '{"headlamp":24,"monitoring":480,"logs":192,"backups":184,"kyverno":880,"istio":520,"loadBalancer":96,"certManager":48,"rancher":512,"argocd":432}'
{{- end -}}

{{/*
The CPU, in millicores, each add-on's pods request in a cluster, the same for every distribution:
what its charts ask for at their pinned versions with the values Kubehenge gives them, counting the
pods that run once and one node's share of those on every node. The scheduler places a pod only on
a node with that much CPU not yet requested, however idle the node is. Kyverno's controllers ask
for 100m each, the admission controller twice. Istio is istiod's 100m, and a node's CNI agent's 100m and ztunnel's 200m. Logs
are Loki's 55m with its proxy, and 10m for each Alloy; backups are Velero's server's 50m and a
node's agent's 20m. Monitoring is Prometheus's 100m and its operator's 50m, Grafana's 50m with its
two sidecars, Prometheus's and Alertmanager's reloaders, Alertmanager, kube-state-metrics, and a
node's node-exporter and its proxy at 10m each, and its metrics proxies at 5m each, a node's and a
control plane's three. The load balancer is kube-vip's cloud provider at 50m and a node's kube-vip
at 10m, more than MetalLB's controller and a node's speaker at 10m each. In BGP mode, MetalLB's
frr-k8s adds 45m: a node's controller, frr and reloader at 10m, 10m and 5m, its two exporters at 5m
each, and the status cleaner at 10m (pkg/provisioner's frrK8sRequests, which the pinned chart leaves
without any). Flux is its operator and
four controllers at 10m each, Headlamp 10m. cert-manager is its controller, webhook and CA injector
at 10m each; Argo CD its application controller's 50m and its server, repository server,
ApplicationSet controller and Redis at 10m each; the clustermesh-apiserver its three containers at
10m each. Rancher is a node's Rancher at 50m, its webhook, Turtles' controller and Fleet's five
containers at 10m each; Rancher's agent a node's cluster agent, Fleet's agent and the webhook at
10m each. Scanning is its operator's 10m, Trivy's server's 100m and one scan job's 100m. The
Cluster API controller Turtles runs and the system upgrade controller ask for none.
*/}}
{{- define "kubehenge.addonCPU" -}}
kubehenge.dev/addon-cpu: '{"headlamp":10,"monitoring":300,"logs":75,"backups":70,"kyverno":500,"istio":400,"clusterMesh":30,"loadBalancer":60,"loadBalancerBGP":45,"certManager":30,"rancher":120,"rancherAgent":30,"argocd":90,"flux":50,"scanning":210}'
{{- end -}}

{{/*
The S3 stores an administrator set for backups, which a cluster's backups variable names one of:
the interface offers them and the controller reads them here. The site's default time zone and
whether it has a site CA ride along, for the interface to show.
*/}}
{{- define "kubehenge.backupTargets" -}}
{{- $targets := list -}}
{{- range .Values.backupTargets -}}
{{- $target := deepCopy . -}}
{{- if and .endpoint $.Values.siteCA (not .caCertificate) -}}
{{- $_ := set $target "caCertificate" $.Values.siteCA -}}
{{- end -}}
{{- $targets = append $targets $target -}}
{{- end -}}
kubehenge.dev/backup-targets: {{ $targets | toJson | quote }}
{{- if .Values.timeZone }}
kubehenge.dev/time-zone: {{ .Values.timeZone | quote }}
{{- end }}
{{- if .Values.siteCA }}
kubehenge.dev/site-ca: "set"
{{- end }}
{{- if .Values.vmIDRange }}
kubehenge.dev/vm-id-range: {{ include "kubehenge.vmIDRange" . | quote }}
{{- end }}
{{- end -}}

{{/*
The site's VM ID range as start-end. Helm reads the numbers of a values file as floats, so they go
through int, or 1000000 prints as 1e+06.
*/}}
{{- define "kubehenge.vmIDRange" -}}
{{- $r := .Values.vmIDRange -}}
{{- if gt (int64 $r.start) (int64 $r.end) -}}
{{- fail (printf "vmIDRange starts at %d, above its end %d" (int64 $r.start) (int64 $r.end)) -}}
{{- end -}}
{{- printf "%d-%d" (int64 $r.start) (int64 $r.end) -}}
{{- end -}}

{{/*
Whether the controller restores etcd through the VMs' guest agents, which the interface offers
then; otherwise it shows the steps to restore by hand.
*/}}
{{- define "kubehenge.etcdRestore" -}}
kubehenge.dev/etcd-restore-automatic: {{ .Values.proxmox.etcdRestore | toString | quote }}
{{- end -}}

{{/*
Add-ons Kubehenge's controller installs into a cluster, the same for every distribution.
*/}}
{{- define "kubehenge.addonVariables" -}}
- name: headlamp
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Headlamp, a web interface for the cluster. Users sign in with their own token or through
        OIDC, and Headlamp itself has no rights in the cluster, unless access is view. Reached
        through Kubehenge's interface, or at hostname when one is set.
      properties:
        enabled:
          type: boolean
          default: false
        access:
          type: string
          enum: [token, view]
          default: token
          description: >-
            token: everyone signs in with their own token or through OIDC. view: Headlamp's own
            service account is bound to the view ClusterRole and Headlamp uses it for everyone,
            so whoever reaches Headlamp sees the cluster read-only without signing in (no
            Secrets), and a token given to it is not used.
        hostname:
          type: string
          format: hostname
          description: Also serve Headlamp at this name through the cluster's ingress controller.
        tlsSecret:
          type: string
          minLength: 1
          description: >-
            Secret in the headlamp namespace holding the certificate for hostname. When unset, the
            certificates add-on's while it is on, else the ingress controller's own default.
- name: monitoring
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Prometheus, Alertmanager and Grafana with the kube-prometheus-stack dashboards and alerts,
        scraping every node and control-plane component over verified, authenticated TLS. Installs
        cert-manager too. Grafana's admin password is in the kube-prometheus-stack-grafana Secret
        in the monitoring namespace.
      properties:
        enabled:
          type: boolean
          default: false
        hostname:
          type: string
          format: hostname
          description: Serve Grafana at this name through the cluster's ingress controller.
        tlsSecret:
          type: string
          minLength: 1
          description: >-
            Secret in the monitoring namespace holding the certificate for hostname. When unset, the
            certificates add-on's while it is on, else the ingress controller's own default.
        alertReceivers:
          type: array
          maxItems: 4
          description: >-
            Where Alertmanager sends what fires, each type once. Every receiver gets every alert but
            the Watchdog's. The secret of each is a credential stored for the cluster, never a value
            here: alerts-email (the password), alerts-webhook (the URL, and a bearer token if the
            endpoint wants one), alerts-slack and alerts-teams (the webhook URL). A receiver whose
            credential is not stored waits and sends nothing.
          x-kubernetes-validations:
            - rule: "self.all(a, self.filter(b, b.type == a.type).size() == 1)"
              message: Each receiver type can be given once.
          items:
            type: object
            required: [type]
            properties:
              type:
                type: string
                enum: [email, webhook, slack, teams]
                description: >-
                  email, webhook, slack (Slack and the services that take its webhook format) or
                  teams (Microsoft Teams and the services that take its Workflows webhook).
              smarthost:
                type: string
                pattern: "^[^\\s:]+:[0-9]{1,5}$"
                description: The mail server to send through, as host:port. Email only.
              from:
                type: string
                minLength: 3
                maxLength: 254
                description: The sender's address. Email only.
              to:
                type: array
                minItems: 1
                maxItems: 20
                description: The addresses that get the mail. Email only.
                items:
                  type: string
                  minLength: 3
                  maxLength: 254
              username:
                type: string
                minLength: 1
                maxLength: 254
                description: >-
                  The user the mail server signs in. Its password is the alerts-email credential.
                  Without one the server takes the mail without signing in. Email only.
              requireTLS:
                type: boolean
                description: Refuse a mail server that cannot start TLS. On unless set. Email only.
              channel:
                type: string
                minLength: 1
                maxLength: 80
                description: The channel to post to, where the webhook's own is not wanted. Slack only.
            x-kubernetes-validations:
              - rule: "self.type != 'email' || (has(self.smarthost) && has(self.from) && has(self.to))"
                message: An email receiver needs smarthost, from and to.
              - rule: "self.type == 'email' || !(has(self.smarthost) || has(self.from) || has(self.to) || has(self.username) || has(self.requireTLS))"
                message: Only an email receiver takes smarthost, from, to, username and requireTLS.
              - rule: "self.type == 'slack' || !has(self.channel)"
                message: Only a Slack receiver takes a channel.
        remoteWrite:
          type: object
          required: [url]
          description: >-
            Another store Prometheus sends every sample to (Prometheus remote write: Mimir, Thanos,
            VictoriaMetrics, Grafana Cloud and the like). With auth basic or bearer, the secret is the
            remote-write credential stored for the cluster.
          properties:
            url:
              type: string
              maxLength: 2048
              pattern: "^https?://[^/@\\s]+(/\\S*)?$"
              description: The store's write address, without a user name or password.
            auth:
              type: string
              enum: [none, basic, bearer]
              default: none
              description: basic sends username and the credential as the password. bearer sends the credential as a token.
            username:
              type: string
              minLength: 1
              maxLength: 254
              description: The user name for basic authentication.
          x-kubernetes-validations:
            - rule: "self.auth != 'basic' || has(self.username)"
              message: Basic authentication needs a username.
            - rule: "self.auth == 'basic' || !has(self.username)"
              message: Only basic authentication takes a username.
        externalAlertmanagers:
          type: object
          required: [urls]
          description: >-
            Alertmanagers besides the cluster's own that Prometheus sends its alerts to. With auth
            basic or bearer, the secret is the external-alertmanager credential stored for the cluster.
          properties:
            urls:
              type: array
              minItems: 1
              maxItems: 8
              description: The Alertmanagers' addresses, without a user name or password.
              items:
                type: string
                maxLength: 2048
                pattern: "^https?://[^/@\\s]+(/\\S*)?$"
            auth:
              type: string
              enum: [none, basic, bearer]
              default: none
              description: basic sends username and the credential as the password. bearer sends the credential as a token.
            username:
              type: string
              minLength: 1
              maxLength: 254
              description: The user name for basic authentication.
          x-kubernetes-validations:
            - rule: "self.auth != 'basic' || has(self.username)"
              message: Basic authentication needs a username.
            - rule: "self.auth == 'basic' || !has(self.username)"
              message: Only basic authentication takes a username.
- name: scanning
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        The Trivy operator, which scans the cluster's images for known vulnerabilities, one at a
        time and at a priority below every other pod. It reports the critical and high ones that
        have a fix. Where a services cluster shares its scanner, the cluster uses that one.
      properties:
        enabled:
          type: boolean
          default: false
- name: logs
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Loki, keeping the cluster's logs and its events on a volume of their own, read in
        monitoring's Grafana, which they need, and Grafana Alloy collecting them. Only Alloy may
        push to Loki and only Grafana read it, each by its client certificate, besides users
        whose RBAC allows them the Loki paths. Switched off, the volume stays.
      properties:
        enabled:
          type: boolean
          default: false
        collector:
          type: string
          enum: [node, api]
          default: node
          description: >-
            node runs Alloy on every node, reading the files the kubelet writes, the node's journal
            and on the control planes the API server's audit log, so it catches pods gone again
            within seconds; it reads host paths as root without capabilities, from the privileged
            logging-node namespace. api runs one Alloy without anything of the host, reading the
            pods' logs through the Kubernetes API: lighter, but without journals or audit log, and
            it can miss pods that live only seconds.
        retentionDays:
          type: integer
          minimum: 1
          maximum: 366
          default: 7
          description: Days Loki keeps each line.
        sizeGiB:
          type: integer
          minimum: 1
          maximum: 1024
          default: 10
          description: >-
            Loki's volume, in GiB, which has to hold the retention's worth of logs: Loki takes no
            lines while it is full. It only grows.
          x-kubernetes-validations:
            - rule: self >= oldSelf
              message: Loki's volume only grows.
        outputs:
          type: array
          maxItems: 4
          description: >-
            Destinations every log also goes to, beside Loki, which stays on with logs. Each
            output is a syslog collector, an OTLP/HTTP receiver or another Loki, and takes all
            streams or some. Its user name and password or token are a credential stored for the
            cluster under the purpose log-<name>, never a value here.
          items:
            type: object
            required: [name, kind, endpoint]
            properties:
              name:
                type: string
                minLength: 1
                maxLength: 20
                pattern: '^[a-z0-9]([-a-z0-9]*[a-z0-9])?$'
                description: Labels the output and its credential, log-<name>.
              kind:
                type: string
                enum: [syslog, otlp, loki]
              endpoint:
                type: string
                minLength: 1
                maxLength: 2048
                description: >-
                  syslog: tcp://, tls:// or udp:// with host and port. otlp: the receiver's
                  http(s) base URL. loki: the whole push URL. No user, query or fragment.
              caBundle:
                type: string
                maxLength: 16384
                description: PEM certificates that sign the endpoint's certificate, for a private CA.
              streams:
                type: array
                maxItems: 4
                description: Some of the logs to send. None sends all.
                items:
                  type: string
                  enum: [containers, events, nodes, audit]
              auth:
                type: string
                enum: [none, basic, bearer]
                default: none
                description: >-
                  basic reads username and password, bearer a token, from the stored credential.
                  Not for syslog.
- name: backups
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Velero backing up the cluster's resources and volumes on a schedule to one of the S3
        targets an administrator set, under a prefix of the cluster's own, and restoring them. What
        it stores is encrypted with keys of the cluster's own, which Kubehenge keeps beside the
        Cluster in the <cluster>-backup-keys Secret: the objects by the store (SSE-C), the volumes'
        data by Kopia. kube-system, which holds the cluster's Proxmox VE token, and the add-ons'
        namespaces are left out. Velero reads every volume as root from the privileged velero
        namespace. Switched off, Velero goes and the backups stay in the target.
      properties:
        enabled:
          type: boolean
          default: false
        target:
          type: string
          minLength: 1
          maxLength: 63
          description: The administrator's target to back up to, by name.
        secondTarget:
          type: string
          minLength: 1
          maxLength: 63
          description: >-
            Another of the administrator's targets, by name, which gets a schedule and a copy of
            its own. Its access key is the cluster's backup-second credential, or with
            sharedCredential the target's.
        schedule:
          type: string
          minLength: 1
          maxLength: 128
          default: "0 2 * * *"
          description: When to back up, as a cron expression of five fields or a descriptor such as @weekly.
        timeZone:
          type: string
          description: IANA time zone the schedule is read in, such as Europe/Berlin. Without one, the site time zone, else UTC.
        retentionDays:
          type: integer
          minimum: 1
          maximum: 3650
          default: 7
          description: Days each backup is kept before Velero deletes it from the target.
        volumes:
          type: string
          enum: [all, annotated]
          default: all
          description: >-
            all backs up every volume of every pod but emptyDir ones; annotated only the volumes a
            pod names in its backup.velero.io/backup-volumes annotation.
        existingSecret:
          type: string
          minLength: 1
          maxLength: 253
          description: >-
            Secret in the workload cluster's velero namespace with the store's keys as Velero's
            credentials file, under the key cloud, which never passes through the management
            cluster; unset, the credential typed into the interface for the cluster, or with
            sharedCredential the target's.
        sharedCredential:
          type: boolean
          description: >-
            Put the target's key into the cluster, for Velero and the snapshots the distribution
            uploads itself. Setting it needs the right to get the target's Secret.
        readFrom:
          type: array
          maxItems: 10
          items:
            type: string
            minLength: 1
            maxLength: 63
          description: >-
            Clusters of the same namespace, backing up to the same target, whose backups this one
            may restore. Velero gets a read-only location named cluster-<name> for each, with that
            cluster's SSE-C key, so whoever is cluster-admin here can read what those backups hold.
            The volumes' data comes back only when this cluster's keys were made while it read
            that cluster's backups, as it then shares that cluster's Kopia password.
      x-kubernetes-validations:
        - rule: "!self.enabled || has(self.target)"
          message: Backups need a target.
        - rule: "!has(self.existingSecret) || !has(self.sharedCredential) || !self.sharedCredential"
          message: Use existingSecret or sharedCredential, not both.
- name: etcdSnapshots
  required: false
  schema:
    openAPIV3Schema:
      type: object
      default:
        enabled: true
      description: >-
        Snapshots of the cluster's etcd, which holds every object of the cluster but its volumes'
        data, on a schedule. They go to one of the S3 targets an administrator set, beside the
        cluster's Velero backups in an etcd folder of its own, or without a target to the
        management cluster's backup volume. Kubehenge's controller takes each snapshot through the
        cluster's API server with a client certificate it signs for itself, encrypts it with age to
        a key of the cluster's own in the <cluster>-backup-keys Secret, and stores it, in a target
        with the credential typed into the interface for the cluster, or else the target's; no
        key or credential enters the cluster. Restoring one brings back the cluster's
        objects as they were, for a cluster that lost its etcd quorum or had its objects deleted
        or damaged.
      properties:
        enabled:
          type: boolean
          default: true
        target:
          type: string
          minLength: 1
          maxLength: 63
          description: The administrator's target to store the snapshots in, by name. Without one they go to the management cluster's backup volume.
        schedule:
          type: string
          minLength: 1
          maxLength: 128
          default: "0 */12 * * *"
          description: When to take a snapshot, as a cron expression of five fields or a descriptor such as @daily.
        timeZone:
          type: string
          description: IANA time zone the schedule is read in, such as Europe/Berlin. Without one, the site time zone, else UTC.
        keep:
          type: integer
          minimum: 1
          maximum: 1000
          default: 14
          description: How many snapshots to keep; the oldest beyond are deleted from the target.
        distributionUpload:
          type: boolean
          default: false
          description: >-
            RKE2 and k3s only: have the cluster's servers also take snapshots themselves on the same
            schedule, read in UTC, and upload them to the target's <distribution>-etcd folder of the
            cluster, keeping as many, as etcd holds them and not encrypted by Kubehenge. For it the
            controller puts the target and the cluster's own access key, or with
            backups.sharedCredential the target's, into the Secret kubehenge-etcd-s3 in the cluster's kube-system, where whoever
            may read Secrets there reads the key and with it everything the key reaches in the
            target. Switching it, or changing the schedule or keep while it is on, replaces the
            control-plane machines.
      x-kubernetes-validations:
        - rule: "!has(self.distributionUpload) || !self.distributionUpload || has(self.target)"
          message: The distribution's own upload needs a target, as the servers upload to a bucket.
        - rule: "!has(self.distributionUpload) || !self.distributionUpload || self.enabled"
          message: The distribution's own upload takes the target, schedule and keep of etcd snapshots, which are off.
- name: podSecurity
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        The Pod Security Standard the cluster's pods are held to, by Kubernetes' Pod Security
        Admission, by Kyverno, or by both. The namespaces of the components that need the host
        (kube-system, Calico's, node-exporter's, Alloy's node collectors', Velero's, Istio's node
        agents', MetalLB's, Rancher's and its agents') are exempt from Pod Security Admission in
        every cluster, and from Kyverno where the cluster runs them.
      properties:
        admission:
          type: string
          enum: [privileged, baseline, restricted]
          default: privileged
          description: >-
            The level Pod Security Admission enforces in every namespace that labels none of its
            own, and warns about. privileged allows every pod, baseline refuses privileged and
            host-access pods, restricted also root. Pods short of restricted are audited at every
            level. Changing it replaces the control-plane machines.
        kyverno:
          type: string
          enum: ["off", baseline, restricted]
          default: "off"
          description: >-
            The level Kyverno's Pod Security Standards policies enforce, in every namespace and
            whatever its labels say, with a policy report of what falls short; off leaves Kyverno
            out of the cluster.
- name: namespaceLabels
  required: false
  schema:
    openAPIV3Schema:
      type: object
      maxProperties: 20
      description: >-
        Labels put on the namespaces the add-ons install into, from before the first pod, so that
        the cluster's admission policy admits them. A policy that requires labels on namespaces,
        or sets Pod Security levels by label, reads them. The namespaces are listed in the
        documentation.
      additionalProperties:
        type: string
        maxLength: 63
- name: istio
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Istio in ambient mode: a namespace labelled istio.io/dataplane-mode=ambient has its pods'
        traffic carried over mutual TLS between them, with their workload identities, and no
        sidecars. Switching it off first takes every namespace and pod out of the mesh.
      properties:
        enabled:
          type: boolean
          default: false
- name: servicesHost
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Makes this the services cluster, which other clusters can share. There is at most one, and
        it is chosen when the cluster is created. Its registry keeps own images under local/ and
        caches public ones. Anyone on the network can pull from it, and pushing needs its password.
        Whoever administers it can read every metric and log other clusters send it.
        Its backup store is the backup target "services", which other clusters can back up to.
      required: [registry]
      properties:
        metrics:
          type: boolean
          description: Its Prometheus takes the other clusters' metrics. Needs the monitoring add-on.
        logs:
          type: boolean
          description: Its Loki takes the other clusters' logs. Needs the logs add-on.
        scanning:
          type: boolean
          description: >-
            Runs one Trivy server and vulnerability database that the other clusters scanning their
            images share. Their own scanning goes on without it.
        registry:
          type: object
          required: [enabled]
          properties:
            enabled:
              type: boolean
            sizeGiB:
              type: integer
              minimum: 5
              maximum: 16384
              description: The registry's volume, 50 GiB unless set. It can grow, not shrink.
        gitops:
          type: boolean
          description: >-
            Lets other clusters choose the GitOps engine shared, so that this cluster's Argo CD
            deploys to them. It needs GitOps on here with Argo CD. Its administrators can deploy to
            every cluster that chooses it.
        backups:
          type: object
          required: [enabled]
          properties:
            enabled:
              type: boolean
            sizeGiB:
              type: integer
              minimum: 5
              maximum: 16384
              description: The backup store's volume, 100 GiB unless set. It can grow, not shrink.
        hostname:
          type: string
          maxLength: 253
          pattern: "^([a-z0-9]([-a-z0-9]*[a-z0-9])?[.])*[a-z0-9]([-a-z0-9]*[a-z0-9])?$"
          description: A DNS name for the services cluster's API address. It is hard to change later.
- name: sharedServices
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        What this cluster uses of the services cluster, on top of what it keeps itself. A new cluster
        without it gets what the services cluster offers and its add-ons allow, and a later change
        without it keeps what was set. {} uses nothing. One that is down or full holds nothing up.
      properties:
        registry:
          type: boolean
          description: Pull images through the services cluster's registry.
        metrics:
          type: boolean
          default: false
          description: Send its metrics. Needs the monitoring add-on.
        logs:
          type: boolean
          default: false
          description: Send its logs. Needs the logs add-on.
- name: clusterMesh
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Cilium Cluster Mesh, for a cluster that runs Cilium: its pods reach those of the clusters it
        is linked with, by address and through global services, and Cilium's network policies can
        select them. Two clusters of one namespace are linked while both are on and list each
        other, with pod ranges apart; each then reads the other's pod names, labels and identities.
      properties:
        enabled:
          type: boolean
          default: false
        peers:
          type: array
          maxItems: 254
          description: The clusters of this namespace to link with.
          items:
            type: string
            maxLength: 32
            pattern: "^[a-z]([-a-z0-9]*[a-z0-9])?$"
- name: loadBalancer
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Addresses for the cluster's Services of type LoadBalancer, from a range on the nodes'
        network or, in mode bgp, a routed one. One node at a time answers for each address in
        mode l2, and another takes over when it fails.
        Without it, kubeadm and RKE2 give such Services no address, and k3s's servicelb answers for
        them on every node's own address.
      properties:
        enabled:
          type: boolean
          default: false
        implementation:
          type: string
          enum: [metallb, kube-vip]
          default: metallb
          description: >-
            MetalLB, or kube-vip, which also holds the cluster's API address. Switching replaces the
            one with the other; Services keep their addresses where the new one can, and take new
            ones from the range otherwise.
        mode:
          type: string
          enum: [l2, bgp]
          default: l2
          description: >-
            l2 answers ARP, or NDP for IPv6, for the addresses on the nodes' network, so the switch
            has to accept the nodes' gratuitous ARP and unsolicited neighbour advertisements. bgp announces them to routers instead, for routed ranges and
            switches that drop such ARP, and also announces the control-plane endpoint through
            kube-vip on the control planes. It needs MetalLB, worker nodes and not Talos, and
            the routers have to accept a session from every node.
        bgp:
          type: object
          description: The cluster's autonomous system and the routers every node peers with, for mode bgp.
          properties:
            asn:
              type: integer
              format: int64
              minimum: 1
              maximum: 4294967295
              description: The cluster's own autonomous system number.
            peers:
              type: array
              minItems: 1
              maxItems: 16
              description: >-
                Routers that accept a session from every node: the control planes for the
                control-plane endpoint, the workers for the Services.
              items:
                type: object
                properties:
                  address:
                    type: string
                    description: The router's address.
                    x-kubernetes-validations:
                      - rule: isIP(self)
                        message: A router's address is an IPv4 or IPv6 address.
                  asn:
                    type: integer
                    format: int64
                    minimum: 1
                    maximum: 4294967295
                    description: The router's autonomous system number.
                required: [address, asn]
            authenticated:
              type: boolean
              default: false
              description: >-
                Sign every session with the password in the cluster's bgp credential, which the
                routers have to be set to expect. The password is kept in a Secret, never here.
            routerID:
              type: string
              description: >-
                The BGP router id every node gives the routers, a dotted 32-bit id such as
                10.0.0.1. Each node takes its own IPv4 address when this is unset. Required on
                IPv6-only clusters, whose nodes have none.
              x-kubernetes-validations:
                - rule: "isIP(self) && ip(self).family() == 4 && self != '0.0.0.0'"
                  message: A router id is a dotted 32-bit id other than 0.0.0.0, such as 10.0.0.1.
          required: [asn, peers]
        addresses:
          type: array
          minItems: 1
          description: >-
            Addresses the Services take theirs from, of the cluster's families, as ranges
            (10.0.0.30-10.0.0.40), networks in CIDR notation or single addresses. A Service asking
            for both families needs a range of each. In mode l2 unused addresses on the nodes' network, in
            bgp any routed ones, apart from network.addresses, the control-plane endpoint, the
            gateway, the network's own and broadcast addresses and other clusters' addresses
            there. Services outside a changed range take new addresses from it.
          items:
            type: string
            minLength: 1
      x-kubernetes-validations:
        - rule: "!self.enabled || has(self.addresses)"
          message: A load balancer needs addresses.
        - rule: "self.mode != 'bgp' || has(self.bgp)"
          message: Mode bgp needs the bgp settings.
- name: rancher
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Rancher. One cluster installs it, and Kubehenge registers every other cluster with it unless
        that cluster sets register to false; a cluster leaves Rancher before it is deleted.
      properties:
        install:
          type: boolean
          default: false
          description: >-
            Install Rancher into this cluster. Kubernetes stays within the versions the installed
            Rancher release runs on.
        hostname:
          type: string
          format: hostname
          description: >-
            Name Rancher is reached at, by people and by every registered cluster's agent; it
            resolves to this cluster's ingress controller, such as its control-plane virtual IP.
        register:
          type: boolean
          default: true
          description: Register this cluster with the Rancher Kubehenge installed.
      x-kubernetes-validations:
        - rule: "!self.install || has(self.hostname)"
          message: Rancher needs a hostname.
- name: certificates
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Certificates from cert-manager for the cluster's Ingresses, routes and Gateways. With DNS-01
        or the cluster's CA, a certificate for domain and every name one label beneath it is the one
        Traefik serves wherever no other is asked for, and Traefik's Gateway listens for HTTPS with
        it. An Ingress annotated cert-manager.io/cluster-issuer: kubehenge-ingress, or
        kubernetes.io/tls-acme: "true", gets its own certificate from the same issuer. Installs
        cert-manager too.
      properties:
        enabled:
          type: boolean
          default: false
        issuer:
          type: string
          enum: [acme-dns01, acme-http01, ca, external]
          default: acme-dns01
          description: >-
            Where certificates come from: an ACME server such as Let's Encrypt, proving the names
            through the DNS provider's API (acme-dns01) or over HTTP on port 80 (acme-http01, which
            gives no default certificate), a CA of the cluster's own (ca), whose certificate the
            interface hands out for clients to trust, or an issuer you run in the cluster
            (external), such as Vault's or an existing ClusterIssuer, named by issuerName.
        issuerName:
          type: string
          maxLength: 253
          pattern: "^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$"
          description: >-
            With the issuer external: the issuer in the workload cluster that signs every
            certificate. Kubehenge makes none of its own.
        issuerKind:
          type: string
          maxLength: 63
          pattern: "^[A-Z][A-Za-z0-9]*$"
          description: >-
            With the issuer external: the issuer's kind, ClusterIssuer when unset. An Issuer serves
            one namespace, so it cannot be named here.
        issuerGroup:
          type: string
          maxLength: 253
          pattern: "^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$"
          description: >-
            With the issuer external: the issuer's API group, cert-manager.io when unset, for an
            external issuer's own kind.
        domain:
          type: string
          format: hostname
          maxLength: 253
          description: >-
            The domain of the default certificate, which covers it and *.domain. The cluster's CA
            signs names in it alone, and a new domain makes a new CA.
        acme:
          type: object
          properties:
            email:
              type: string
              format: email
              description: The ACME account's contact, for the certificate authority's notices about the account.
            server:
              type: string
              pattern: "^https://"
              description: The ACME server's directory; Let's Encrypt's when unset.
            staging:
              type: boolean
              default: false
              description: Let's Encrypt's staging directory, whose certificates no browser trusts.
            caBundle:
              type: string
              minLength: 1
              description: >-
                PEM of the CA that signed the ACME server's own certificate, for a server whose
                certificate the system's CAs do not vouch for.
            externalAccountBinding:
              type: object
              required: [keyID]
              description: >-
                For an ACME server that requires an account tied to one its operator made (step-ca
                with a provisioner key, Sectigo, DigiCert, ZeroSSL, Google Trust Services). The
                HMAC key is the cluster's acme-eab credential.
              properties:
                keyID:
                  type: string
                  minLength: 1
                  maxLength: 512
                  description: The key ID the server gave you.
          x-kubernetes-validations:
            - rule: "!has(self.server) || !self.staging"
              message: Staging is Let's Encrypt's own directory; it cannot go with another server.
        dns01:
          type: object
          properties:
            provider:
              type: string
              enum: [cloudflare, route53, digitalocean, azuredns, clouddns, rfc2136, acmedns, akamai]
              description: >-
                The DNS provider whose API sets the challenge's record. Its credential is the one
                stored for the cluster in the interface, unless existingSecret or sharedCredential
                says otherwise: Cloudflare's or DigitalOcean's API token, Route 53's secret access
                key, the Azure service principal's client secret, the Google service account's JSON
                key, the TSIG secret, or the ACME-DNS account's JSON.
            existingSecret:
              type: string
              minLength: 1
              maxLength: 253
              pattern: "^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$"
              description: >-
                A Secret in the workload cluster's cert-manager namespace holding the credential
                under the key token; Akamai's under clientToken, clientSecret and accessToken.
            sharedCredential:
              type: boolean
              default: false
              description: >-
                Take the DNS-01 credential an administrator stored for every cluster rather than
                one of the cluster's own.
            nameservers:
              type: array
              maxItems: 8
              description: >-
                The DNS servers (host:port) cert-manager checks the challenge's record with, for a
                domain whose answers inside the cluster differ from the public ones.
              items:
                type: string
                pattern: "^[^\\s]+:[0-9]{1,5}$"
            route53:
              type: object
              properties:
                region:
                  type: string
                  minLength: 1
                accessKeyID:
                  type: string
                  minLength: 1
                hostedZoneID:
                  type: string
                  minLength: 1
            azureDNS:
              type: object
              properties:
                subscriptionID:
                  type: string
                  minLength: 1
                resourceGroupName:
                  type: string
                  minLength: 1
                tenantID:
                  type: string
                  minLength: 1
                clientID:
                  type: string
                  minLength: 1
                hostedZoneName:
                  type: string
                  minLength: 1
                environment:
                  type: string
                  enum: [AzurePublicCloud, AzureChinaCloud, AzureUSGovernmentCloud]
            cloudDNS:
              type: object
              properties:
                project:
                  type: string
                  minLength: 1
                hostedZoneName:
                  type: string
                  minLength: 1
            rfc2136:
              type: object
              properties:
                nameserver:
                  type: string
                  pattern: "^[^\\s]+:[0-9]{1,5}$"
                  description: The DNS server (host:port) that takes the dynamic update.
                tsigKeyName:
                  type: string
                  minLength: 1
                tsigAlgorithm:
                  type: string
                  enum: [HMACMD5, HMACSHA1, HMACSHA256, HMACSHA512]
                  default: HMACSHA256
            acmeDNS:
              type: object
              properties:
                host:
                  type: string
                  pattern: "^https://"
            akamai:
              type: object
              properties:
                serviceConsumerDomain:
                  type: string
                  minLength: 1
          x-kubernetes-validations:
            - rule: "!has(self.existingSecret) || !self.sharedCredential"
              message: The credential comes from an existing Secret or from the one shared by every cluster, not both.
            - rule: "!has(self.provider) || self.provider != 'akamai' || has(self.existingSecret)"
              message: Akamai's three secrets come only from an existing Secret.
            - rule: "!has(self.provider) || self.provider != 'akamai' || (has(self.akamai) && has(self.akamai.serviceConsumerDomain))"
              message: Akamai needs its service consumer domain.
            - rule: "!has(self.provider) || self.provider != 'route53' || (has(self.route53) && has(self.route53.region) && has(self.route53.accessKeyID))"
              message: Route 53 needs its region and access key ID.
            - rule: "!has(self.provider) || self.provider != 'azuredns' || (has(self.azureDNS) && has(self.azureDNS.subscriptionID) && has(self.azureDNS.resourceGroupName) && has(self.azureDNS.tenantID) && has(self.azureDNS.clientID))"
              message: Azure DNS needs its subscription, resource group, tenant and client IDs.
            - rule: "!has(self.provider) || self.provider != 'clouddns' || (has(self.cloudDNS) && has(self.cloudDNS.project))"
              message: Google Cloud DNS needs its project.
            - rule: "!has(self.provider) || self.provider != 'rfc2136' || (has(self.rfc2136) && has(self.rfc2136.nameserver) && has(self.rfc2136.tsigKeyName))"
              message: RFC 2136 needs its nameserver and TSIG key name.
            - rule: "!has(self.provider) || self.provider != 'acmedns' || (has(self.acmeDNS) && has(self.acmeDNS.host))"
              message: ACME-DNS needs its host.
      x-kubernetes-validations:
        - rule: "!self.enabled || self.issuer == 'acme-http01' || has(self.domain)"
          message: DNS-01 and the cluster's CA need a domain.
        - rule: "!self.enabled || self.issuer != 'acme-dns01' || (has(self.dns01) && has(self.dns01.provider))"
          message: DNS-01 needs a DNS provider.
        - rule: "!self.enabled || self.issuer == 'external' || (!has(self.issuerName) && !has(self.issuerKind) && !has(self.issuerGroup))"
          message: The issuer's name, kind and group go with the issuer external.
        - rule: "!self.enabled || self.issuer != 'external' || has(self.issuerName)"
          message: An issuer of your own needs its name.
        - rule: "!self.enabled || self.issuer != 'external' || (!has(self.acme) && !has(self.dns01))"
          message: An issuer of your own takes no ACME or DNS-01 settings.
        - rule: "!self.enabled || self.issuer != 'ca' || !has(self.acme) || !has(self.acme.externalAccountBinding)"
          message: An external account binding goes with an ACME issuer.
        - rule: "!self.enabled || !has(self.issuerKind) || self.issuerKind != 'Issuer' || (has(self.issuerGroup) && self.issuerGroup != 'cert-manager.io')"
          message: An Issuer serves one namespace, so name a ClusterIssuer.
- name: gitops
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        GitOps: Argo CD or Flux keeps the cluster in step with a directory of a Git repository,
        applying what it holds and removing what goes from it. Switching it off, or to the other
        engine, removes the engine and leaves what it deployed running.
      properties:
        enabled:
          type: boolean
          default: false
        engine:
          type: string
          enum: [argocd, flux, shared]
          default: argocd
          description: >-
            Argo CD, with a web interface that signs in through the cluster's first OIDC provider,
            or Flux, installed by the Flux Operator, whose web interface is optional, or shared,
            the services cluster's Argo CD, which deploys to this cluster and no other.
        repository:
          type: object
          required: [url]
          properties:
            url:
              type: string
              maxLength: 2048
              pattern: "^(https|ssh)://[^\\s]+$"
              description: >-
                The repository, as https://host/path or ssh://user@host[:port]/path; ssh:// is
                read with a deploy key or a Secret of your own.
            revision:
              type: string
              maxLength: 255
              pattern: "^[^\\p{Cc} ~^:?*\\[\\\\]+$"
              default: main
              description: A branch, or a full ref such as refs/tags/v1.
            path:
              type: string
              maxLength: 1024
              pattern: "^\\P{Cc}+$"
              default: "."
              description: >-
                The directory synced, with plain manifests or a kustomization; the repository's
                root by default.
            caBundle:
              type: string
              maxLength: 65536
              description: >-
                The certificate authority, in PEM, of a repository server whose certificate the
                usual authorities do not sign. Argo CD takes it for the server's host, Flux in its
                pull Secret as ca.crt.
          x-kubernetes-validations:
            - rule: "!has(self.caBundle) || self.url.startsWith('https://')"
              message: A certificate authority is for a repository read over https://.
            - rule: "!has(self.caBundle) || self.caBundle.contains('-----BEGIN CERTIFICATE-----')"
              message: The authority is one or more PEM certificates.
            - rule: "!self.url.matches('^https://[^/]*@')"
              message: A token goes into the cluster's gitops credential, not into the URL.
            - rule: "!has(self.revision) || !self.revision.matches('(^|/)[.]|[.]lock(/|$)|[.][.]|//|@[{]|^/|[/.]$|^@$')"
              message: The revision is a name git takes for a branch or tag, as git check-ref-format says.
            - rule: "!has(self.path) || !self.path.matches('(^|/)[.][.](/|$)')"
              message: The path stays inside the repository.
        auth:
          type: string
          enum: [none, deployKey, token, existingSecret]
          default: none
          description: >-
            How the engine reads the repository: none for a public one over HTTPS; deployKey, a key
            pair Kubehenge makes, whose public half you add to the repository as a read-only
            deploy key; token, a user name and token over HTTPS, stored as the cluster's gitops
            credential; or existingSecret, a Secret of your own in the engine's namespace.
        existingSecret:
          type: string
          minLength: 1
          maxLength: 253
          description: >-
            With auth existingSecret: for Flux, a Secret in flux-system as a GitRepository's
            secretRef takes it (identity and known_hosts, or username and password); for Argo CD,
            a repository Secret in argocd labelled argocd.argoproj.io/secret-type=repository for
            this URL.
        knownHosts:
          type: string
          maxLength: 16384
          description: >-
            The SSH host keys of the repository's server, as known_hosts lines (ssh-keygen -F or
            the forge's published keys), at least one for its host. Empty, the controller reads
            them on first use and holds to them. Unused for Flux with credentials from a Secret of
            your own, which carries them.
        hostname:
          type: string
          format: hostname
          description: Serve the engine's web interface at this name through the cluster's ingress controller.
        tlsSecret:
          type: string
          minLength: 1
          description: >-
            Secret in the engine's namespace holding the certificate for hostname. When unset, the
            certificates add-on's while it is on, else the ingress controller's own default.
        admins:
          type: array
          maxItems: 64
          description: >-
            Groups of the cluster's first OIDC provider that administer Argo CD; its other users
            have no rights in it. Flux's web interface acts as the signed-in user, with the cluster's
            own RBAC.
          items:
            type: string
            minLength: 1
            maxLength: 256
            pattern: "^[^\\p{Cc}\"]+$"
        signIn:
          type: object
          description: >-
            How the web interface signs in through the cluster's first OIDC provider: as that
            provider's client unless clientID names another, without a client secret, using PKCE,
            unless one is given. Argo CD's local admin is on only while the cluster has no provider.
          properties:
            clientID:
              type: string
              minLength: 1
              maxLength: 256
            clientSecret:
              type: string
              enum: [none, stored, existingSecret]
              default: none
              description: >-
                none for a public client; stored, the cluster's oidc-client credential; or
                existingSecret, a Secret of your own in the engine's namespace with the key
                clientSecret, labelled app.kubernetes.io/part-of=argocd for Argo CD.
            existingSecret:
              type: string
              minLength: 1
              maxLength: 253
          x-kubernetes-validations:
            - rule: "!has(self.clientSecret) || self.clientSecret != 'existingSecret' || has(self.existingSecret)"
              message: A client secret from a Secret of your own needs the Secret's name.
        ui:
          type: boolean
          default: false
          description: >-
            Flux's web interface, at hostname: it shows every Flux object and the workloads they
            deployed, and lets those signed in reconcile, suspend and resume them, with the rights
            the cluster's RBAC gives them. It signs in with a client secret.
      x-kubernetes-validations:
        - rule: "!self.enabled || has(self.repository)"
          message: GitOps needs a repository.
        - rule: "!has(self.repository) || !has(self.auth) || self.auth != 'deployKey' || self.repository.url.startsWith('ssh://')"
          message: A deploy key reads the repository over ssh://.
        - rule: "!has(self.repository) || !has(self.auth) || !(self.auth in ['none', 'token']) || self.repository.url.startsWith('https://')"
          message: Without a key, the repository is read over https://.
        - rule: "!has(self.auth) || self.auth != 'existingSecret' || has(self.existingSecret)"
          message: Credentials from a Secret of your own need the Secret's name.
        - rule: "!has(self.ui) || !self.ui || (has(self.engine) && self.engine == 'flux' && has(self.hostname))"
          message: The web interface is Flux's, and needs a hostname.
        - rule: "!has(self.ui) || !self.ui || (has(self.signIn) && has(self.signIn.clientSecret) && self.signIn.clientSecret != 'none')"
          message: Flux's web interface signs in with a client secret.
        - rule: "!has(self.repository) || !has(self.repository.caBundle) || !(has(self.auth) && self.auth == 'existingSecret' && has(self.engine) && self.engine == 'flux')"
          message: Flux reads the authority from ca.crt in your own Secret.
- name: securityGroups
  required: false
  schema:
    openAPIV3Schema:
      type: array
      minItems: 1
      maxItems: 16
      uniqueItems: true
      description: >-
        Proxmox VE security groups whose rules police the nodes' traffic, in order, after the
        cluster's own traffic and before the serving ports, so a group can drop or narrow those.
        They need the firewall on. A change reaches the running nodes in place.
      items:
        type: string
        minLength: 2
        maxLength: 18
        pattern: "^[A-Za-z][A-Za-z0-9_-]+$"
- name: firewall
  required: false
  schema:
    openAPIV3Schema:
      type: object
      default:
        enabled: true
      description: >-
        The Proxmox VE firewall of each node's VM and network interface. On, it drops inbound
        traffic except the cluster's own, the management side's, what the security groups let in,
        the serving ports and the ports listed here. It acts only while Proxmox VE's datacenter
        firewall is on. A change reaches the running nodes in place.
      properties:
        enabled:
          type: boolean
          default: true
        servingPorts:
          type: boolean
          default: true
          description: >-
            Whether the nodes accept the Kubernetes API (6443), the Talos API (50000, Talos only),
            ingress (80 and 443), the load-balancer addresses, the NodePorts (30000 to 32767) and
            ICMP echo from anywhere, and on k3s without a load balancer the ports of LoadBalancer
            Services. Off, only the security groups and the ports listed let them in.
        ports:
          type: array
          maxItems: 32
          description: Further ports the nodes accept from anywhere.
          items:
            type: object
            properties:
              protocol:
                type: string
                enum: [tcp, udp]
              port:
                type: integer
                minimum: 1
                maximum: 65535
              endPort:
                type: integer
                minimum: 1
                maximum: 65535
                description: The last port of a range from port.
            required: [protocol, port]
            x-kubernetes-validations:
              - rule: "!has(self.endPort) || self.endPort > self.port"
                message: A range ends above its first port.
      x-kubernetes-validations:
        - rule: "!has(self.ports) || !has(self.enabled) || self.enabled"
          message: Ports need the firewall on.
- name: egressProxy
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        The proxy that the add-ons which reach beyond the cluster go through: cert-manager, Velero,
        Argo CD, Flux, Headlamp and Rancher. The nodes go through it too: the container runtime, the
        distribution's installer and its service. Unset, the add-ons and the nodes take the
        management side's proxy, if it has one, with its
        exceptions, and the nodes trust its authority. The cluster's pod, service and node
        networks, its API address, .svc and .cluster.local always bypass it.
      properties:
        url:
          type: string
          maxLength: 2048
          pattern: '^https?://([A-Za-z0-9]([-A-Za-z0-9.]*[A-Za-z0-9])?|\[[0-9A-Fa-f:]+\])(:[0-9]{1,5})?/?$'
          description: >-
            The proxy's address, as http://host:port, without credentials, since the Cluster shows it
            in plain text. It serves http:// addresses, and https:// ones unless
            httpsUrl says otherwise.
        httpsUrl:
          type: string
          maxLength: 2048
          pattern: '^https?://([A-Za-z0-9]([-A-Za-z0-9.]*[A-Za-z0-9])?|\[[0-9A-Fa-f:]+\])(:[0-9]{1,5})?/?$'
          description: The proxy for https:// addresses, where it differs from url.
        noProxy:
          type: array
          maxItems: 64
          description: Hosts, domains and networks that bypass the proxy.
          items:
            type: string
            minLength: 1
            maxLength: 253
            pattern: '^[A-Za-z0-9._*:/\[\]-]+$'
        disabled:
          type: boolean
          description: Go direct, whatever the management side uses.
      x-kubernetes-validations:
        - rule: "!has(self.disabled) || !self.disabled || !(has(self.url) || has(self.httpsUrl))"
          message: A cluster that goes direct names no proxy.
        - rule: "!has(self.httpsUrl) || has(self.url)"
          message: httpsUrl comes with url, for http:// addresses.
{{- end -}}

{{/*
Keeps a cluster on the CNI it was created with: switching a running cluster's pod network leaves
the old one's interfaces, routes and pod addresses behind on every node.
*/}}
{{- define "kubehenge.cniFixed" -}}
x-kubernetes-validations:
  - rule: self == oldSelf
    message: the CNI is chosen when the cluster is created and cannot be changed
{{- end -}}

{{/*
Identity providers a cluster's API server trusts, the same for every distribution. Call with the
root context: the default is the chart's clusterOIDC.
*/}}
{{- define "kubehenge.oidcVariable" -}}
- name: oidc
  required: false
  schema:
    openAPIV3Schema:
      type: array
      maxItems: 8
      description: >-
        OpenID Connect providers whose ID tokens the API server accepts, besides certificates and
        ServiceAccount tokens. A token's audience has to be the provider's clientID. Headlamp and
        kubectl sign in with the first one; tokens keep working beside it.
      {{- with .Values.clusterOIDC }}
      {{- $providers := list }}
      {{- range . }}
      {{- $provider := omit (deepCopy .) "publicIssuer" }}
      {{- if and $.Values.siteCA (not .certificateAuthority) (not .publicIssuer) }}
      {{- $_ := set $provider "certificateAuthority" $.Values.siteCA }}
      {{- end }}
      {{- $providers = append $providers $provider }}
      {{- end }}
      default:
        {{- toYaml $providers | nindent 8 }}
      {{- end }}
      items:
        type: object
        required: [issuerURL, clientID]
        properties:
          issuerURL:
            type: string
            pattern: "^https://"
            maxLength: 2048
            description: The provider's issuer, exactly as its tokens name it.
          clientID:
            type: string
            minLength: 1
            maxLength: 256
            description: The client sign-in tools use; tokens must be issued to it.
          usernameClaim:
            type: string
            pattern: "^[^\\],\\s]*$"
            default: email
          usernamePrefix:
            type: string
            maxLength: 64
            default: "oidc:"
            description: Put before every user name, so none can pass for a user of another kind.
            {{- include "kubehenge.notSystem" . | nindent 12 }}
          groupsClaim:
            type: string
            pattern: "^[^\\],\\s]*$"
            default: groups
          groupsPrefix:
            type: string
            maxLength: 64
            default: "oidc:"
            {{- include "kubehenge.notSystem" . | nindent 12 }}
          scopes:
            type: array
            items:
              type: string
            default: [email, profile]
            description: Scopes sign-in tools ask for besides openid; the API server does not read them.
          certificateAuthority:
            type: string
            description: PEM CA of the provider's certificate, when the system's do not cover it.
{{- end -}}

{{/*
Kubernetes keeps system: for its own users and groups, such as system:masters. On the strings
themselves: Cluster API cannot check a rule on a list variable that also has a default.
*/}}
{{- define "kubehenge.notSystem" -}}
x-kubernetes-validations:
  - rule: "!self.startsWith('system:')"
    message: "Kubernetes keeps system: for its own users and groups."
{{- end -}}

{{/*
The structured authentication configuration as a bootstrap file at path: a template Cluster API
renders with the cluster's variables. With anonymous, requests without credentials reach the few
paths kubeadm needs them to; without, the API server is to be given anonymous-auth=false
(files/authentication-config.tpl). Call with (dict "root" $ "path" … "anonymous" true|false).
*/}}
{{- define "kubehenge.oidcFile" -}}
path: {{ .path }}
{{ printf "{{- $anonymous := %t }}" .anonymous }}
{{ "{{- $talos := false }}" }}
{{ .root.Files.Get "files/authentication-config.tpl" }}
{{- end -}}

{{/*
The API server's admission configuration as a bootstrap file at path, a template Cluster API
renders with the cluster's variables, the chart's exempt namespaces written into it. Call with
(dict "root" $ "path" …).
*/}}
{{- define "kubehenge.admissionFile" -}}
path: {{ .path }}
{{ include "kubehenge.exempt" .root.Values.podSecurityExempt }}
{{ "{{- $talos := false }}" }}
{{ .root.Files.Get "files/admission.tpl" }}
{{- end -}}

{{/*
The line in front of files/admission.tpl that hands it every namespace of podSecurityExempt as
$exempt, whatever the cluster runs: the exemptions are part of a file on the control-plane nodes,
and ones that followed the add-ons would replace those nodes whenever an add-on is switched.
*/}}
{{- define "kubehenge.exempt" -}}
{{- $all := list }}
{{- range $by, $namespaces := . }}{{ $all = concat $all $namespaces }}{{ end }}
{{- printf "{{- $exempt := list %s }}" (include "kubehenge.quotedList" (uniq $all)) }}
{{- end -}}

{{/*
The kubelet's image pulls, in its configuration. By default it pulls one image at a time, so one
pull that stalls on a slow registry holds every later image of the node behind it. Three at once
leave two free when one stalls, and stay within the kubelet's default registry rate of 5 a second
(registryPullQPS) on a small VM.
*/}}
{{- define "kubehenge.imagePullSettings" -}}
serializeImagePulls: false
maxParallelImagePulls: 3
{{- end -}}

{{/*
The same settings as a drop-in for RKE2's and k3s's kubelets, called with the distribution's data
directory. Neither has a flag for the limit, and both start the kubelet on the drop-ins of this
directory, after their own defaults. The kubelet refuses a drop-in without its kind.
*/}}
{{- define "kubehenge.imagePullFile" -}}
- path: {{ . }}/agent/etc/kubelet.conf.d/50-kubehenge-image-pulls.conf
  owner: root:root
  permissions: "0600"
  content: |
    apiVersion: kubelet.config.k8s.io/v1beta1
    kind: KubeletConfiguration
    {{- include "kubehenge.imagePullSettings" . | nindent 4 }}
{{- end -}}

{{/*
The HelmChartConfig that keeps helm-controller from forcing conflicts on a chart whose release was
installed client-side, called with the distribution's data directory and the chart. The klipper-helm
of k3s and RKE2 v1.35.11, v1.36.7 and v1.37.3 passes force-conflicts then, which Helm 4 refuses.
Remove it once k3s and RKE2 ship klipper-helm with the corrected check. An older helm-controller
ignores the field.
*/}}
{{- define "kubehenge.forceConflictsFile" -}}
- path: {{ .dir }}/server/manifests/{{ .chart }}-force-conflicts.yaml
  owner: root:root
  permissions: "0600"
  content: |
    apiVersion: helm.cattle.io/v1
    kind: HelmChartConfig
    metadata:
      name: {{ .chart }}
      namespace: kube-system
    spec:
      forceConflicts: false
{{- end -}}

{{/*
The kernel settings every node runs with. The kubelet checks them and refuses to start when they
differ (protect-kernel-defaults), rather than change the host behind its back: the four the CIS
hardening guides set, and the two the kubelet itself would. A node whose kernel panics or oopses
restarts after ten seconds instead of running on half broken; its machine health check and
Proxmox VE HA take it from there. Applied before the distribution starts with sysctl --system.
*/}}
{{- define "kubehenge.sysctlFile" -}}
- path: /etc/sysctl.d/90-kubehenge.conf
  owner: root:root
  permissions: "0644"
  content: |
    vm.panic_on_oom=0
    vm.overcommit_memory=1
    kernel.panic=10
    kernel.panic_on_oops=1
    kernel.keys.root_maxkeys=1000000
    kernel.keys.root_maxbytes=25000000
{{- end -}}

{{/*
A patch's enabledIf for a cluster whose network.ipFamilies hold the family given ("IPv4" or "IPv6"),
or lack it. A cluster that names no families has IPv4 alone, the variable's default.
*/}}
{{- define "kubehenge.hasFamily" -}}
{{ include "kubehenge.hasFamilyTest" . | quote }}
{{- end -}}

{{- define "kubehenge.hasFamilyTest" -}}
{{ printf "{{ with .network }}{{ if has %q (.ipFamilies | default (list \"IPv4\")) }}true{{ end }}{{ end }}" . }}
{{- end -}}

{{- define "kubehenge.lacksFamily" -}}
{{ printf "{{ with .network }}{{ if not (has %q (.ipFamilies | default (list \"IPv4\"))) }}true{{ end }}{{ end }}" . | quote }}
{{- end -}}

{{/* A patch's enabledIf for a cluster whose primary family, the first of network.ipFamilies, is the one given. */}}
{{- define "kubehenge.primaryFamily" -}}
{{ printf "{{ with .network }}{{ if eq %q (index (.ipFamilies | default (list \"IPv4\")) 0) }}true{{ end }}{{ end }}" . | quote }}
{{- end -}}

{{/*
Gives a kubeadm, RKE2 or k3s node of a cluster with IPv6 its node IPs, one of each of the cluster's
families in their order (files/node-ip.sh). The kubelet registers the first as the node's primary
address, which has to be of the same family as the Services' primary range. Call with
"distribution" (kubeadm, rke2 or k3s). kubeadm's nodes run the script whatever their families, and
take IPv4 alone without the list of families.
*/}}
{{- define "kubehenge.nodeIPPatch" -}}
{{- $targets := dict
  "kubeadm" (dict "controlPlane" "KubeadmControlPlaneTemplate" "worker" "KubeadmConfigTemplate" "spec" "/spec/template/spec/kubeadmConfigSpec" "commands" "preKubeadmCommands")
  "rke2" (dict "controlPlane" "RKE2ControlPlaneTemplate" "worker" "RKE2ConfigTemplate" "spec" "/spec/template/spec" "commands" "preRKE2Commands")
  "k3s" (dict "controlPlane" "KThreesControlPlaneTemplate" "worker" "KThreesConfigTemplate" "spec" "/spec/template/spec/kthreesConfigSpec" "commands" "preK3sCommands") -}}
{{- $target := get $targets .distribution -}}
{{- $api := dict "controlPlane" "controlplane.cluster.x-k8s.io/v1beta2" "worker" "bootstrap.cluster.x-k8s.io/v1beta2" -}}
{{- $selector := dict "controlPlane" (dict "controlPlane" true) "worker" (dict "machineDeploymentClass" (dict "names" (list "worker"))) -}}
- name: {{ .distribution }}-node-ip
  enabledIf: {{ include "kubehenge.hasFamily" "IPv6" }}
  definitions:
    {{- range $role := list "controlPlane" "worker" }}
    {{- $spec := ternary $target.spec "/spec/template/spec" (eq $role "controlPlane") }}
    - selector:
        apiVersion: {{ get $api $role }}
        kind: {{ get $target $role }}
        matchResources:
          {{- toYaml (get $selector $role) | nindent 10 }}
      jsonPatches:
        - op: add
          path: {{ $spec }}/files/-
          valueFrom:
            template: |
              path: /etc/kubehenge/ip-families
              owner: root:root
              permissions: "0644"
              content: {{ `{{ join " " .network.ipFamilies | quote }}` }}
        {{- if ne $.distribution "kubeadm" }}
        - op: add
          path: {{ $spec }}/files/-
          value:
            {{- include "kubehenge.nodeIPFile" $.root | nindent 12 }}
        - op: add
          path: {{ $spec }}/{{ $target.commands }}/-
          value: /etc/kubehenge/node-ip.sh {{ $.distribution }}
        {{- end }}
    {{- end }}
{{- end -}}

{{/* The script that sets a node's IPs (kubehenge.nodeIPPatch). Call with the root context. */}}
{{- define "kubehenge.nodeIPFile" -}}
path: /etc/kubehenge/node-ip.sh
owner: root:root
permissions: "0700"
content: |
  {{- .Files.Get "files/node-ip.sh" | nindent 2 }}
{{- end -}}

{{- define "kubehenge.searchDomainsEnabled" -}}
{{ "{{ with .network }}{{ if .searchDomains }}true{{ end }}{{ end }}" | quote }}
{{- end -}}

{{/*
Gives a kubeadm, RKE2 or k3s node the cluster's search domains (network.searchDomains), which
capmox's network configuration has no field for. They go onto the node's NetworkManager connection,
so that the node and, through the kubelet's resolv.conf, its pods resolve a short name. Call with
"distribution" (kubeadm, rke2 or k3s). The domains are DNS names by the variable's schema, so they
carry nothing a shell would read.
*/}}
{{- define "kubehenge.searchDomainsPatch" -}}
{{- $targets := dict
  "kubeadm" (dict "controlPlane" "KubeadmControlPlaneTemplate" "worker" "KubeadmConfigTemplate" "spec" "/spec/template/spec/kubeadmConfigSpec" "commands" "preKubeadmCommands")
  "rke2" (dict "controlPlane" "RKE2ControlPlaneTemplate" "worker" "RKE2ConfigTemplate" "spec" "/spec/template/spec" "commands" "preRKE2Commands")
  "k3s" (dict "controlPlane" "KThreesControlPlaneTemplate" "worker" "KThreesConfigTemplate" "spec" "/spec/template/spec/kthreesConfigSpec" "commands" "preK3sCommands") -}}
{{- $target := get $targets .distribution -}}
{{- $api := dict "controlPlane" "controlplane.cluster.x-k8s.io/v1beta2" "worker" "bootstrap.cluster.x-k8s.io/v1beta2" -}}
{{- $selector := dict "controlPlane" (dict "controlPlane" true) "worker" (dict "machineDeploymentClass" (dict "names" (list "worker"))) -}}
- name: {{ .distribution }}-search-domains
  enabledIf: {{ include "kubehenge.searchDomainsEnabled" . }}
  definitions:
    {{- range $role := list "controlPlane" "worker" }}
    {{- $spec := ternary $target.spec "/spec/template/spec" (eq $role "controlPlane") }}
    - selector:
        apiVersion: {{ get $api $role }}
        kind: {{ get $target $role }}
        matchResources:
          {{- toYaml (get $selector $role) | nindent 10 }}
      jsonPatches:
        - op: add
          path: {{ $spec }}/files/-
          valueFrom:
            template: |
              path: /etc/kubehenge/search-domains.sh
              owner: root:root
              permissions: "0700"
              content: |
                #!/bin/sh
                set -eu
                nmcli -t -f UUID,DEVICE,TYPE connection show --active | while IFS=: read -r uuid device type; do
                  [ "$type" = 802-3-ethernet ] || [ "$type" = ethernet ] || continue
                  nmcli connection modify "$uuid"{{ `{{ range (.network.ipFamilies | default (list "IPv4")) }} {{ lower . }}.dns-search "{{ join " " $.network.searchDomains }}"{{ end }}` }}
                  nmcli device reapply "$device"
                done
        - op: add
          path: {{ $spec }}/{{ $target.commands }}/-
          value: /etc/kubehenge/search-domains.sh
    {{- end }}
{{- end -}}

{{/*
The script every kubeadm, RKE2 and k3s node runs first: the bootstrap goes on only once chrony has set
the clock (files/wait-clock.sh). The command list's first entry is kubehenge.clockCommand.
*/}}
{{- define "kubehenge.clockFile" -}}
- path: /etc/kubehenge/wait-clock.sh
  owner: root:root
  permissions: "0700"
  content: |
    {{- .Files.Get "files/wait-clock.sh" | nindent 4 }}
{{- end -}}

{{/* `|| exit 1` ends the whole cloud-init command script, so that nothing after it runs. */}}
{{- define "kubehenge.clockCommand" -}}
/etc/kubehenge/wait-clock.sh || exit 1
{{- end -}}

{{/*
The chrony drop-in of a kubeadm, RKE2 or k3s cluster, from the network variable's ntp (call with
"kubeadm", "rke2" or "k3s"). It steps the clock at start-up whatever the image's chrony.conf says,
and adds the cluster's servers to the image's own.

It also gives chrony the hypervisor's clock (the ptp_kvm module, loaded at boot) as a source, so that a
closed network, with UDP 123 blocked and no internal time server, still syncs. The source reports
stratum 5, which a time server of stratum 1 to 4 beats wherever it answers: the host clock is the
fallback only. Talos nodes get the same clock as /dev/ptp0 (talos.yaml).
*/}}
{{- define "kubehenge.clockPatches" -}}
{{- $targets := dict
  "kubeadm" (list
    (dict "api" "controlplane.cluster.x-k8s.io/v1beta2" "kind" "KubeadmControlPlaneTemplate" "match" (dict "controlPlane" true) "path" "/spec/template/spec/kubeadmConfigSpec/files/-")
    (dict "api" "bootstrap.cluster.x-k8s.io/v1beta2" "kind" "KubeadmConfigTemplate" "match" (dict "machineDeploymentClass" (dict "names" (list "worker"))) "path" "/spec/template/spec/files/-"))
  "rke2" (list
    (dict "api" "controlplane.cluster.x-k8s.io/v1beta2" "kind" "RKE2ControlPlaneTemplate" "match" (dict "controlPlane" true) "path" "/spec/template/spec/files/-")
    (dict "api" "bootstrap.cluster.x-k8s.io/v1beta2" "kind" "RKE2ConfigTemplate" "match" (dict "machineDeploymentClass" (dict "names" (list "worker"))) "path" "/spec/template/spec/files/-"))
  "k3s" (list
    (dict "api" "controlplane.cluster.x-k8s.io/v1beta2" "kind" "KThreesControlPlaneTemplate" "match" (dict "controlPlane" true) "path" "/spec/template/spec/kthreesConfigSpec/files/-")
    (dict "api" "bootstrap.cluster.x-k8s.io/v1beta2" "kind" "KThreesConfigTemplate" "match" (dict "machineDeploymentClass" (dict "names" (list "worker"))) "path" "/spec/template/spec/files/-")) }}
{{- $drop := `{{ $c := "makestep 1.0 3\n" }}{{ with .network }}{{ range .ntp }}{{ $c = printf "%sserver %s iburst\n" $c . }}{{ end }}{{ end }}{{ $c = printf "%srefclock PHC /dev/ptp0 poll 2 stratum 5 refid KVM\n" $c }}{{ dict "path" "/etc/chrony.d/50-kubehenge.conf" "owner" "root:root" "permissions" "0644" "content" $c | toJson }}` }}
- name: {{ . }}-clock
  definitions:
    {{- range get $targets . }}
    - selector:
        apiVersion: {{ .api }}
        kind: {{ .kind }}
        matchResources:
          {{- toYaml .match | nindent 10 }}
      jsonPatches:
        - op: add
          path: {{ .path }}
          valueFrom:
            template: {{ $drop | quote }}
        - op: add
          path: {{ .path }}
          value:
            path: /etc/modules-load.d/50-kubehenge-ptp.conf
            owner: root:root
            permissions: "0644"
            content: |
              ptp_kvm
    {{- end }}
{{- end -}}

{{/*
The Go memory limit of a control plane's API server, as a Cluster API template over the cluster's
variables (.share is the percentage of the control plane's memory). Go collects its heap only once
it has grown to twice what the last collection left, so the API server, holding about 900 MiB, sat
at 2.2 to 2.4 GiB, and as every add-on was removed at once a 4096 MiB control plane ran out of
memory and stalled without an OOM kill. Under the limit it collects sooner instead, as it nears it.
*/}}
{{- define "kubehenge.apiServerMemoryLimit" -}}
{{ printf "{{ div (mul .controlPlaneMachine.memoryMiB %d) 100 }}MiB" .share }}
{{- end -}}

{{/*
Keeps an RKE2 or k3s server (.distribution) down once its etcd member is removed. The control-plane
providers remove the member before the machine's VM goes, and the server, still running, leaves a
tombstone; started again, it wipes its database and joins as a new member, which the VM's deletion
then takes away as a voter: beside a single new server, etcd loses its quorum. Cluster API never
adds a removed machine back, so nothing needs it to rejoin. A unit condition would not hold it:
systemd tests conditions only on a start it is asked for, not when Restart= starts the unit again,
so the check runs before every start instead.
*/}}
{{- define "kubehenge.removedServerFile" -}}
- path: /etc/systemd/system/{{ ternary "rke2-server" "k3s" (eq .distribution "rke2") }}.service.d/10-kubehenge-removed.conf
  owner: root:root
  permissions: "0644"
  content: |
    [Service]
    ExecStartPre=/bin/sh -c '! test -e /var/lib/rancher/{{ .distribution }}/server/db/etcd/tombstone'
{{- end -}}

{{/*
How a server's API server reaches the kubelets, for RKE2 and k3s alike: directly, as on kubeadm
and Talos, which the nodes allow as they let each other in on every port. Through the agents'
tunnel, the distributions' default, a log read, exec or port-forward is cut off when it opens just
as the agent sends the tunnel's minutely list of its connections, which leaves out the new one.
*/}}
{{- define "kubehenge.directKubeletEgress" -}}
egress-selector-mode: disabled
{{- end -}}

{{/*
The API server's audit policy as a bootstrap file at path, the same for every distribution.
*/}}
{{- define "kubehenge.auditPolicyFile" -}}
- path: {{ .path }}
  owner: root:root
  permissions: "0600"
  content: |
    {{- .root.Files.Get "files/audit-policy.yaml" | nindent 4 }}
{{- end -}}

{{/*
The TLS 1.2 cipher suites the kubelets and kubeadm's API server offer: forward secret, with
authenticated encryption only. TLS 1.3 chooses its own.
*/}}
{{- define "kubehenge.tlsCipherSuites" -}}
TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256
{{- end -}}

{{- define "kubehenge.quotedList" -}}
{{- $quoted := list }}
{{- range . }}{{ $quoted = append $quoted (quote .) }}{{ end }}
{{- join " " $quoted }}
{{- end -}}

{{/*
The Gateway values of the Traefik RKE2 and k3s bring: its Gateway's HTTP listener takes routes
from every namespace.
*/}}
{{- define "kubehenge.traefikGatewayValues" -}}
gateway:
  listeners:
    web:
      namespacePolicy:
        from: All
{{- end -}}

{{/*
What the Traefik RKE2 and k3s bring requests of a node, as Kubehenge's own Traefik does: their
charts request nothing, and on a node every add-on starting at once kept busy, Traefik went
unscheduled for long enough that its liveness probe restarted it.
*/}}
{{- define "kubehenge.traefikResources" -}}
resources:
  requests:
    cpu: 10m
    memory: 64Mi
{{- end -}}

{{/*
The Secret in kube-system whose values.yaml Kubehenge's controller keeps in step with the
cluster's certificates, merged over the HelmChartConfig's own values: the default certificate and
the Gateway's HTTPS listener. helm-controller upgrades Traefik when it changes, and installs it
only once the Secret is there.
*/}}
{{- define "kubehenge.traefikValuesSecrets" -}}
valuesSecrets:
  - name: kubehenge-traefik
    keys: [values.yaml]
{{- end -}}

{{- define "kubehenge.oidcEnabled" -}}
{{ "{{ if .oidc }}true{{ end }}" | quote }}
{{- end -}}

{{/*
Hardening to the CIS Kubernetes Benchmark beyond the baseline every cluster gets, where it costs
workloads something: restricted pods, the runtime's seccomp profile for every container, and
streaming sessions that end when idle. Each class adds its distribution's own on top.
*/}}
{{- define "kubehenge.cisVariable" -}}
- name: cis
  required: false
  schema:
    openAPIV3Schema:
      type: boolean
      default: false
      description: >-
        Harden the cluster to the CIS Kubernetes Benchmark beyond what every cluster gets: Pod
        Security Admission enforces restricted outside the exempt namespaces, every container
        runs under the runtime's default seccomp profile unless it asks for another, and exec,
        attach and port-forward sessions end after five idle minutes. RKE2 also runs its own CIS
        profile, under which pods in kube-system, kube-public and default take connections only
        from their own namespace, DNS and a few of RKE2's own services aside. May be switched on
        or off after creation. Either replaces every node.
{{- end -}}

{{/*
etcd's database size limit, and the compaction etcd runs itself beside the API server's. None of
the distributions sets either, so each runs etcd's own 2 GiB limit, after which etcd refuses every
write. 8 GiB is the most etcd's documentation suggests.
*/}}
{{- define "kubehenge.etcdVariable" -}}
- name: etcd
  required: false
  schema:
    openAPIV3Schema:
      type: object
      default: {}
      description: >-
        How much the control plane's etcd database may grow before etcd refuses writes. Kubehenge's
        controller shows the database size, and defragments the members one at a time inside the
        upgrade window, to give the space back.
      properties:
        quotaGiB:
          type: integer
          minimum: 2
          maximum: 8
          default: 8
          description: The most one member's database may reach, in GiB. Lowering it needs every database under 60% of the new limit.
{{- end -}}

{{/*
The quota in bytes, as Cluster API renders it from the cluster's variables.
*/}}
{{- define "kubehenge.etcdQuotaBytes" -}}
{{ `{{ printf "%d" (mul (dig "etcd" "quotaGiB" 8 .) 1073741824) }}` }}
{{- end -}}

{{/*
The drop-in that gives RKE2's or k3s's etcd the quota and the periodic compaction.
*/}}
{{- define "kubehenge.etcdFile" -}}
path: {{ .path }}
owner: root:root
permissions: "0600"
content: |
  etcd-arg+:
    - quota-backend-bytes={{ include "kubehenge.etcdQuotaBytes" . }}
    - auto-compaction-mode=periodic
    - auto-compaction-retention=1h
{{- end -}}

{{- define "kubehenge.cisEnabled" -}}
{{ "{{ if .cis }}true{{ end }}" | quote }}
{{- end -}}

{{- define "kubehenge.etcdUploadEnabled" -}}
{{ "{{ with .etcdSnapshots }}{{ if and .enabled .distributionUpload }}true{{ end }}{{ end }}" | quote }}
{{- end -}}

{{/*
The drop-in that has RKE2's or k3s's servers upload their own etcd snapshots, with the target read
from the Secret Kubehenge's controller keeps in kube-system: given any other etcd-s3 setting, the
servers ignore that Secret, and the store's keys would have to be written here, into the
bootstrap data. The retention, an etcd-snapshot setting, counts each server's local snapshots and
the uploads of all servers together.
*/}}
{{- define "kubehenge.etcdUploadFile" -}}
path: {{ .path }}
owner: root:root
permissions: "0600"
content: |
  etcd-s3: true
  etcd-s3-config-secret: kubehenge-etcd-s3
  etcd-snapshot-schedule-cron: {{ "{{ .etcdSnapshots.schedule | quote }}" }}
  etcd-snapshot-retention: {{ "{{ .etcdSnapshots.keep }}" }}
{{- end -}}

{{/*
The kubelet settings cis adds, as kubelet flags.
*/}}
{{- define "kubehenge.cisKubeletArgs" -}}
- seccomp-default=true
- streaming-connection-idle-timeout=5m
{{- end -}}

{{/*
The labels and taints the nodes of a worker pool register with, set through the kubelet (Talos:
its node configuration), so that a replaced node comes back with them. Cluster API syncs only the
labels of its own domains from a MachineDeployment to its nodes, so a plain label such as team=a
has to go through the kubelet. A pool may carry its own value, which replaces the cluster's.
Both lists hold a key once: Talos keeps a taint per key.
The kubelet refuses to set labels in kubernetes.io and k8s.io but for its own namespaces and a few
standard keys (k8s.io/kubelet/pkg/apis, IsKubeletLabel); the API server's NodeRestriction
admission refuses the same.
*/}}
{{- define "kubehenge.workerNodesVariable" -}}
{{- $name := "[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?" }}
{{- $key := printf "^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?%s$" $name }}
{{- $value := printf "^(%s)?$" $name }}
- name: workerNodes
  required: false
  schema:
    openAPIV3Schema:
      type: object
      default: {}
      description: >-
        Labels and taints the nodes of the worker pools register with, kept when a node is
        replaced. A worker pool may set its own, which replaces these. Changing them replaces the
        pool's nodes, one at a time.
      properties:
        labels:
          type: array
          maxItems: 50
          x-kubernetes-validations:
            - rule: self.all(x, self.exists_one(y, x.key == y.key))
              message: Each label key once.
          description: Node labels. Each key once.
          items:
            type: object
            required: [key]
            properties:
              key:
                type: string
                maxLength: 317
                pattern: {{ $key | quote }}
              value:
                type: string
                default: ""
                maxLength: 63
                pattern: {{ $value | quote }}
            x-kubernetes-validations:
              - rule: self.key.split('/')[size(self.key.split('/')) - 1].size() <= 63
                message: A label key's name is at most 63 characters.
              - rule: "!self.key.contains('/') || self.key.split('/')[0].size() <= 253"
                message: A label key's prefix is at most 253 characters.
              - rule: >-
                  !self.key.contains('/') ||
                  !(self.key.split('/')[0] in ['kubernetes.io', 'k8s.io'] ||
                  self.key.split('/')[0].endsWith('.kubernetes.io') ||
                  self.key.split('/')[0].endsWith('.k8s.io')) ||
                  self.key in ['kubernetes.io/hostname', 'kubernetes.io/os', 'kubernetes.io/arch',
                  'beta.kubernetes.io/os', 'beta.kubernetes.io/arch', 'beta.kubernetes.io/instance-type',
                  'node.kubernetes.io/instance-type', 'topology.kubernetes.io/zone', 'topology.kubernetes.io/region',
                  'failure-domain.beta.kubernetes.io/zone', 'failure-domain.beta.kubernetes.io/region'] ||
                  self.key.split('/')[0] in ['kubelet.kubernetes.io', 'node.kubernetes.io'] ||
                  self.key.split('/')[0].endsWith('.kubelet.kubernetes.io') ||
                  self.key.split('/')[0].endsWith('.node.kubernetes.io')
                message: The kubelet refuses to set labels in kubernetes.io and k8s.io, except in kubelet.kubernetes.io and node.kubernetes.io and for its standard keys such as kubernetes.io/os.
        taints:
          type: array
          maxItems: 20
          x-kubernetes-validations:
            - rule: self.all(x, self.exists_one(y, x.key == y.key))
              message: Each taint key once.
          description: Node taints. Each key once.
          items:
            type: object
            required: [key, effect]
            properties:
              key:
                type: string
                maxLength: 317
                pattern: {{ $key | quote }}
              value:
                type: string
                default: ""
                maxLength: 63
                pattern: {{ $value | quote }}
              effect:
                type: string
                enum: [NoSchedule, PreferNoSchedule, NoExecute]
            x-kubernetes-validations:
              - rule: self.key.split('/')[size(self.key.split('/')) - 1].size() <= 63
                message: A taint key's name is at most 63 characters.
              - rule: "!self.key.contains('/') || self.key.split('/')[0].size() <= 253"
                message: A taint key's prefix is at most 253 characters.
{{- end -}}

{{/*
The patches that give the nodes of a worker pool its workerNodes: the kubelet's node-labels and the
registration taints of the distribution (call with its name, kubeadm, rke2, k3s or talos). A pool's
own value is among the variables a patch sees for the pool's templates, so the enabledIf holds
per pool.
*/}}
{{- define "kubehenge.workerNodesPatches" -}}
{{- $labels := `{{ if .workerNodes }}{{ if .workerNodes.labels }}true{{ end }}{{ end }}` }}
{{- $taints := `{{ if .workerNodes }}{{ if .workerNodes.taints }}true{{ end }}{{ end }}` }}
{{- $labelList := `{{ $l := list }}{{ range .workerNodes.labels }}{{ $l = append $l (printf "%s=%s" .key (.value | default "")) }}{{ end }}` }}
{{- $taintList := `{{ $t := list }}{{ range .workerNodes.taints }}{{ $t = append $t (printf "%s=%s:%s" .key (.value | default "") .effect) }}{{ end }}` }}
{{- $worker := dict "machineDeploymentClass" (dict "names" (list "worker")) }}
{{- $kinds := dict "kubeadm" "KubeadmConfigTemplate" "rke2" "RKE2ConfigTemplate" "k3s" "KThreesConfigTemplate" "talos" "TalosConfigTemplate" }}
{{- $api := ternary "bootstrap.cluster.x-k8s.io/v1beta1" "bootstrap.cluster.x-k8s.io/v1beta2" (eq . "talos") }}
{{- if eq . "talos" }}
- name: worker-nodes
  enabledIf: {{ `{{ if .workerNodes }}{{ if or .workerNodes.labels .workerNodes.taints }}true{{ end }}{{ end }}` | quote }}
  definitions:
    - selector:
        apiVersion: {{ $api }}
        kind: {{ get $kinds . }}
        matchResources:
          {{- toYaml $worker | nindent 10 }}
      jsonPatches:
        - op: add
          path: /spec/template/spec/strategicPatches/-
          valueFrom:
            template: {{ `{{ $l := dict }}{{ range .workerNodes.labels }}{{ $_ := set $l .key (.value | default "") }}{{ end }}{{ $t := dict }}{{ range .workerNodes.taints }}{{ $_ := set $t .key (printf "%s:%s" (.value | default "") .effect) }}{{ end }}{{ dict "apiVersion" "v1alpha1" "kind" "KubeNodeConfig" "labels" $l "taints" $t | toJson | toJson }}` | quote }}
{{- else }}
- name: {{ . }}-worker-node-labels
  enabledIf: {{ $labels | quote }}
  definitions:
    - selector:
        apiVersion: {{ $api }}
        kind: {{ get $kinds . }}
        matchResources:
          {{- toYaml $worker | nindent 10 }}
      jsonPatches:
        {{- if eq . "kubeadm" }}
        - op: add
          path: /spec/template/spec/joinConfiguration/nodeRegistration/kubeletExtraArgs/-
          valueFrom:
            template: |
              name: node-labels
              value: "{{ `{{ $l := list }}{{ range .workerNodes.labels }}{{ $l = append $l (printf "%s=%s" .key (.value | default "")) }}{{ end }}{{ join "," $l }}` }}"
        {{- else }}
        - op: add
          path: /spec/template/spec/agentConfig/nodeLabels
          valueFrom:
            template: {{ printf "%s{{ toJson $l }}" $labelList | quote }}
        {{- end }}
- name: {{ . }}-worker-node-taints
  enabledIf: {{ $taints | quote }}
  definitions:
    - selector:
        apiVersion: {{ $api }}
        kind: {{ get $kinds . }}
        matchResources:
          {{- toYaml $worker | nindent 10 }}
      jsonPatches:
        {{- if eq . "kubeadm" }}
        - op: add
          path: /spec/template/spec/joinConfiguration/nodeRegistration/taints
          valueFrom:
            template: {{ `{{ toJson .workerNodes.taints }}` | quote }}
        {{- else }}
        - op: add
          path: /spec/template/spec/agentConfig/nodeTaints
          valueFrom:
            template: {{ printf "%s{{ toJson $t }}" $taintList | quote }}
        {{- end }}
{{- end }}
{{- end -}}

{{/*
The operating system of an RKE2, k3s or kubeadm cluster's nodes. files/node-oses.json lists the node
OSes Kubehenge builds templates of, and those it builds in FIPS mode; a unit test holds it to the
families in pkg/templates. Given a distribution as noFIPS, the class refuses FIPS mode, as
pkg/templates.FIPSDistribution does.
*/}}
{{- define "kubehenge.nodeOSVariable" -}}
{{- $oses := .Files.Get "files/node-oses.json" | fromJson }}
- name: nodeOS
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Operating system of the nodes, a family and one of its releases, as Kubehenge builds its VM
        templates: the family's own signed packages and only those a node needs, SELinux enforcing
        with the distribution's policy, and for AlmaLinux and Rocky Linux an image-mode system whose
        /usr is read-only. Changing it replaces every node with a clone of the new node OS's
        template, one at a time as in an upgrade; that template has to be built first.
      required: [family, release]
      default: {{ toJson $oses.default }}
      properties:
        family:
          type: string
          enum: {{ toJson $oses.families }}
        release:
          type: string
          minLength: 1
        fips:
          type: boolean
          description: >-
            Boot the nodes in FIPS mode, from VM templates of their own: the kernel with fips=1 and
            every crypto library on the FIPS policy. RKE2 only, whose components are built with a
            FIPS 140 validated module, and with Canal, its only CNI built so.
      x-kubernetes-validations:
        - rule: "(self.family + '-' + self.release) in {{ toJson $oses.available | replace "\"" "'" }}"
          message: "a release of the family Kubehenge builds templates of: {{ join ", " $oses.available }}"
        - rule: "!has(self.fips) || !self.fips || (self.family + '-' + self.release + '-fips') in {{ toJson $oses.fips | replace "\"" "'" }}"
          message: "FIPS mode is built on {{ join ", " $oses.fips }}"
        {{- with .noFIPS }}
        - rule: "!has(self.fips) || !self.fips"
          message: "{{ . }} has no FIPS mode. Choose RKE2 for FIPS mode"
        {{- end }}
{{- end -}}

{{/*
Automatic Kubernetes upgrades and node image refreshes, which Kubehenge's controller starts; no patch
reads it.
*/}}
{{- define "kubehenge.upgradeVariables" -}}
- name: upgrades
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        Upgrade Kubernetes automatically, and move the nodes to new builds of their VM template,
        inside an upgrade window. Kubehenge's controller takes the newest release the mode
        allows, one minor version at a time and never past the distribution's stable channel, and
        starts only when the cluster is healthy and no rollout is running. A started rollout
        finishes even if the window ends first.
      properties:
        mode:
          type: string
          enum: ["off", patch, minor]
          default: "off"
          description: patch stays on the cluster's minor version; minor also moves to the next one.
        nodeImages:
          type: boolean
          default: true
          description: >-
            Replace the nodes inside the window with clones of the newest build of their VM
            template, which carries their node OS's updates, once that build is a day old, whatever
            mode says. Nodes are replaced one at a time, as in an upgrade. Talos nodes take their
            updates by upgrading Talos instead.
        window:
          type: object
          properties:
            weekdays:
              type: array
              description: Days of the week the window opens on; with monthDays, a day listed in either counts. Every day when both are empty.
              items:
                type: string
                enum: [Mon, Tue, Wed, Thu, Fri, Sat, Sun]
            monthDays:
              type: array
              items:
                type: integer
                minimum: 1
                maximum: 31
            start:
              type: string
              pattern: "^([01][0-9]|2[0-3]):[0-5][0-9]$"
              default: "02:00"
              description: When the window opens, as HH:MM.
            durationMinutes:
              type: integer
              minimum: 30
              maximum: 1440
              default: 240
            timeZone:
              type: string
              description: IANA time zone of start, such as Europe/Berlin. Without one, the site time zone, else UTC.
{{- end -}}

{{/*
The cluster autoscaler of a cluster with an autoscaled pool, which Kubehenge's controller runs; no
patch reads it. A pool is autoscaled by Cluster API's own annotations on it.
*/}}
{{- define "kubehenge.autoscalerVariable" -}}
- name: autoscaler
  required: false
  schema:
    openAPIV3Schema:
      type: object
      description: >-
        How the cluster autoscaler scales the cluster's autoscaled pools: those whose topology entry
        carries cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size and -max-size and no
        replicas. Kubehenge's controller runs it while the cluster has such a pool.
      properties:
        placement:
          type: string
          enum: [management, workload]
          default: management
          description: >-
            Where the autoscaler runs. management keeps it in the management cluster, and the
            cluster holds no credential of the management cluster. workload runs it on the
            cluster's control planes, sparing the management cluster its memory, and puts a
            management-cluster token inside the cluster that can read every cluster's machines in
            its namespace; the admission policy still lets it scale only this cluster's pools.
        expander:
          type: string
          enum: [least-waste, most-pods, random]
          default: least-waste
          description: Which pool grows when several could take the waiting pods.
        scaleDownDelayAfterAddMinutes:
          type: integer
          minimum: 1
          maximum: 1440
          default: 10
          description: How long after a scale-up the autoscaler waits before it removes any node.
        scaleDownUnneededMinutes:
          type: integer
          minimum: 1
          maximum: 1440
          default: 10
          description: How long a node stays unneeded before the autoscaler removes it.
{{- end -}}

{{/*
Call with the root context.
*/}}
{{- define "kubehenge.proxmoxPatches" -}}
- name: proxmox-cluster
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxClusterTemplate
        matchResources:
          infrastructureCluster: true
      jsonPatches:
        - op: replace
          path: /spec/template/spec/controlPlaneEndpoint/host
          valueFrom:
            variable: controlPlaneEndpoint
        - op: replace
          path: /spec/template/spec/dnsServers
          valueFrom:
            variable: network.dnsServers
{{- /* capmox gives every node an address from each family's pool it is given. */}}
- name: proxmox-ipv4
  enabledIf: {{ include "kubehenge.hasFamily" "IPv4" }}
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxClusterTemplate
        matchResources:
          infrastructureCluster: true
      jsonPatches:
        - op: replace
          path: /spec/template/spec/ipv4Config/addresses
          valueFrom:
            variable: network.addresses
        - op: replace
          path: /spec/template/spec/ipv4Config/prefix
          valueFrom:
            variable: network.prefix
        - op: replace
          path: /spec/template/spec/ipv4Config/gateway
          valueFrom:
            variable: network.gateway
- name: proxmox-ipv6
  enabledIf: {{ include "kubehenge.hasFamily" "IPv6" }}
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxClusterTemplate
        matchResources:
          infrastructureCluster: true
      jsonPatches:
        - op: add
          path: /spec/template/spec/ipv6Config
          valueFrom:
            variable: network.ipv6
- name: proxmox-no-ipv4
  enabledIf: {{ include "kubehenge.lacksFamily" "IPv4" }}
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxClusterTemplate
        matchResources:
          infrastructureCluster: true
      jsonPatches:
        - op: remove
          path: /spec/template/spec/ipv4Config
- name: proxmox-machines
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxMachineTemplate
        matchResources:
          controlPlane: true
          machineDeploymentClass:
            names: [worker]
      jsonPatches:
        - op: add
          path: /spec/template/spec/pool
          valueFrom:
            template: {{ printf "%s/{{ .builtin.cluster.namespace }}.{{ .builtin.cluster.name }}" .Values.workloadPool | quote }}
        - op: replace
          path: /spec/template/spec/network
          valueFrom:
            template: |
              {{- .Files.Get "files/proxmox-network.tpl" | nindent 14 }}
    # A clone's notes are its own, not its template's: capmox writes them as it clones. One line, as
    # Cluster API reads the rendered value as YAML.
    {{- range $role, $match := dict "control-plane" (dict "controlPlane" true) "worker" (dict "machineDeploymentClass" (dict "names" (list "worker"))) }}
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxMachineTemplate
        matchResources:
          {{- toYaml $match | nindent 10 }}
      jsonPatches:
        - op: add
          path: /spec/template/spec/description
          valueFrom:
            template: {{ printf "Kubehenge cluster {{ .builtin.cluster.namespace }}/{{ .builtin.cluster.name }}, %s node, pool %s/{{ .builtin.cluster.namespace }}.{{ .builtin.cluster.name }}" $role $.Values.workloadPool | quote }}
    {{- end }}
# Cluster API copies the machine template's annotations onto each ProxmoxMachine, where Kubehenge's
# capmox build reads the prefix it names each VM and its host with in place of the cluster's name,
# after the VM's Machine. The DNS servers are carried here too, since capmox renders them into a
# node's network configuration only as it creates the VM: a change replaces the nodes. A ProxmoxMachine is named after its template by RKE2's and k3s's control
# planes, the Machine after the control plane, so only the Machine's name is shared. The
# ProxmoxMachine takes the prefix as it is made, so a prefix that changes replaces the nodes.
# The VM's firewall is not part of the machine: Kubehenge's controller writes it to each VM and
# follows the firewall and securityGroups variables on the running ones, so no node is replaced.
- name: proxmox-vm-name
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxMachineTemplate
        matchResources:
          controlPlane: true
          machineDeploymentClass:
            names: [worker]
      jsonPatches:
        - op: add
          path: /spec/template/metadata
          valueFrom:
            template: |
              annotations:
                kubehenge.dev/vm-name-prefix: {{ `{{ .nodeNamePrefix | default .builtin.cluster.name | quote }}` }}
                kubehenge.dev/dns-servers: {{ `{{ .network.dnsServers | toJson | quote }}` }}
- name: proxmox-storage
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxMachineTemplate
        matchResources:
          controlPlane: true
          machineDeploymentClass:
            names: [worker]
      jsonPatches:
        - op: add
          path: /spec/template/spec/storage
          valueFrom:
            variable: storage
# capmox takes the lowest free ID of the range and fails the machine, with no other ID, when it is
# full. The ProxmoxMachine's spec is the template's, so a range that changes replaces the nodes.
- name: proxmox-vm-ids
  enabledIf: {{ `{{ if .vmIDRange }}true{{ end }}` | quote }}
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxMachineTemplate
        matchResources:
          controlPlane: true
          machineDeploymentClass:
            names: [worker]
      jsonPatches:
        - op: add
          path: /spec/template/spec/vmIDRange
          valueFrom:
            variable: vmIDRange
{{- range $role, $selector := dict "controlPlane" (dict "controlPlane" true) "worker" (dict "machineDeploymentClass" (dict "names" (list "worker"))) }}
- name: proxmox-{{ $role | kebabcase }}-size
  definitions:
    - selector:
        apiVersion: infrastructure.cluster.x-k8s.io/v1alpha2
        kind: ProxmoxMachineTemplate
        matchResources:
          {{- toYaml $selector | nindent 10 }}
      jsonPatches:
        - op: replace
          path: /spec/template/spec/numCores
          valueFrom:
            variable: {{ $role }}Machine.cores
        - op: replace
          path: /spec/template/spec/memoryMiB
          valueFrom:
            variable: {{ $role }}Machine.memoryMiB
        - op: replace
          path: /spec/template/spec/disks/bootVolume/sizeGb
          valueFrom:
            variable: {{ $role }}Machine.diskGiB
{{- end }}
{{- end -}}

{{/*
The controller's patch: it names the nodes capmox may use, the allowed ones that are online (capmox
clones onto the template's node when given none, and places no VM while a node it is given is down).
On RKE2 and k3s it also has every node install its release from files checked against the checksums
recorded when a cluster first used the release, as neither project signs them. That download needs
the node's proxy and CA, and the controller adds a proxy's credentials to what the node-site patches
wrote, so every class places it after them.
*/}}
{{- define "kubehenge.controllerPatch" -}}
- name: controller
  external:
    generatePatchesExtension: generate-patches.kubehenge
{{- end -}}

{{/*
Machine health checks: a node that stays not ready is replaced. Called with "workers" or
"controlPlane". A share of unhealthy machines as the limit would never let a pool of one or two
workers be repaired; workers are instead replaced one at a time, which also keeps a fault that
takes many nodes down from replacing them all at once. The control-plane providers guard their own
remediation by etcd quorum.
*/}}
{{- define "kubehenge.healthCheck" -}}
checks:
  nodeStartupTimeoutSeconds: 1200
  unhealthyNodeConditions:
    - type: Ready
      status: Unknown
      timeoutSeconds: 300
    - type: Ready
      status: "False"
      timeoutSeconds: 300
{{- if eq . "workers" }}
remediation:
  maxInFlight: 1
{{- end }}
{{- end -}}

{{/*
How long a removed machine waits for its node before the deletion goes on without it. Unset, Cluster
API waits for ever on a disruption budget or a volume that will not detach, and a rollout, a node
image refresh or a replacement stops there. A cluster overrides each in its topology.
- Drain: an hour honours a disruption budget as long as GKE does. The pods left are deleted with
  the machine.
- Volume detach: 10 minutes outlasts the backup or snapshot lock a VM can hold. The CSI detach
  fails while it lasts. Cluster API's k3s sample uses 5 minutes.
- Node deletion: 1 minute for a slow API server. Cluster API's own default is 10 seconds and the
  k3s sample's 30.
*/}}
{{- define "kubehenge.machineDeletion" -}}
nodeDrainTimeoutSeconds: 3600
nodeVolumeDetachTimeoutSeconds: 600
nodeDeletionTimeoutSeconds: 60
{{- end -}}

{{/*
k3s and RKE2 servers register with kubeadm's control-plane taint, so a new server takes no
workloads before the controller has looked at it; the controller takes the taint off while a
cluster has no workers.
*/}}
{{- define "kubehenge.controlPlaneTaints" -}}
nodeTaints:
  - node-role.kubernetes.io/control-plane:NoSchedule
{{- end -}}

{{/*
A ClusterClass's control-plane and bootstrap templates, which its distribution's providers validate.
Those run only while a cluster uses the class, so the controller applies the templates from this
ConfigMap once they do, rather than Helm here. Call with (dict "class" <ClusterClass name>
"namespace" <its namespace> "templates" (list (dict "apiVersion" … "kind" … "name" … "spec" <rendered
spec>) …)).
*/}}
{{- define "kubehenge.classTemplates" -}}
apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .class }}
  namespace: {{ .namespace }}
  labels:
    kubehenge.dev/class: {{ .class }}
data:
  templates.yaml: |
    {{- range $i, $t := .templates }}
    {{- if $i }}
    ---
    {{- end }}
    apiVersion: {{ $t.apiVersion }}
    kind: {{ $t.kind }}
    metadata:
      name: {{ $t.name }}
      namespace: {{ $.namespace }}
    spec:
      {{- $t.spec | nindent 6 }}
    {{- end }}
{{- end -}}

{{/*
The leader election of a control plane's controller manager and scheduler, as flag=value lines:
those of the management cluster's (management-cluster/cluster-api.tf). With their defaults (15 s,
renewed within 10 s) an etcd without a leader for that long, as a VM stalled on its Proxmox VE host
can leave it, has them exit. k3s runs both in its own process, so that takes the node's etcd member
down with them; with one control plane being replaced, etcd has two voting members, each needing
the other, and the exit on one node ends the other's quorum too, until both are back.
*/}}
{{- define "kubehenge.patientLeaseArgs" -}}
- leader-elect-lease-duration=60s
- leader-elect-renew-deadline=40s
- leader-elect-retry-period=10s
{{- end -}}

{{/*
kube-vip as a static pod on each control-plane node, holding the control-plane endpoint by ARP for
whichever node leads. Returned as the template of a JSON patch value that adds the bootstrap file.
Call with (dict "root" . "path" <static pod manifest file> "kubeconfig" <admin kubeconfig on the node>).
*/}}
{{- define "kubehenge.kubeVipFile" -}}
{{- `{{ $signed := false }}{{ with .loadBalancer }}{{ if eq .mode "bgp" }}{{ $signed = .bgp.authenticated }}{{ end }}{{ end }}` }}
path: {{ .path }}
owner: root:root
permissions: "0600"
{{- `{{ if $signed }}` }}
# The routers' password cannot go into a ClusterClass: Kubehenge's controller writes the whole
# manifest into this Secret, from the cluster's bgp credential.
contentFrom:
  secret:
    name: {{ "{{ .builtin.cluster.name }}" }}-kube-vip
    key: kube-vip.yaml
{{- `{{ else }}` }}
content: |
  apiVersion: v1
  kind: Pod
  metadata:
    name: kube-vip
    namespace: kube-system
  spec:
    hostNetwork: true
    hostAliases:
      - ip: 127.0.0.1
        hostnames: [kubernetes]
    # It reads the node's own admin kubeconfig, whose SELinux type no confined container may read,
    # as the control plane's static pods beside it do. Categories mean nothing to an unconfined
    # type, and on k3s the runtime's change into new ones is refused under no_new_privs.
    securityContext:
      seLinuxOptions:
        type: spc_t
        level: s0
    containers:
      - name: kube-vip
        image: {{ .root.Values.kubeVip }}
        imagePullPolicy: IfNotPresent
        args: [manager]
        env:
          - name: address
            value: {{ "{{ .controlPlaneEndpoint | quote }}" }}
          - name: port
            value: "6443"
          - name: vip_arp
            value: "{{ `{{ with .loadBalancer }}{{ if eq .mode "bgp" }}false{{ else }}true{{ end }}{{ else }}true{{ end }}` }}"
          {{- `{{ with .loadBalancer }}{{ if eq .mode "bgp" }}` }}
          # Announced to the routers as a route from the node that leads, from its own address.
          - name: bgp_enable
            value: "true"
          - name: bgp_routerid
            {{- `{{ with .bgp.routerID }}` }}
            value: {{ "{{ . | quote }}" }}
            {{- `{{ else }}{{ $first := "IPv4" }}{{ with $.network }}{{ with .ipFamilies }}{{ $first = index . 0 }}{{ end }}{{ end }}{{ if eq $first "IPv6" }}` }}
            # A router id is a dotted 32-bit id: node-ip.sh writes the node's IPv4 address in here.
            value: kubehenge-node-ipv4
            {{- `{{ else }}` }}
            valueFrom:
              fieldRef:
                fieldPath: status.hostIP
            {{- `{{ end }}{{ end }}` }}
          - name: bgp_as
            value: "{{ `{{ int64 .bgp.asn }}` }}"
          - name: bgp_peers
            {{- /* kube-vip reads an IPv6 router in brackets, its address holding the separator. */}}
            value: "{{ `{{ range $i, $p := .bgp.peers }}{{ if $i }},{{ end }}{{ if contains ":" $p.address }}[{{ $p.address }}]{{ else }}{{ $p.address }}{{ end }}:{{ int64 $p.asn }}::false{{ end }}` }}"
          {{- `{{ end }}{{ end }}` }}
          - name: cp_enable
            value: "true"
          - name: cp_namespace
            value: kube-system
          - name: svc_enable
            value: "false"
          # kube-vip serves its metrics without authentication, on every address by default.
          - name: prometheus_server
            value: 127.0.0.1:2112
          - name: vip_leaderelection
            value: "true"
          # kube-vip gives up on each API request after 10 s; a renew deadline of 10 s would let one
          # request hung on a stalled etcd drop the address. 25 s leaves room for a second attempt,
          # at the cost of up to 30 s before another node takes over from a dead one.
          - name: vip_leaseduration
            value: "30"
          - name: vip_renewdeadline
            value: "25"
          - name: vip_retryperiod
            value: "3"
          - name: vip_nodename
            valueFrom:
              fieldRef:
                fieldPath: spec.nodeName
        securityContext:
          capabilities:
            add: [NET_ADMIN, NET_RAW]
            drop: [ALL]
        # Without a request it would get the least CPU weight a node gives, and on a busy node
        # miss renewing the lease on the cluster's API address.
        resources:
          requests:
            cpu: 10m
            memory: 32Mi
        volumeMounts:
          - name: kubeconfig
            mountPath: /etc/kubernetes/admin.conf
            readOnly: true
    volumes:
      - name: kubeconfig
        hostPath:
          path: {{ .kubeconfig }}
          type: File
{{- `{{ end }}` }}
{{- end -}}

{{/*
The management side's HTTP(S) proxy and authorities, for the pods that download from the internet.
The Secret holds HTTP_PROXY, HTTPS_PROXY and NO_PROXY (and the lower-case spellings) while there is a
proxy, and ca.crt with the site CA and the proxy's authority. Without a proxy it holds ca.crt alone,
and proxy.caSecret names it. Go reads SSL_CERT_FILE beside the system's certificate directories, so
public hosts stay trusted. Call each with the chart's root context.
*/}}
{{- define "kubehenge.proxyEnvFrom" -}}
{{- with .Values.proxy.secret }}
envFrom:
  - secretRef:
      name: {{ . }}
{{- end }}
{{- end -}}

{{- define "kubehenge.proxmoxEnv" -}}
- name: KUBEHENGE_PROXMOX_URL
  value: {{ required "proxmox.url is required" .Values.proxmox.url | quote }}
{{- with .Values.proxmox.fallbackUrls }}
- name: KUBEHENGE_PROXMOX_FALLBACK_URLS
  value: {{ join "," . | quote }}
{{- end }}
{{- end -}}

{{- define "kubehenge.proxyEnv" -}}
{{- if .Values.proxy.ca }}
- name: SSL_CERT_FILE
  value: /etc/kubehenge/proxy/ca.crt
- name: KUBEHENGE_PROXY_CA_FILE
  value: /etc/kubehenge/proxy/ca.crt
{{- end }}
{{- end -}}

{{- define "kubehenge.proxyMount" -}}
{{- if .Values.proxy.ca }}
- name: proxy-ca
  mountPath: /etc/kubehenge/proxy
  readOnly: true
{{- end }}
{{- end -}}

{{- define "kubehenge.proxyVolume" -}}
{{- if .Values.proxy.ca }}
- name: proxy-ca
  secret:
    secretName: {{ or .Values.proxy.caSecret .Values.proxy.secret }}
    items:
      - key: ca.crt
        path: ca.crt
{{- end }}
{{- end -}}
