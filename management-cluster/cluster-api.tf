locals {
  kubehenge_namespace = "kubehenge-system"
  capmox_namespace    = "proxmox-infrastructure-system"

  # The Proxmox VE provider's token secret; the token ID is the part before it.
  cluster_api_token_secret = reverse(split("=", proxmox_user_token.cluster_api.value))[0]

  controller_secret = { name = "kubehenge-proxmox", namespace = local.kubehenge_namespace }
  builder_secret    = { name = "kubehenge-template-builder", namespace = local.kubehenge_namespace }
  # The chart's token Jobs, which alone get these, take them as <controller secret>-ha and -restore.
  ha_secret      = { name = "${local.controller_secret.name}-ha", namespace = local.kubehenge_namespace }
  restore_secret = { name = "${local.controller_secret.name}-restore", namespace = local.kubehenge_namespace }

  # The Helm provider upgrades a release only when its chart's version or its values change. Each
  # release gets the digest of the files Helm packages from its chart, so a changed chart is
  # upgraded whatever its version says.
  chart_digests = { for name, dir in {
    kubehenge             = "${path.module}/../charts/kubehenge"
    cluster_api_providers = "${path.module}/charts/cluster-api-providers"
    proxy                 = "${path.module}/charts/proxy"
    storage               = "${path.module}/charts/storage"
    } : name => sha256(join("\n", [
      for f in sort(fileset(dir, "{Chart.yaml,values.yaml,values.schema.json,templates/**,files/**}")) : "${f} ${filesha256("${dir}/${f}")}"
  ])) }

  capi_operator_chart = "${path.module}/charts/cluster-api-operator-${trimprefix(local.capi_operator.chart, "v")}.tgz"

  # The providers' release runs it too, for its hooks, before the controller's chart is installed.
  # A release's chart names the image it was released with, by digest; a checkout's names none.
  controller_image = var.controller_image != null ? var.controller_image : yamldecode(file("${path.module}/../charts/kubehenge/values.yaml")).image

  cluster_api_variables = {
    name      = "cluster-api-variables"
    namespace = local.kubehenge_namespace
    # Runtime SDK: Kubehenge's controller holds new clusters until their Proxmox VE objects exist.
    data = { CLUSTER_TOPOLOGY = "true", EXP_RUNTIME_SDK = "true" }
  }
  capmox_variables = {
    name      = "capmox-variables"
    namespace = local.capmox_namespace
    data = {
      PROXMOX_URL     = local.pve_relay ? "http://127.0.0.1:8006" : var.proxmox_endpoint
      PROXMOX_TOKEN   = proxmox_user_token.cluster_api.id
      ClusterTopology = "true"
    }
  }

  # A provider's variables change its pods without changing the provider object, so the release's
  # wait for the providers would pass against pods still running the old ones. Each provider that
  # takes variables carries a hash of them, which turns a change into a new generation to wait for.
  # A hash of the token secret reveals nothing about it.
  config_hash = {
    (local.cluster_api_variables.name) = sha256(jsonencode(local.cluster_api_variables.data))
    (local.capmox_variables.name)      = nonsensitive(sha256(jsonencode([local.capmox_variables.data, local.cluster_api_token_secret, var.proxmox_ca_certificate, var.proxmox_insecure, var.proxmox_fallback_endpoints])))
  }
  config_hash_patch = { for name, hash in local.config_hash : name => {
    target = { kind = "Deployment" }
    patch  = yamlencode({ spec = { template = { metadata = { annotations = { "kubehenge.dev/config-hash" = hash } } } } })
  } }
  # The controller reads the CA and its token once, so a change in either rolls it.
  controller_trust_hash = nonsensitive(sha256(jsonencode([var.proxmox_ca_certificate, proxmox_user_token.provisioner.value])))
  cluster_api_config    = { name = local.cluster_api_variables.name, namespace = local.cluster_api_variables.namespace }
  capmox_config         = { name = local.capmox_variables.name, namespace = local.capmox_variables.namespace }

  # Upstream defaults to skipping certificate verification; this turns it on against the given CA,
  # unless proxmox_insecure says otherwise.
  #
  # With fallback addresses, Kubehenge's relay runs beside capmox and passes its calls on, moving to
  # another node's address when one is down. capmox takes only one address, and it names the relay.
  capmox_verify_tls = concat([
    { op = "add", path = "/spec/template/spec/containers/0/args/-", value = "--proxmox-insecure=${var.proxmox_insecure}" },
    { op = "add", path = "/spec/template/spec/containers/0/args/-", value = "--proxmox-root-cert-file=/etc/proxmox-ca/ca.crt" },
    { op = "add", path = "/spec/template/spec/containers/0/volumeMounts/-", value = { name = "proxmox-ca", mountPath = "/etc/proxmox-ca", readOnly = true } },
    { op = "add", path = "/spec/template/spec/volumes/-", value = { name = "proxmox-ca", secret = { secretName = "proxmox-ca" } } },
    ], local.pve_relay ? [
    { op = "add", path = "/spec/template/spec/initContainers", value = [local.pve_relay_container] },
  ] : [])

  # The relay is a native sidecar, which starts before the pod's own containers and runs as long as
  # they do. It reads the Proxmox VE CA from the volume the pod mounts it from, and holds no token.
  pve_relay = length(var.proxmox_fallback_endpoints) > 0
  pve_relay_container = {
    name          = "kubehenge-pve-relay"
    image         = local.controller_image
    restartPolicy = "Always"
    args = [
      "pve-proxy",
      "--listen=127.0.0.1:8006",
      "--proxmox-url=${var.proxmox_endpoint}",
      "--proxmox-ca=/etc/proxmox-ca/ca.crt",
      "--proxmox-insecure=${var.proxmox_insecure}",
      "--proxmox-fallback-urls=${join(",", var.proxmox_fallback_endpoints)}",
    ]
    resources       = { requests = { cpu = "10m", memory = "32Mi" } }
    securityContext = { allowPrivilegeEscalation = false, readOnlyRootFilesystem = true, capabilities = { drop = ["ALL"] } }
    volumeMounts    = [{ name = "proxmox-ca", mountPath = "/etc/proxmox-ca", readOnly = true }]
  }

  # Kubehenge's build of capmox takes spec.cloudInitStorage, which the release's CRDs, the ones the
  # operator installs, lack: the API server would drop it from every machine template.
  capmox_cloud_init_storage_crds = [for crd in [
    { name = "proxmoxmachines", path = "/spec/versions/1/schema/openAPIV3Schema/properties/spec/properties" },
    { name = "proxmoxmachinetemplates", path = "/spec/versions/1/schema/openAPIV3Schema/properties/spec/properties/template/properties/spec/properties" },
    ] : {
    target = { kind = "CustomResourceDefinition", name = "${crd.name}.infrastructure.cluster.x-k8s.io" }
    patch = yamlencode([{ op = "add", path = "${crd.path}/cloudInitStorage", value = {
      type        = "string"
      minLength   = 1
      description = "The storage the cloud-init ISO is uploaded to."
    } }])
  }]

  # A distribution's providers run only while a cluster uses it: Kubehenge's controller scales their
  # Deployments between none and one. The operator applies the manifests again whenever it looks at
  # a provider, so the replica count comes out of them, or each look would start them again.
  replicas_left_to_scaling = { target = { kind = "Deployment" }, patch = yamlencode({ spec = { replicas = null } }) }

  # Cluster API's leases (15 s, renewed within 10 s) are shorter than the API server can stall
  # while Proxmox VE clones a disk on the management cluster's own storage; a controller that
  # misses its renewal exits, and its webhooks refuse requests until it is back. These are the
  # timings of Kubehenge's own controller, also given to the operator, kube-controller-manager and
  # kube-scheduler. The k3s and in-cluster IPAM providers take no such flags. The lease names stay
  # empty, or the operator would pass a flag the providers lack.
  patient_leases = { leaderElection = {
    leaderElect       = true
    leaseDuration     = "60s"
    renewDeadline     = "40s"
    retryPeriod       = "10s"
    resourceLock      = ""
    resourceName      = ""
    resourceNamespace = ""
  } }

  # A 1 s probe on a busy host restarts Cluster API's only replica after three misses, and its
  # webhooks then refuse every change until it is back. These are the probe timings of Kubehenge's
  # own controller. An operation list, as a merge patch would replace the whole containers list. The
  # k3s providers have no probes to add to.
  patient_probes = { target = { kind = "Deployment" }, patch = yamlencode([
    { op = "add", path = "/spec/template/spec/containers/0/livenessProbe/timeoutSeconds", value = 5 },
    { op = "add", path = "/spec/template/spec/containers/0/livenessProbe/failureThreshold", value = 6 },
    { op = "add", path = "/spec/template/spec/containers/0/readinessProbe/timeoutSeconds", value = 5 },
  ]) }

  # The providers Kubehenge's ClusterClasses use, and no others; each gets only the variables it
  # uses.
  provider_specs = [
    { kind = "CoreProvider", name = "cluster-api", namespace = "capi-system", spec = {
      version      = local.versions.cluster_api
      configSecret = local.cluster_api_config
      patches      = [local.config_hash_patch[local.cluster_api_config.name], local.patient_probes]
      manager      = local.patient_leases
    } },
    { kind = "BootstrapProvider", name = "kubeadm", namespace = "kubeadm-bootstrap-system", spec = {
      version = local.versions.cluster_api
      patches = [local.replicas_left_to_scaling, local.patient_probes]
      manager = local.patient_leases
    } },
    { kind = "BootstrapProvider", name = "rke2", namespace = "rke2-bootstrap-system", spec = {
      version = local.versions.rke2
      patches = [local.replicas_left_to_scaling, local.patient_probes]
      manager = local.patient_leases
    } },
    { kind = "BootstrapProvider", name = "k3s", namespace = "k3s-bootstrap-system", spec = {
      version = local.versions.k3s
      patches = [local.replicas_left_to_scaling]
    } },
    { kind = "ControlPlaneProvider", name = "kubeadm", namespace = "kubeadm-control-plane-system", spec = {
      version      = local.versions.cluster_api
      configSecret = local.cluster_api_config
      patches      = [local.config_hash_patch[local.cluster_api_config.name], local.replicas_left_to_scaling, local.patient_probes]
      manager      = local.patient_leases
    } },
    { kind = "ControlPlaneProvider", name = "rke2", namespace = "rke2-control-plane-system", spec = {
      version = local.versions.rke2
      patches = [local.replicas_left_to_scaling, local.patient_probes]
      manager = local.patient_leases
    } },
    # The k3s provider looks again at an etcd member it could not reach only at its next sync, by
    # default after 10 minutes. The interface warns after two.
    { kind = "ControlPlaneProvider", name = "k3s", namespace = "k3s-control-plane-system", spec = {
      version = local.versions.k3s
      patches = [local.replicas_left_to_scaling]
      manager = { syncPeriod = "90s" }
    } },
    # Talos's providers take no lease flags either: only --enable-leader-election.
    { kind = "BootstrapProvider", name = "talos", namespace = "talos-bootstrap-system", spec = {
      version = local.versions.talos_bootstrap
      patches = [local.replicas_left_to_scaling, local.patient_probes]
    } },
    { kind = "ControlPlaneProvider", name = "talos", namespace = "talos-control-plane-system", spec = {
      version = local.versions.talos_control_plane
      patches = [local.replicas_left_to_scaling, local.patient_probes]
    } },
    { kind = "InfrastructureProvider", name = "proxmox", namespace = local.capmox_namespace, spec = {
      version      = local.versions.capmox
      configSecret = local.capmox_config
      patches = concat([
        {
          target = { kind = "Deployment", name = "capmox-controller-manager" }
          patch  = yamlencode(local.capmox_verify_tls)
        },
        local.config_hash_patch[local.capmox_config.name],
        local.patient_probes,
      ], local.versions.capmox == local.capmox_build.release ? local.capmox_cloud_init_storage_crds : [])
      manager = local.patient_leases
    } },
    { kind = "IPAMProvider", name = "in-cluster", namespace = "in-cluster-ipam-system", spec = { version = local.versions.ipam_in_cluster, patches = [local.patient_probes] } },
    { kind = "AddonProvider", name = "helm", namespace = "helm-addon-system", spec = {
      version = local.versions.helm_addon
      patches = concat([local.patient_probes], local.addon_secret_on ? [local.proxy_addon_annotation_patch] : [], local.addon_has_ca ? local.proxy_addon_ca_patches : [])
      manager = local.patient_leases
    } },
  ]
  # Each of Kubehenge's ClusterClasses and the namespaces of the providers only its clusters use.
  class_provider_namespaces = { for d in ["kubeadm", "rke2", "k3s", "talos"] : "kubehenge-${d}" => sort([
    for p in local.provider_specs : p.namespace if p.name == d
  ]) }

  # Each provider's request, near what it holds, in place of its manifests' resources: some carry
  # none, which leaves a controller BestEffort, the first a memory-short node kills, and Cluster
  # API's core is the one every cluster depends on; Talos's ask for twice what they hold, and every
  # provider starts at installation, whether a cluster uses it or not, so they must fit beside each
  # other on one node. No limits, which some manifests set: a controller that grows while it syncs
  # must not be killed for it.
  memory_requests = {
    "CoreProvider/cluster-api"       = "128Mi"
    "BootstrapProvider/kubeadm"      = "64Mi"
    "BootstrapProvider/rke2"         = "64Mi"
    "BootstrapProvider/k3s"          = "64Mi"
    "BootstrapProvider/talos"        = "64Mi"
    "ControlPlaneProvider/kubeadm"   = "64Mi"
    "ControlPlaneProvider/rke2"      = "64Mi"
    "ControlPlaneProvider/k3s"       = "64Mi"
    "ControlPlaneProvider/talos"     = "64Mi"
    "InfrastructureProvider/proxmox" = "64Mi"
    "IPAMProvider/in-cluster"        = "64Mi"
    "AddonProvider/helm"             = "64Mi"
  }

  # The component of the tested set each provider comes with.
  provider_components = {
    "CoreProvider/cluster-api"       = "cluster_api"
    "BootstrapProvider/kubeadm"      = "cluster_api"
    "BootstrapProvider/rke2"         = "rke2"
    "BootstrapProvider/k3s"          = "k3s"
    "ControlPlaneProvider/kubeadm"   = "cluster_api"
    "ControlPlaneProvider/rke2"      = "rke2"
    "ControlPlaneProvider/k3s"       = "k3s"
    "BootstrapProvider/talos"        = "talos_bootstrap"
    "ControlPlaneProvider/talos"     = "talos_control_plane"
    "InfrastructureProvider/proxmox" = "capmox"
    "IPAMProvider/in-cluster"        = "ipam_in_cluster"
    "AddonProvider/helm"             = "helm_addon"
  }
  components_files = {
    CoreProvider           = "core-components.yaml"
    BootstrapProvider      = "bootstrap-components.yaml"
    ControlPlaneProvider   = "control-plane-components.yaml"
    InfrastructureProvider = "infrastructure-components.yaml"
    IPAMProvider           = "ipam-components.yaml"
    AddonProvider          = "addon-components.yaml"
  }
  manifest_digests = merge(local.tested_manifests, var.provider_manifests)
  # Each provider's files by their address under https://github.com/, as the digests are keyed.
  manifest_paths = { for p in local.provider_specs : "${p.kind}/${p.name}" => {
    for role, file in { metadata = "metadata.yaml", components = local.components_files[p.kind] } :
    role => "${local.provider_repositories[local.provider_components["${p.kind}/${p.name}"]]}/releases/download/${p.spec.version}/${file}"
  } }
  missing_manifests = sort(distinct([for path in flatten([for files in values(local.manifest_paths) : values(files)]) : path if !contains(keys(local.manifest_digests), path)]))

  # A provider's image by digest: one given, Kubehenge's build while it applies, or the tested one at
  # the tested version; null when none of these is.
  provider_images = { for key, component in local.provider_components : key => (
    contains(keys(var.provider_images), key) ? var.provider_images[key] :
    key == "InfrastructureProvider/proxmox" && local.versions.capmox == local.capmox_build.release ? local.capmox_build.image :
    key == "AddonProvider/helm" && local.versions.helm_addon == local.helm_addon_build.release ? local.helm_addon_build.image :
    local.versions[component] == local.tested_versions[component] ? local.tested_provider_images[key] : null
  ) }
  missing_images = sort([for key, image in local.provider_images : key if image == null])

  # Only the Add-on Provider for Helm downloads on its own, the charts clusters ask for. It takes the
  # proxy from the Secret beside it. The operator's container list has no volumes, so the authority
  # arrives through patches of the Deployment. The operator applies a map patch as a JSON merge patch,
  # which replaces lists whole: one holding the containers or volumes would drop the image and the
  # webhook's certificate, and the API server refuses the Deployment. So the annotation goes in a map
  # patch and the volume and its mount in an operation list.
  proxy_addon_ca_dir = "/etc/kubehenge/proxy"
  proxy_addon_annotation_patch = { target = { kind = "Deployment" }, patch = yamlencode({ spec = { template = { metadata = { annotations = merge(
    local.addon_has_ca ? { (local.trusted_ca_annotation) = sha256(local.addon_ca) } : {},
    local.proxy_enabled ? { (local.proxy_annotation) = local.proxy_hash } : {},
  ) } } } }) }
  proxy_addon_ca_patches = [
    { target = { kind = "Deployment" }, patch = yamlencode([
      { op = "add", path = "/spec/template/spec/volumes/-", value = { name = "proxy-ca", secret = { secretName = local.proxy_addon_secret_name, items = [{ key = "ca.crt", path = "ca.crt" }] } } },
      { op = "add", path = "/spec/template/spec/containers/0/volumeMounts/-", value = { name = "proxy-ca", mountPath = local.proxy_addon_ca_dir, readOnly = true } },
    ]) },
  ]

  # Every Cluster API provider names its controller container "manager".
  provider_containers = { for p in local.provider_specs : "${p.kind}/${p.name}" => merge({
    name      = "manager"
    imageUrl  = local.provider_images["${p.kind}/${p.name}"]
    resources = { requests = { cpu = "10m", memory = local.memory_requests["${p.kind}/${p.name}"] } }
    },
    local.addon_secret_on && p.kind == "AddonProvider" ? {
      env = concat(
        local.proxy_enabled ? [for k in ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"] : {
          name      = k
          valueFrom = { secretKeyRef = { name = local.proxy_addon_secret_name, key = k } }
        }] : [],
        local.addon_has_ca ? [{ name = "SSL_CERT_FILE", value = "${local.proxy_addon_ca_dir}/ca.crt" }] : [],
      )
    } : {},
  ) }
  # The operator installs each provider from the ConfigMap the providers chart's hook stores its
  # checked files in, not from the release.
  providers = [for p in local.provider_specs : merge(p, {
    spec = merge(p.spec, {
      fetchConfig = { selector = { matchLabels = {
        "kubehenge.dev/provider-manifests"  = lower("${p.kind}-${p.name}")
        "provider.cluster.x-k8s.io/version" = p.spec.version
      } } }
      deployment = { containers = [local.provider_containers["${p.kind}/${p.name}"]] }
    })
    # A file without a digest stops the release in its precondition before this is used.
    manifests = { for role, path in local.manifest_paths["${p.kind}/${p.name}"] :
    role => "https://github.com/${path}@sha256:${lookup(local.manifest_digests, path, "none")}" }
  })]
}

