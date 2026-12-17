locals {
  # Talos upgrades leave the contract as it is. Changing it regenerates every node's configuration.
  talos_config_contract = "v1.14"

  talos_image = data.talos_image_factory_urls.this.urls.installer

  # Talos pulls these only with their publishers' keyless signatures: the Image Factory's builds of a
  # release differ in their bytes, so no digest of its installer stays valid.
  image_signatures = [
    { image = "factory.talos.dev/*", keyless = { issuer = "https://accounts.google.com", subject = "image-factory-signing@talos-production.iam.gserviceaccount.com" } },
    { image = "ghcr.io/siderolabs/*", keyless = { issuer = "https://accounts.google.com", subjectRegex = "^(releasemgr-svc@talos-production\\.iam\\.gserviceaccount\\.com|[^@]+@siderolabs\\.com)$" } },
    { image = "registry.k8s.io/*", keyless = { issuer = "https://accounts.google.com", subjectRegex = "^(krel-trust|promoter-summaries)@k8s-releng-prod\\.iam\\.gserviceaccount\\.com$" } },
  ]
  provider_image_signatures = [for repository in ["cluster-api-bootstrap-provider-talos", "cluster-api-control-plane-provider-talos"] : {
    image = "ghcr.io/kubehenge/${repository}"
    keyless = {
      issuer       = "https://token.actions.githubusercontent.com"
      subjectRegex = "^https://github\\.com/kubehenge/${repository}/\\.github/workflows/release\\.yaml@refs/tags/v[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.]+)?$"
    }
  }]

  patient_lease_args = {
    leader-elect-lease-duration = local.patient_leases.leaderElection.leaseDuration
    leader-elect-renew-deadline = local.patient_leases.leaderElection.renewDeadline
    leader-elect-retry-period   = local.patient_leases.leaderElection.retryPeriod
  }

  # In milliseconds. The election timeout stays ten heartbeats, as etcd's tuning guide asks.
  etcd_timing_args = {
    heartbeat-interval = "500"
    election-timeout   = "5000"
  }

  etcd_space_args = {
    quota-backend-bytes       = tostring(8 * 1024 * 1024 * 1024)
    auto-compaction-mode      = "periodic"
    auto-compaction-retention = "1h"
  }
}

resource "talos_image_factory_schematic" "this" {
  schematic = yamlencode({
    customization = {
      systemExtensions = {
        officialExtensions = ["siderolabs/qemu-guest-agent"]
      }
    }
  })
}

data "talos_image_factory_urls" "this" {
  talos_version     = local.versions.talos
  schematic_id      = talos_image_factory_schematic.this.id
  platform          = "nocloud"
  disk_image_format = "qcow2"
}

resource "talos_machine_secrets" "this" {
  talos_version = local.talos_config_contract
}

data "talos_client_configuration" "this" {
  cluster_name         = var.cluster_name
  client_configuration = talos_machine_secrets.this.client_configuration
  endpoints            = local.node_ips
  nodes                = local.node_ips
}

