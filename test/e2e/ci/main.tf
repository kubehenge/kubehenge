# The management cluster on the Proxmox VE test/e2e/ci/up.sh starts, one node or two. run.sh copies
# this beside its state and sets the variables.

# The API at the name up.sh gives it, which Proxmox VE's certificate lists.
variable "proxmox_endpoint" {
  type = string
}

variable "proxmox_api_token" {
  type      = string
  sensitive = true
}

variable "proxmox_ca_certificate" {
  type = string
}

# The checkout under test; OpenTofu reads it at init to find the module.
variable "repository" {
  type = string
}

# Proxmox VE HA, which the lane that joins a second node switches on.
variable "proxmox_ha" {
  type    = bool
  default = false
}

# The controller built from the tree under test, pushed to the run's registry, by digest.
variable "controller_image" {
  type = string
}

# The weekday of the scheduled template refresh, three days after the run's start: the tests start
# every run they look at themselves, and one the schedule started beside them would add builds of
# its own.
variable "refresh_weekday" {
  type = string
}

variable "node_count" {
  type    = number
  default = 1
}

# Dual-stack, IPv4 first, for a workload cluster whose API address is IPv6: Cluster API reaches it
# from the management cluster's pods, which have no IPv6 route on an IPv4-only cluster.
variable "ipv6" {
  type    = bool
  default = false
}

# With a second node (test/e2e/ci/second-node.sh), the nodes and the storage both share.
variable "proxmox_nodes" {
  type    = list(string)
  default = ["pve"]
}

variable "workload_bridges" {
  type    = list(string)
  default = ["vmbr0"]
}

variable "datastore" {
  type    = string
  default = "local"
}

variable "node_cores" {
  type    = number
  default = 4
}

variable "node_memory_mb" {
  type    = number
  default = 4096
}

variable "node_memory_min_mb" {
  type    = number
  default = null
}

variable "version_overrides" {
  type    = map(string)
  default = {}
}

variable "provider_images" {
  type    = map(string)
  default = {}
}

variable "provider_manifests" {
  type    = map(string)
  default = {}
}

# The S3 store test/e2e/workload-cluster.sh serves the clusters' backups from.
variable "backup_targets" {
  type = list(object({
    name           = string
    endpoint       = optional(string)
    bucket         = string
    region         = optional(string)
    prefix         = optional(string)
    ca_certificate = optional(string)
    checksums      = optional(bool, true)
  }))
  default = []
}

# The RKE2 and k3s releases test/e2e/ci/run.sh serves the nodes, so that none downloads from GitHub.
variable "release_mirror" {
  type = object({
    url       = optional(string, "")
    ca_bundle = optional(string, "")
  })
  default = {}
}

# The authority of a lane behind TLS inspection (test/e2e/ci/egress.sh).
variable "site_ca" {
  type    = string
  default = ""
}

# The proxy of a lane behind one, with its credentials in the url.
variable "proxy" {
  type = object({
    url       = optional(string, "")
    no_proxy  = optional(string, "")
    ca_bundle = optional(string, "")
  })
  default   = {}
  sensitive = true
}

# The time server of a lane where only the proxy leads out.
variable "time_servers" {
  type    = list(string)
  default = []
}

# The other nodes' API addresses, which the lane that joins a second node sets.
variable "proxmox_fallback_endpoints" {
  type    = list(string)
  default = []
}

variable "mtu" {
  type    = number
  default = null
}

module "management_cluster" {
  # The whole repository, as a published module source would fetch it: the module reads ../charts.
  source = "${var.repository}//management-cluster"

  proxmox_endpoint       = var.proxmox_endpoint
  proxmox_api_token      = var.proxmox_api_token
  proxmox_ca_certificate = var.proxmox_ca_certificate
  proxmox_nodes          = var.proxmox_nodes
  proxmox_ha             = var.proxmox_ha
  mtu                    = var.mtu
  workload_bridges       = var.workload_bridges

  proxmox_fallback_endpoints = var.proxmox_fallback_endpoints

  # The container's storage, a directory, and another the k3s test's cluster is on.
  image_datastore     = var.datastore
  vm_datastore        = var.datastore
  bootstrap_datastore = var.datastore
  workload_datastores = distinct([var.datastore, "local", "own"])

  ip_families         = var.ipv6 ? ["IPv4", "IPv6"] : ["IPv4"]
  node_addresses      = [for i in range(var.node_count) : "172.20.99.${11 + i}/24"]
  node_addresses_ipv6 = var.ipv6 ? [for i in range(var.node_count) : "fd99:20:99::${11 + i}/64"] : []
  gateway_ipv6        = var.ipv6 ? "fd99:20:99::1" : null
  node_cores          = var.node_cores
  node_memory_mb      = var.node_memory_mb
  node_memory_min_mb  = var.node_memory_min_mb
  # The runner's guests have more vCPUs than it has CPUs, more contention than a real host sees
  # (docs/testing.md).
  node_cpu_units = 1000
  # As the templates', test/e2e/ci/run.sh.
  cpu_type = "host"

  version_overrides  = var.version_overrides
  provider_images    = var.provider_images
  provider_manifests = var.provider_manifests
  backup_targets     = var.backup_targets
  release_mirror     = var.release_mirror
  site_ca            = var.site_ca
  proxy              = var.proxy
  time_servers       = var.time_servers
  # test/e2e/workload-cluster.sh restores each cluster's etcd through the guest agent.
  etcd_restore = true
  # The RKE2 and k3s tests hold their upgrade's first new server out long enough to see the roll
  # reported as stalled, and test/e2e/workload-cluster.sh holds a deletion up as long.
  watch = { stall_minutes = 2 }

  api_address = "172.20.99.10"
  gateway     = "172.20.99.1"
  dns_servers = var.ipv6 ? ["172.20.99.1", "fd99:20:99::1"] : ["172.20.99.1"]

  # The controller and Kubehenge's provider builds are pushed under their ghcr.io paths; everything
  # else falls through to ghcr.io.
  registry_mirrors = { "ghcr.io" = ["http://172.21.99.3:5000"] }
  controller_image = var.controller_image

  # No soak, so that the node image test sees a cluster move to a build as soon as it is made.
  template_refresh = {
    weekday        = var.refresh_weekday
    soak_hours     = 0
    creator_builds = true
  }

  # The k3s test's cluster is created in it with the interface's account (test/e2e/ci/run.sh).
  extra_cluster_namespaces = ["e2e-team"]

  # Checked by the workload cluster tests: the k3s test's cluster, in one of the interface's
  # namespaces, gets the sign-in identities, and the others' clusters, in namespaces of their own, do
  # not.
  headlamp_sign_in = true
}

output "kubeconfig" {
  value     = module.management_cluster.kubeconfig
  sensitive = true
}

output "talosconfig" {
  value     = module.management_cluster.talosconfig
  sensitive = true
}

output "proxmox_objects" {
  value = module.management_cluster.proxmox_objects
}