resource "helm_release" "cert_manager" {
  name             = "cert-manager"
  namespace        = "cert-manager"
  create_namespace = true
  # Pulled by its digest, which Helm checks the version's tag against.
  repository = "oci://quay.io/jetstack/charts"
  chart      = "cert-manager@sha256:${split("@sha256:", local.cert_manager.chart)[1]}"
  version    = split("@sha256:", local.cert_manager.chart)[0]
  # An install that fails, as one etcd timeout makes it do, leaves a failed release the state does
  # not hold. The next apply then installs over it rather than stopping on the name in use. Every
  # release of the module does the same. Helm keeps every older version as a Secret unless capped.
  replace     = true
  max_history = 10
  wait        = true
  # Helm's 300 seconds are short for images pulled through a mirror or a slow uplink and verified.
  timeout = 900

  # The chart sets no requests, which leaves cert-manager BestEffort; see memory_requests. Each image
  # is named by its tag and digest, which the chart puts after the repository.
  values = [yamlencode({
    crds            = { enabled = true }
    image           = { tag = local.cert_manager.images.controller }
    resources       = { requests = { cpu = "10m", memory = "64Mi" } }
    cainjector      = { image = { tag = local.cert_manager.images.cainjector }, resources = { requests = { cpu = "10m", memory = "64Mi" } } }
    webhook         = { image = { tag = local.cert_manager.images.webhook }, resources = { requests = { cpu = "10m", memory = "32Mi" } } }
    startupapicheck = { image = { tag = local.cert_manager.images.startupapicheck } }
    acmesolver      = { image = { tag = local.cert_manager.images.acmesolver } }
  })]

  depends_on = [data.talos_cluster_health.this]
}

