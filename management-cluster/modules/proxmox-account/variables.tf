variable "cluster_name" {
  description = "Name of the management cluster, the prefix of every user, group and role."
  type        = string
}

variable "workload_pool" {
  description = "Pool that holds the VMs of the clusters Kubehenge creates."
  type        = string
}

variable "template_pool" {
  description = "Pool that holds the VM templates clusters are cloned from."
  type        = string
}

variable "workload_datastores" {
  description = "Storages that may hold the clusters' disks."
  type        = list(string)
}

variable "workload_bridges" {
  description = "Bridges the clusters may attach to, a VNet as zone/vnet."
  type        = list(string)
}

variable "other_bridges" {
  description = "Further bridges the bridges output describes, which no cluster gets a right on."
  type        = list(string)
  default     = []
}

variable "bootstrap_datastore" {
  description = "Storage where Cluster API keeps each new VM's cloud-init ISO."
  type        = string
}

variable "proxmox_ha" {
  description = "Make the user and token for Proxmox VE HA."
  type        = bool
}

variable "etcd_restore" {
  description = "Make the user and token for etcd restores."
  type        = bool
}

variable "cluster_sys_audit" {
  description = "Make the group whose clusters may list Proxmox VE's HA groups and rules."
  type        = bool
}

variable "node_boot_logs" {
  description = "Let the controller read nodes' boot logs through their guest agents."
  type        = bool
}

variable "template_builder" {
  description = "Whether and where node OS templates are built."
  type = object({
    enabled = bool
    node    = string
    storage = string
    import  = string
    iso     = string
  })
}
