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

variable "repository" {
  type = string
}

variable "proxmox_ha" {
  type    = bool
  default = false
}

variable "controller_image" {
  type = string
}

variable "refresh_weekday" {
  type = string
}

variable "node_count" {
  type    = number
  default = 1
}

# Cluster API reaches an IPv6 API address from the management cluster's pods, which have no IPv6
# route on an IPv4-only cluster, so this makes it dual-stack, IPv4 first.
variable "ipv6" {
  type    = bool
  default = false
}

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

variable "release_mirror" {
  type = object({
    url       = optional(string, "")
    ca_bundle = optional(string, "")
  })
  default = {}
}

variable "site_ca" {
  type    = string
  default = ""
}

variable "proxy" {
  type = object({
    url       = optional(string, "")
    no_proxy  = optional(string, "")
    ca_bundle = optional(string, "")
  })
  default   = {}
  sensitive = true
}

variable "time_servers" {
  type    = list(string)
  default = []
}

variable "proxmox_fallback_endpoints" {
  type    = list(string)
  default = []
}

variable "capmox_own_sign_in" {
  type    = bool
  default = true
}

variable "mtu" {
  type    = number
  default = null
}

module "management_cluster" {
  source = "${var.repository}//management-cluster"

  proxmox_endpoint       = var.proxmox_endpoint
  proxmox_api_token      = var.proxmox_api_token
  proxmox_ca_certificate = var.proxmox_ca_certificate
  proxmox_nodes          = var.proxmox_nodes
  proxmox_ha             = var.proxmox_ha
  mtu                    = var.mtu
  workload_bridges       = var.workload_bridges

  proxmox_fallback_endpoints = var.proxmox_fallback_endpoints
  capmox_own_sign_in         = var.capmox_own_sign_in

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
  node_cpu_units      = 1000
  cpu_type            = "host"

  version_overrides  = var.version_overrides
  provider_images    = var.provider_images
  provider_manifests = var.provider_manifests
  backup_targets     = var.backup_targets
  release_mirror     = var.release_mirror
  site_ca            = var.site_ca
  proxy              = var.proxy
  time_servers       = var.time_servers
  watch              = { stall_minutes = 2 }

  api_address = "172.20.99.10"
  gateway     = "172.20.99.1"
  dns_servers = var.ipv6 ? ["172.20.99.1", "fd99:20:99::1"] : ["172.20.99.1"]

  registry_mirrors = { "ghcr.io" = ["http://172.21.99.3:5000"] }
  controller_image = var.controller_image

  template_refresh = {
    weekday        = var.refresh_weekday
    soak_hours     = 0
    creator_builds = true
  }

  extra_cluster_namespaces = ["e2e-team"]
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