# The operator alone; the providers are a release of their own so that a destroy removes them first.
# Its chart is the archive beside the module, checked against its SHA-256 before Helm reads it.
resource "helm_release" "cluster_api_operator" {
  name             = "cluster-api-operator"
  namespace        = "capi-operator-system"
  create_namespace = true
  chart            = local.capi_operator_chart
  replace          = true
  max_history      = 10
  wait             = true
  timeout          = 900

  values = [yamlencode(merge({
    image = { manager = { tag = local.capi_operator.image } }
    # A CPU limit throttles the manager until its liveness probe restarts it on a loaded node. Helm
    # drops the chart's value for a null.
    resources         = { manager = { limits = { cpu = null } } }
    watchConfigSecret = true
    # The providers chart stores each provider's manifests in a ConfigMap only after Helm has changed
    # the provider, so the operator's first tries find none and back off. Without this watch it looks
    # again only when its backoff or ten-minute resync comes round, which can outlast the hook's wait.
    watchConfigMap = true
    # The chart starts a pprof endpoint by default; nothing here profiles the operator.
    profilerAddress = ""
    # Kubernetes' restricted Pod Security level, which the chart leaves unset.
    securityContext = { runAsNonRoot = true, seccompProfile = { type = "RuntimeDefault" } }
    containerSecurityContext = {
      manager = { allowPrivilegeEscalation = false, capabilities = { drop = ["ALL"] } }
    }
    leaderElection = {
      enabled       = true
      leaseDuration = local.patient_leases.leaderElection.leaseDuration
      renewDeadline = local.patient_leases.leaderElection.renewDeadline
      retryPeriod   = local.patient_leases.leaderElection.retryPeriod
    }
    },
    local.capi_operator_proxy_values,
  ))]

  lifecycle {
    precondition {
      condition     = try(filesha256(local.capi_operator_chart), "") == local.capi_operator.chart_sha256
      error_message = "${local.capi_operator_chart} is missing or not the archive of the Cluster API operator's chart ${local.capi_operator.chart}: a release carries it, and a checkout fetches it with make capi-operator-chart."
    }
  }

  depends_on = [helm_release.cert_manager, helm_release.proxy_operator]
}