data "talos_machine_configuration" "node" {
  count = length(local.nodes)

  cluster_name       = var.cluster_name
  cluster_endpoint   = local.api_endpoint
  machine_type       = "controlplane"
  machine_secrets    = talos_machine_secrets.this.machine_secrets
  talos_version      = local.talos_config_contract
  kubernetes_version = local.versions.kubernetes

  # Patches apply in order: the first removes generated documents the second replaces.
  config_patches = [
    join("---\n", [
      yamlencode({ apiVersion = "v1alpha1", kind = "HostnameConfig", "$patch" = "delete" }),
      yamlencode({ apiVersion = "v1alpha1", kind = "DiscoveryServiceConfig", name = "default", "$patch" = "delete" }),
      yamlencode({ apiVersion = "v1alpha1", kind = "KubeAuditPolicyConfig", "$patch" = "delete" }),
    ]),
    join("---\n", concat([
      yamlencode({ apiVersion = "v1alpha1", kind = "HostnameConfig", hostname = local.nodes[count.index].name }),
      yamlencode({
        apiVersion   = "v1alpha1"
        kind         = "UnattendedInstallConfig"
        installer    = { image = local.talos_image }
        provisioning = { diskSelector = { match = "disk.dev_path == \"/dev/sda\"" } }
      }),
      yamlencode({
        apiVersion     = "v1alpha1"
        kind           = "KubeNetworkConfig"
        podSubnets     = local.pod_subnets
        serviceSubnets = local.service_subnets
      }),
      yamlencode({ apiVersion = "v1alpha1", kind = "KubeFlannelCNIConfig", kubeNetworkPoliciesEnabled = true }),
      # Talos refuses .machine.kubelet and .machine.nodeLabels beside this document.
      yamlencode(merge({
        apiVersion = "v1alpha1"
        kind       = "KubeNodeConfig"
        taints     = { "node-role.kubernetes.io/control-plane" = { "$patch" = "delete" } }
        labels = {
          "topology.kubernetes.io/region" = local.csi_region
        }
        }, local.has_ipv6 ? {
        nodeIP = { validSubnets = flatten(local.node_networks) }
      } : {})),
      yamlencode({ apiVersion = "v1alpha1", kind = "KubeletConfig", config = { serializeImagePulls = false, maxParallelImagePulls = 3 } }),
      yamlencode({ apiVersion = "v1alpha1", kind = "KubeControllerManagerConfig", extraArgs = local.patient_lease_args }),
      yamlencode({ apiVersion = "v1alpha1", kind = "KubeSchedulerConfig", extraArgs = local.patient_lease_args }),
      yamlencode({
        apiVersion = "v1alpha1"
        kind       = "KubeAPIServerConfig"
        extraArgs  = merge({ event-ttl = "24h" }, var.api_audit_log ? { audit-log-path = "-" } : {})
      }),
      yamlencode({
        apiVersion    = "v1alpha1"
        kind          = "KubeAuditPolicyConfig"
        configuration = yamldecode(file("${path.module}/../charts/kubehenge/files/audit-policy.yaml"))
      }),
      yamlencode({
        apiVersion = "v1alpha1"
        kind       = "LinkAliasConfig"
        name       = "lan"
        # The VM's mac_addresses come from the guest agent and start with the loopback's, so they cannot name the link.
        selector = { match = "link.driver == \"virtio_net\"" }
      }),
      yamlencode({
        apiVersion = "v1alpha1"
        kind       = "Layer2VIPConfig"
        name       = var.api_address
        link       = "lan"
      }),
      yamlencode({ apiVersion = "v1alpha1", kind = "ImageVerificationConfig", rules = concat(local.image_signatures, local.provider_image_signatures) }),
      ], [
      for registry, endpoints in var.registry_mirrors : yamlencode({
        apiVersion = "v1alpha1"
        kind       = "RegistryMirrorConfig"
        name       = registry
        endpoints  = [for e in endpoints : { url = e }]
      })
      ],
      length(var.time_servers) == 0 ? [] : [yamlencode({
        apiVersion = "v1alpha1"
        kind       = "TimeSyncConfig"
        ntp        = { servers = var.time_servers }
      })],
      local.proxy_enabled ? concat(
        [yamlencode({ machine = { env = local.proxy_talos_env } })],
        local.proxy_has_ca ? [yamlencode({ apiVersion = "v1alpha1", kind = "TrustedRootsConfig", name = "kubehenge-proxy", certificates = var.proxy.ca_bundle })] : [],
      ) : [],
      var.site_ca == "" ? [] : [yamlencode({ apiVersion = "v1alpha1", kind = "TrustedRootsConfig", name = "kubehenge-site", certificates = var.site_ca })],
      var.mtu == null ? [] : [yamlencode({ apiVersion = "v1alpha1", kind = "LinkConfig", name = "lan", mtu = var.mtu })],
      length(var.dns_servers) == 0 && length(var.search_domains) == 0 ? [] : [yamlencode(merge(
        { apiVersion = "v1alpha1", kind = "ResolverConfig" },
        length(var.dns_servers) == 0 ? {} : { nameservers = [for s in var.dns_servers : { address = s }] },
        length(var.search_domains) == 0 ? {} : { searchDomains = { domains = var.search_domains } },
      ))],
      [yamlencode({
        cluster = { etcd = merge(
          { extraArgs = merge(local.etcd_timing_args, local.etcd_space_args) },
          local.has_ipv6 ? { advertisedSubnets = local.node_networks[0] } : {},
        ) }
      })],
    )),
  ]
}

ephemeral "talos_cluster_kubeconfig" "this" {
  cluster_name    = var.cluster_name
  endpoint        = local.api_endpoint
  machine_secrets = talos_machine_secrets.this.machine_secrets
}

# One block per possible node, each waiting for the one before, so an upgrade reboots one node at a
# time whatever -parallelism the apply runs with.
module "talos_node_0" {
  source = "./modules/talos-node"

  node                  = local.nodes[0].ip
  vm_id                 = proxmox_virtual_environment_vm.node[0].id
  client_configuration  = talos_machine_secrets.this.client_configuration
  machine_configuration = data.talos_machine_configuration.node[0].machine_configuration
  image                 = local.talos_image
  drain_on_upgrade      = length(local.nodes) > 1
  kubeconfig            = ephemeral.talos_cluster_kubeconfig.this.kubeconfig_raw

  depends_on = [proxmox_virtual_environment_vm.node]
}

module "talos_node_1" {
  source = "./modules/talos-node"
  count  = length(local.nodes) > 1 ? 1 : 0

  node                  = local.nodes[1].ip
  vm_id                 = proxmox_virtual_environment_vm.node[1].id
  client_configuration  = talos_machine_secrets.this.client_configuration
  machine_configuration = data.talos_machine_configuration.node[1].machine_configuration
  image                 = local.talos_image
  drain_on_upgrade      = true
  kubeconfig            = ephemeral.talos_cluster_kubeconfig.this.kubeconfig_raw

  depends_on = [module.talos_node_0]
}

module "talos_node_2" {
  source = "./modules/talos-node"
  count  = length(local.nodes) > 2 ? 1 : 0

  node                  = local.nodes[2].ip
  vm_id                 = proxmox_virtual_environment_vm.node[2].id
  client_configuration  = talos_machine_secrets.this.client_configuration
  machine_configuration = data.talos_machine_configuration.node[2].machine_configuration
  image                 = local.talos_image
  drain_on_upgrade      = true
  kubeconfig            = ephemeral.talos_cluster_kubeconfig.this.kubeconfig_raw

  depends_on = [module.talos_node_1]
}

module "talos_node_3" {
  source = "./modules/talos-node"
  count  = length(local.nodes) > 3 ? 1 : 0

  node                  = local.nodes[3].ip
  vm_id                 = proxmox_virtual_environment_vm.node[3].id
  client_configuration  = talos_machine_secrets.this.client_configuration
  machine_configuration = data.talos_machine_configuration.node[3].machine_configuration
  image                 = local.talos_image
  drain_on_upgrade      = true
  kubeconfig            = ephemeral.talos_cluster_kubeconfig.this.kubeconfig_raw

  depends_on = [module.talos_node_2]
}

module "talos_node_4" {
  source = "./modules/talos-node"
  count  = length(local.nodes) > 4 ? 1 : 0

  node                  = local.nodes[4].ip
  vm_id                 = proxmox_virtual_environment_vm.node[4].id
  client_configuration  = talos_machine_secrets.this.client_configuration
  machine_configuration = data.talos_machine_configuration.node[4].machine_configuration
  image                 = local.talos_image
  drain_on_upgrade      = true
  kubeconfig            = ephemeral.talos_cluster_kubeconfig.this.kubeconfig_raw

  depends_on = [module.talos_node_3]
}

resource "talos_cluster" "this" {
  node                 = local.nodes[0].ip
  control_plane_nodes  = local.node_ips
  client_configuration = talos_machine_secrets.this.client_configuration
  kubernetes_version   = local.versions.kubernetes

  timeouts = {
    create = "20m"
    update = "40m"
  }

  depends_on = [module.talos_node_0, module.talos_node_1, module.talos_node_2, module.talos_node_3, module.talos_node_4]
}

data "talos_cluster_health" "this" {
  client_configuration = talos_machine_secrets.this.client_configuration
  endpoints            = local.node_ips
  control_plane_nodes  = local.node_ips

  timeouts = {
    read = "15m"
  }

  # The nodes too: a data source is read at plan time unless something it depends on directly changes,
  # and a Talos upgrade changes the nodes alone.
  depends_on = [talos_cluster.this, module.talos_node_0, module.talos_node_1, module.talos_node_2, module.talos_node_3, module.talos_node_4]
}

resource "talos_cluster_kubeconfig" "this" {
  client_configuration = talos_machine_secrets.this.client_configuration
  node                 = local.nodes[0].ip

  depends_on = [talos_cluster.this]
}