resource "helm_release" "cluster_api_providers" {
  name = "cluster-api-providers"
  # Helm records the release before creating the chart's namespaces, so it lives in the operator's.
  namespace   = helm_release.cluster_api_operator.namespace
  chart       = "${path.module}/charts/cluster-api-providers"
  replace     = true
  max_history = 10
  wait        = true
  # Past the deadline of each of the chart's hook Jobs, so that a Job fails with its own words.
  timeout = 2700

  values = [yamlencode(merge({
    chartDigest = local.chart_digests.cluster_api_providers
    namespaces  = distinct(concat([local.kubehenge_namespace], [for p in local.providers : p.namespace]))
    providers   = local.providers
    image       = local.controller_image
    secrets = merge(
      {
        (local.cluster_api_variables.name) = { namespace = local.cluster_api_variables.namespace, data = local.cluster_api_variables.data }
        (local.capmox_variables.name)      = { namespace = local.capmox_variables.namespace, data = local.capmox_variables.data }
        (local.controller_secret.name) = {
          namespace = local.controller_secret.namespace
          data      = { "ca.crt" = var.proxmox_ca_certificate }
        }
        proxmox-ca = {
          namespace = local.capmox_namespace
          data      = { "ca.crt" = var.proxmox_ca_certificate }
        }
      },
      local.template_builder.enabled ? { (local.builder_secret.name) = { namespace = local.builder_secret.namespace, data = {} } } : {},
      var.proxmox_ha ? { (local.ha_secret.name) = { namespace = local.ha_secret.namespace, data = {} } } : {},
      var.etcd_restore ? { (local.restore_secret.name) = { namespace = local.restore_secret.namespace, data = {} } } : {},
      # The controller's and the template builds' pods, and the Add-on Provider for Helm, each in
      # its own namespace. The operator's is the proxy release's.
      local.outbound_secret_on ? { (local.proxy_secret_name) = { namespace = local.kubehenge_namespace, data = local.proxy_secret_plain } } : {},
      local.addon_secret_on ? { (local.proxy_addon_secret_name) = { namespace = local.addon_namespace, data = local.addon_secret_plain } } : {},
    )
    },
    local.outbound_secret_on ? { proxy = local.proxy_chart } : {},
  ))]

  set_sensitive = concat(local.proxy_enabled ? flatten([for name, ns in local.proxy_secrets : [
    for k, v in local.proxy_secret_encoded : {
      name  = "secrets.${name}.encodedData.${k}"
      value = v
      type  = "string"
    }
    ]]) : [], [
    {
      name  = "secrets.${local.capmox_variables.name}.data.PROXMOX_SECRET"
      value = local.cluster_api_token_secret
      type  = "string"
    },
    {
      name  = "secrets.${local.controller_secret.name}.data.token"
      value = proxmox_user_token.provisioner.value
      type  = "string"
    },
    ], [for t in proxmox_user_token.ha : {
      name  = "secrets.${local.ha_secret.name}.data.token"
      value = t.value
      type  = "string"
      }], [for t in proxmox_user_token.template_builder : {
      name  = "secrets.${local.builder_secret.name}.data.token"
      value = t.value
      type  = "string"
      }], [for t in proxmox_user_token.etcd_restore : {
      name  = "secrets.${local.restore_secret.name}.data.token"
      value = t.value
      type  = "string"
  }])

  lifecycle {
    precondition {
      condition     = local.controller_image != ""
      error_message = "no controller image: a release's chart names its own, and a checkout's needs controller_image."
    }
    precondition {
      condition     = length(local.missing_manifests) == 0
      error_message = "no digest for ${join(", ", local.missing_manifests)}: a version held back needs its files' SHA-256 in provider_manifests."
    }
    precondition {
      condition     = length(local.missing_images) == 0
      error_message = "no image for ${join(", ", local.missing_images)}: a version held back needs its image by digest in provider_images."
    }
  }

  depends_on = [helm_release.cluster_api_operator]
}

locals {
  # Whether each repository host the charts come from serves OCI charts, whose digests name manifests,
  # or a chart repository, whose digests name archives. A mirror serves the same kind.
  pinned_chart_repositories = distinct([
    for a in values(yamldecode(file("${path.module}/../charts/kubehenge/values.yaml")).addons) : a.repository if try(a.repository, "") != ""
  ])
  pinned_chart_hosts = { for host in distinct([for r in local.pinned_chart_repositories : regex("^[a-z]+://([^/]+)", r)[0]]) :
    host => anytrue([for r in local.pinned_chart_repositories : startswith(r, "oci://") && regex("^[a-z]+://([^/]+)", r)[0] == host])
  }
  chart_mirror_problems = concat(
    [for host in sort(keys(var.chart_repositories.mirrors)) : "no chart comes from ${host}" if !contains(keys(local.pinned_chart_hosts), host)],
    [for host, url in var.chart_repositories.mirrors : "the mirror of ${host} has to be ${local.pinned_chart_hosts[host] ? "an oci://" : "an http(s)://"} address" if contains(keys(local.pinned_chart_hosts), host) && startswith(url, "oci://") != local.pinned_chart_hosts[host]],
  )
}

resource "helm_release" "kubehenge" {
  name        = "kubehenge"
  namespace   = local.kubehenge_namespace
  chart       = "${path.module}/../charts/kubehenge"
  replace     = true
  max_history = 10
  wait        = true
  timeout     = 900

  lifecycle {
    precondition {
      condition     = length(local.chart_mirror_problems) == 0
      error_message = "chart_repositories.mirrors: ${join("; ", local.chart_mirror_problems)}. The hosts are ${join(", ", sort(keys(local.pinned_chart_hosts)))}."
    }
  }

  values = [yamlencode(merge(
    {
      chartDigest        = local.chart_digests.kubehenge
      workloadPool       = proxmox_virtual_environment_pool.workload.pool_id
      providerNamespaces = local.class_provider_namespaces
      managementEndpoint = local.api_endpoint
      # A workload cluster's firewall accepts the management cluster's traffic, which leaves from
      # the nodes' addresses. The appliance records its own, which change on DHCP renewal.
      managementAddresses = [for a in concat(var.node_addresses, var.node_addresses_ipv6) : split("/", a)[0]]
      # No cluster on this network may take the nodes', the API's or the appliance's address.
      # A VNet goes by its name, as in the clusters' network variable.
      managementNetwork = {
        bridge = local.bridges[var.bridge].name
        vlan   = coalesce(var.vlan_id, 0)
        nodes  = merge([for n in local.nodes : { for a in compact([n.address_ipv4, n.address_ipv6]) : split("/", a)[0] => n.name }]...)
      }
      talos = { imageSignatures = local.image_signatures }
      watch = { stallMinutes = var.watch.stall_minutes }
      interface = {
        extraNamespaces = var.extra_cluster_namespaces
        offerHARules    = var.offer_ha_rules
        headlampSignIn  = var.headlamp_sign_in
        headlampActions = var.headlamp_actions
        apiAuditLog     = var.api_audit_log
      }
      clusters = {
        storages = var.workload_datastores
        bridges  = [for b in var.workload_bridges : local.bridges[b].name]
        # The access-control paths of the same bridges, which the controller's token is tested on.
        bridgePaths = [for b in var.workload_bridges : local.bridges[b].acl]
      }
      proxmox = {
        url              = var.proxmox_endpoint
        fallbackUrls     = var.proxmox_fallback_endpoints
        insecure         = var.proxmox_insecure
        secret           = local.controller_secret.name
        capmoxSecret     = "${local.capmox_variables.namespace}/${local.capmox_variables.name}"
        trustHash        = local.controller_trust_hash
        bootstrapStorage = var.bootstrap_datastore
        clusterGroup     = proxmox_virtual_environment_group.clusters.group_id
        clusterRole      = proxmox_virtual_environment_role.cluster_vms.role_id
        ha               = var.proxmox_ha
        etcdRestore      = var.etcd_restore
        bootLogs         = var.node_boot_logs
        sysAuditGroup    = var.cluster_sys_audit ? proxmox_virtual_environment_group.clusters_audit[0].group_id : ""
      }
      templateRefresh = {
        enabled        = local.template_builder.enabled
        weekday        = var.template_refresh.weekday
        time           = var.template_refresh.time
        timeZone       = var.template_refresh.time_zone
        soakHours      = var.template_refresh.soak_hours
        secret         = local.builder_secret.name
        node           = local.template_builder.node
        storage        = local.template_builder.storage
        importStorage  = local.template_builder.import
        isoStorage     = local.template_builder.iso
        pool           = proxmox_virtual_environment_pool.templates.pool_id
        creatorBuilds  = var.template_refresh.creator_builds
        kubeadmPatches = var.template_refresh.kubeadm_patches
      }
      clusterOIDC = [for p in var.cluster_oidc : merge(
        {
          issuerURL      = p.issuer_url
          clientID       = p.client_id
          usernameClaim  = p.username_claim
          usernamePrefix = p.username_prefix
          groupsClaim    = p.groups_claim
          groupsPrefix   = p.groups_prefix
          scopes         = p.scopes
        },
        p.certificate_authority == null ? {} : { certificateAuthority = p.certificate_authority },
        p.public_issuer ? { publicIssuer = true } : {},
      )]
      backupTargets = [for t in var.backup_targets : merge(
        { name = t.name, bucket = t.bucket, checksums = t.checksums },
        t.endpoint == null ? {} : { endpoint = t.endpoint },
        t.region == null ? {} : { region = t.region },
        t.prefix == null ? {} : { prefix = t.prefix },
        t.ca_certificate == null ? {} : { caCertificate = t.ca_certificate },
        t.no_sse_c ? { noSSEC = true } : {},
        t.allow_http ? { allowHTTP = true } : {},
      )]
    },
    { image = local.controller_image },
    var.time_zone != "" ? { timeZone = var.time_zone } : {},
    var.workload_vm_id_range == null ? {} : { vmIDRange = var.workload_vm_id_range },
    var.site_ca != "" ? { siteCA = var.site_ca } : {},
    local.outbound_secret_on ? { proxy = merge(local.proxy_chart, local.proxy_cluster_default, local.proxy_enabled ? { hash = local.proxy_hash } : {}) } : {},
    length(var.chart_repositories.mirrors) > 0 ? { chartMirrors = var.chart_repositories.mirrors } : {},
    var.release_mirror.url != "" ? { releaseMirror = { url = var.release_mirror.url, caBundle = var.release_mirror.ca_bundle } } : {},
  ))]

  depends_on = [helm_release.cluster_api_providers, proxmox_acl.provisioner, proxmox_acl.ha, proxmox_acl.template_builder, proxmox_acl.etcd_restore]
}
