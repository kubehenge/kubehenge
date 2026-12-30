resource "proxmox_virtual_environment_pool" "management" {
  pool_id = var.management_pool
  comment = "Kubehenge management cluster ${var.cluster_name}"
}

resource "proxmox_virtual_environment_pool" "workload" {
  pool_id = var.workload_pool
  comment = "Clusters created by Kubehenge management cluster ${var.cluster_name}"
}

# Proxmox VE lets another user read an API token only with User.Modify on its group.
resource "proxmox_virtual_environment_group" "tokens" {
  group_id = "${var.cluster_name}-tokens"
  comment  = "Users of Kubehenge management cluster ${var.cluster_name} with API tokens"
}

resource "proxmox_virtual_environment_pool" "templates" {
  pool_id = var.template_pool
  comment = "VM templates for clusters created by Kubehenge management cluster ${var.cluster_name}"
}

resource "proxmox_virtual_environment_role" "audit" {
  role_id    = "${var.cluster_name}-audit"
  privileges = ["Sys.Audit"]
}

resource "proxmox_virtual_environment_role" "templates_audit" {
  role_id    = "${var.cluster_name}-templates-audit"
  privileges = ["VM.Audit"]
}

resource "proxmox_virtual_environment_role" "allocate_space" {
  role_id    = "${var.cluster_name}-allocate-space"
  privileges = ["Datastore.AllocateSpace"]
}

# Each privilege is one capmox's calls need through this token, checked by `CapmoxNeeds`
# (pkg/provisioner/tokenprobes.go).
resource "proxmox_virtual_environment_role" "cluster_api_vms" {
  role_id = "${var.cluster_name}-cluster-api-vms"
  # VM.Config.Options: set the description and the tags capmox keeps its state in.
  privileges = [
    "VM.Allocate", "VM.Audit", "VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Disk", "VM.Config.Memory", "VM.Config.Network",
    "VM.Config.Options", "VM.GuestAgent.Audit", "VM.GuestAgent.Unrestricted", "VM.PowerMgmt",
  ]
}

resource "proxmox_virtual_environment_role" "cluster_api_templates" {
  role_id    = "${var.cluster_name}-cluster-api-templates"
  privileges = ["VM.Audit", "VM.Clone"]
}

resource "proxmox_virtual_environment_role" "cluster_api_bootstrap" {
  role_id = "${var.cluster_name}-cluster-api-bootstrap"
  # Datastore.Allocate: delete that ISO again, which Proxmox VE allows only with it.
  privileges = ["Datastore.Allocate", "Datastore.AllocateTemplate", "Datastore.Audit"]
}

resource "proxmox_virtual_environment_role" "cluster_api_network" {
  role_id    = "${var.cluster_name}-cluster-api-network"
  privileges = ["SDN.Use"]
}

resource "proxmox_virtual_environment_role" "provisioner_network" {
  count = length(local.workload_vnets) > 0 ? 1 : 0

  role_id = "${var.cluster_name}-provisioner-network"
  # SDN.Audit: read a workload VNet and its zone, which Proxmox VE leaves out of its lists without it.
  privileges = ["SDN.Audit"]
}

resource "proxmox_virtual_environment_user" "cluster_api" {
  user_id = "${var.cluster_name}-cluster-api@pve"
  comment = "Cluster API in Kubehenge management cluster ${var.cluster_name}; signs in with its API token only"
  groups  = [proxmox_virtual_environment_group.tokens.group_id]
}

resource "proxmox_user_token" "cluster_api" {
  user_id               = proxmox_virtual_environment_user.cluster_api.user_id
  token_name            = "capmox"
  comment               = "Cluster API Proxmox VE provider"
  privileges_separation = false
}

locals {
  bridge_parts = { for b in distinct(concat(var.workload_bridges, compact([var.bridge]))) : b => split("/", b) }
  bridges = { for b, p in local.bridge_parts : b => {
    zone = length(p) == 2 ? p[0] : "localnetwork"
    name = p[length(p) - 1]
    acl  = "/sdn/zones/${length(p) == 2 ? p[0] : "localnetwork"}/${p[length(p) - 1]}"
  } }
  workload_vnets = [for b in var.workload_bridges : local.bridges[b] if local.bridges[b].zone != "localnetwork"]
}

locals {
  cluster_api_acls = concat(
    [
      { path = "/", role = proxmox_virtual_environment_role.audit.role_id, propagate = false },
      { path = "/nodes", role = proxmox_virtual_environment_role.audit.role_id, propagate = true },
      { path = "/pool/${proxmox_virtual_environment_pool.workload.pool_id}", role = proxmox_virtual_environment_role.cluster_api_vms.role_id, propagate = true },
      { path = "/pool/${proxmox_virtual_environment_pool.templates.pool_id}", role = proxmox_virtual_environment_role.cluster_api_templates.role_id, propagate = false },
      { path = "/storage/${var.bootstrap_datastore}", role = proxmox_virtual_environment_role.cluster_api_bootstrap.role_id, propagate = false },
    ],
    [for s in var.workload_datastores : { path = "/storage/${s}", role = proxmox_virtual_environment_role.allocate_space.role_id, propagate = false }],
    [for b in var.workload_bridges : { path = local.bridges[b].acl, role = proxmox_virtual_environment_role.cluster_api_network.role_id, propagate = true }],
  )
}

resource "proxmox_acl" "cluster_api" {
  for_each = { for a in local.cluster_api_acls : "${a.path} ${a.role}" => a }

  user_id   = proxmox_virtual_environment_user.cluster_api.user_id
  path      = each.value.path
  role_id   = each.value.role
  propagate = each.value.propagate
}

resource "proxmox_virtual_environment_role" "cluster_vms" {
  role_id    = "${var.cluster_name}-cluster-vms"
  privileges = ["VM.Audit", "VM.Clone", "VM.Config.Disk"]
}

resource "proxmox_virtual_environment_role" "cluster_storage" {
  role_id    = "${var.cluster_name}-cluster-storage"
  privileges = ["Datastore.AllocateSpace", "Datastore.Audit"]
}

resource "proxmox_virtual_environment_group" "clusters" {
  group_id = "${var.cluster_name}-clusters"
  comment  = "Clusters created by Kubehenge management cluster ${var.cluster_name}"
}

locals {
  clusters_acls = concat(
    [for s in var.workload_datastores : { path = "/storage/${s}", role = proxmox_virtual_environment_role.cluster_storage.role_id, propagate = false }],
    [{ path = "/nodes", role = proxmox_virtual_environment_role.audit.role_id, propagate = true }],
  )
}

resource "proxmox_acl" "clusters" {
  for_each = { for a in local.clusters_acls : "${a.path} ${a.role}" => a }

  group_id  = proxmox_virtual_environment_group.clusters.group_id
  path      = each.value.path
  role_id   = each.value.role
  propagate = each.value.propagate
}

# The cloud controller manager lists HA groups and rules for its HA group labels, which Proxmox VE
# allows only with Sys.Audit on /.
resource "proxmox_virtual_environment_group" "clusters_audit" {
  count = var.cluster_sys_audit ? 1 : 0

  group_id = "${var.cluster_name}-clusters-audit"
  comment  = "Clusters created by Kubehenge management cluster ${var.cluster_name} that label their nodes with Proxmox VE HA groups"
}

resource "proxmox_acl" "clusters_audit" {
  count = var.cluster_sys_audit ? 1 : 0

  group_id  = proxmox_virtual_environment_group.clusters_audit[0].group_id
  path      = "/"
  role_id   = proxmox_virtual_environment_role.audit.role_id
  propagate = false
}

# Proxmox VE requires VM.Config.Options to rename a VM and to lift its protection flag before deleting.
resource "proxmox_virtual_environment_role" "provisioner_pools" {
  role_id = "${var.cluster_name}-provisioner-pools"
  privileges = concat(
    ["Pool.Allocate", "Pool.Audit", "Permissions.Modify", "VM.Allocate", "VM.Audit", "VM.Config.Disk", "VM.Config.Network", "VM.Config.Options", "VM.Migrate"],
    var.node_boot_logs ? ["VM.GuestAgent.Audit", "VM.GuestAgent.FileRead"] : [],
  )
}

resource "proxmox_virtual_environment_role" "provisioner_users" {
  role_id    = "${var.cluster_name}-provisioner-users"
  privileges = ["User.Modify"]
}

resource "proxmox_virtual_environment_role" "provisioner_realm" {
  role_id    = "${var.cluster_name}-provisioner-realm"
  privileges = ["Realm.AllocateUser"]
}

resource "proxmox_virtual_environment_user" "provisioner" {
  user_id = "${var.cluster_name}-provisioner@pve"
  comment = "Kubehenge's controller in management cluster ${var.cluster_name}; signs in with its API token only"
  groups  = [proxmox_virtual_environment_group.tokens.group_id]
}

resource "proxmox_user_token" "provisioner" {
  user_id               = proxmox_virtual_environment_user.provisioner.user_id
  token_name            = "controller"
  comment               = "Kubehenge's controller"
  privileges_separation = false
}

# Proxmox VE lets only Sys.Console on / create HA resources and rules.
resource "proxmox_virtual_environment_role" "ha" {
  count = var.proxmox_ha ? 1 : 0

  role_id    = "${var.cluster_name}-ha"
  privileges = ["Sys.Audit", "Sys.Console"]
}

resource "proxmox_virtual_environment_user" "ha" {
  count = var.proxmox_ha ? 1 : 0

  user_id = "${var.cluster_name}-ha@pve"
  comment = "Proxmox VE HA for the clusters of Kubehenge management cluster ${var.cluster_name}; signs in with its API token only"
  groups  = [proxmox_virtual_environment_group.tokens.group_id]
}

resource "proxmox_user_token" "ha" {
  count = var.proxmox_ha ? 1 : 0

  user_id               = proxmox_virtual_environment_user.ha[0].user_id
  token_name            = "ha"
  comment               = "Kubehenge's controller, for Proxmox VE HA"
  privileges_separation = false
}

resource "proxmox_acl" "ha" {
  count = var.proxmox_ha ? 1 : 0

  user_id   = proxmox_virtual_environment_user.ha[0].user_id
  path      = "/"
  role_id   = proxmox_virtual_environment_role.ha[0].role_id
  propagate = false
}

resource "proxmox_virtual_environment_role" "etcd_restore" {
  count = var.etcd_restore ? 1 : 0

  role_id    = "${var.cluster_name}-etcd-restore"
  privileges = ["VM.Audit", "VM.GuestAgent.Unrestricted"]
}

resource "proxmox_virtual_environment_user" "etcd_restore" {
  count = var.etcd_restore ? 1 : 0

  user_id = "${var.cluster_name}-etcd-restore@pve"
  comment = "etcd restores for the clusters of Kubehenge management cluster ${var.cluster_name}; signs in with its API token only"
  groups  = [proxmox_virtual_environment_group.tokens.group_id]
}

resource "proxmox_user_token" "etcd_restore" {
  count = var.etcd_restore ? 1 : 0

  user_id               = proxmox_virtual_environment_user.etcd_restore[0].user_id
  token_name            = "etcd-restore"
  comment               = "Kubehenge's controller, for etcd restores"
  privileges_separation = false
}

resource "proxmox_acl" "etcd_restore" {
  count = var.etcd_restore ? 1 : 0

  user_id   = proxmox_virtual_environment_user.etcd_restore[0].user_id
  path      = "/pool/${proxmox_virtual_environment_pool.workload.pool_id}"
  role_id   = proxmox_virtual_environment_role.etcd_restore[0].role_id
  propagate = true
}

locals {
  provisioner_acls = concat(
    [
      { path = "/", role = proxmox_virtual_environment_role.audit.role_id, propagate = false },
      { path = "/nodes", role = proxmox_virtual_environment_role.audit.role_id, propagate = true },
      { path = "/pool/${proxmox_virtual_environment_pool.workload.pool_id}", role = proxmox_virtual_environment_role.provisioner_pools.role_id, propagate = true },
      { path = "/access/groups/${proxmox_virtual_environment_group.clusters.group_id}", role = proxmox_virtual_environment_role.provisioner_users.role_id, propagate = false },
      { path = "/access/realm/pve", role = proxmox_virtual_environment_role.provisioner_realm.role_id, propagate = false },
      { path = "/pool/${proxmox_virtual_environment_pool.templates.pool_id}", role = proxmox_virtual_environment_role.templates_audit.role_id, propagate = true },
    ],
    # Writing the firewall flag of an interface, which Proxmox VE allows only with SDN.Use on its bridge
    # or VNet, a tagged one too, as for Cluster API's own writes.
    [for b in var.workload_bridges : { path = local.bridges[b].acl, role = proxmox_virtual_environment_role.cluster_api_network.role_id, propagate = true }],
    [for v in local.workload_vnets : { path = v.acl, role = proxmox_virtual_environment_role.provisioner_network[0].role_id, propagate = false }],
    [for z in distinct([for v in local.workload_vnets : v.zone]) : { path = "/sdn/zones/${z}", role = proxmox_virtual_environment_role.provisioner_network[0].role_id, propagate = false }],
    [for s in var.workload_datastores : { path = "/storage/${s}", role = proxmox_virtual_environment_role.cluster_storage.role_id, propagate = false }],
    [for g in proxmox_virtual_environment_group.clusters_audit : { path = "/access/groups/${g.group_id}", role = proxmox_virtual_environment_role.provisioner_users.role_id, propagate = false }],
  )
}

resource "proxmox_acl" "provisioner" {
  for_each = { for a in local.provisioner_acls : "${a.path} ${a.role}" => a }

  user_id   = proxmox_virtual_environment_user.provisioner.user_id
  path      = each.value.path
  role_id   = each.value.role
  propagate = each.value.propagate
}

locals {
  template_builder = {
    enabled = var.template_refresh.enabled
    node    = coalesce(var.template_refresh.node, var.proxmox_nodes[0])
    storage = coalesce(var.template_refresh.storage, var.workload_datastores[0])
    import  = coalesce(var.template_refresh.import_datastore, var.image_datastore)
    iso     = coalesce(var.template_refresh.iso_datastore, var.bootstrap_datastore)
  }
}

resource "proxmox_virtual_environment_role" "template_builder_vms" {
  count = local.template_builder.enabled ? 1 : 0

  role_id = "${var.cluster_name}-template-builder-vms"
  privileges = [
    "Pool.Audit", "VM.Allocate", "VM.Audit", "VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Disk", "VM.Config.HWType",
    "VM.Config.Memory", "VM.Config.Network", "VM.Config.Options", "VM.GuestAgent.Unrestricted", "VM.PowerMgmt",
  ]
}

resource "proxmox_virtual_environment_role" "template_builder_files" {
  count = local.template_builder.enabled ? 1 : 0

  role_id    = "${var.cluster_name}-template-builder-files"
  privileges = ["Datastore.Allocate", "Datastore.AllocateTemplate", "Datastore.Audit"]
}

resource "proxmox_virtual_environment_role" "template_builder_network" {
  count = local.template_builder.enabled ? 1 : 0

  role_id    = "${var.cluster_name}-template-builder-network"
  privileges = ["Sys.AccessNetwork", "Sys.Audit"]
}

resource "proxmox_virtual_environment_user" "template_builder" {
  count = local.template_builder.enabled ? 1 : 0

  user_id = "${var.cluster_name}-template-builder@pve"
  comment = "VM template builds of Kubehenge management cluster ${var.cluster_name}; signs in with its API token only"
  groups  = [proxmox_virtual_environment_group.tokens.group_id]
}

resource "proxmox_user_token" "template_builder" {
  count = local.template_builder.enabled ? 1 : 0

  user_id               = proxmox_virtual_environment_user.template_builder[0].user_id
  token_name            = "refresh"
  comment               = "Kubehenge's template refresh"
  privileges_separation = false
}

locals {
  template_builder_acls = local.template_builder.enabled ? concat(
    [
      { path = "/", role = proxmox_virtual_environment_role.audit.role_id, propagate = false },
      { path = "/nodes", role = proxmox_virtual_environment_role.audit.role_id, propagate = true },
      { path = "/nodes/${local.template_builder.node}", role = proxmox_virtual_environment_role.template_builder_network[0].role_id, propagate = false },
      { path = "/pool/${proxmox_virtual_environment_pool.templates.pool_id}", role = proxmox_virtual_environment_role.template_builder_vms[0].role_id, propagate = true },
    ],
    [for s in distinct([local.template_builder.import, local.template_builder.iso]) : { path = "/storage/${s}", role = proxmox_virtual_environment_role.template_builder_files[0].role_id, propagate = false }],
    [{ path = "/storage/${local.template_builder.storage}", role = proxmox_virtual_environment_role.cluster_storage.role_id, propagate = false }],
  ) : []
}

resource "proxmox_acl" "template_builder" {
  for_each = { for a in local.template_builder_acls : "${a.path} ${a.role}" => a }

  user_id   = proxmox_virtual_environment_user.template_builder[0].user_id
  path      = each.value.path
  role_id   = each.value.role
  propagate = each.value.propagate
}

resource "proxmox_download_file" "talos" {
  for_each = toset(var.proxmox_nodes)

  node_name           = each.value
  datastore_id        = var.image_datastore
  content_type        = "import"
  file_name           = "kubehenge-${var.cluster_name}-${each.value}-talos-${local.versions.talos}-${substr(talos_image_factory_schematic.this.id, 0, 12)}-nocloud-amd64.qcow2"
  url                 = data.talos_image_factory_urls.this.urls.disk_image
  overwrite           = false
  overwrite_unmanaged = true
}

resource "proxmox_virtual_environment_vm" "node" {
  count = length(local.nodes)

  name        = local.nodes[count.index].name
  description = "Kubehenge management cluster ${var.cluster_name}, managed by Terraform/OpenTofu"
  tags        = ["kubehenge", "management"]
  node_name   = local.nodes[count.index].proxmox_node
  pool_id     = proxmox_virtual_environment_pool.management.pool_id
  # A VM given another node moves there rather than being made again, which would take its etcd
  # member with it.
  migrate    = true
  depends_on = [proxmox_virtual_environment_vm.backups]

  machine         = "q35"
  scsi_hardware   = "virtio-scsi-single"
  on_boot         = true
  stop_on_destroy = true
  # Proxmox VE refuses to destroy a protected VM, from its interface and API alike.
  protection = true
  # Rebooting on a hardware change would take every node down at once; a change of cores or
  # memory takes effect when each node next reboots, as a Talos upgrade reboots them one by one.
  reboot_after_update = false

  startup {
    order    = 1
    up_delay = 90
  }

  agent {
    enabled = true
  }

  cpu {
    cores = var.node_cores
    type  = var.cpu_type
    units = var.node_cpu_units
  }

  memory {
    dedicated = var.node_memory_mb
    floating  = coalesce(var.node_memory_min_mb, var.node_memory_mb)
  }

  disk {
    datastore_id = var.vm_datastore
    interface    = "scsi0"
    import_from  = proxmox_download_file.talos[local.nodes[count.index].proxmox_node].id
    size         = var.node_disk_gb
    discard      = "on"
    iothread     = true
    ssd          = true
  }

  network_device {
    bridge  = local.bridges[var.bridge].name
    vlan_id = var.vlan_id
    model   = "virtio"
    mtu     = var.mtu
    # No mac_address: Proxmox VE assigns a unique one, and the provider keeps what the VM has. The
    # Talos link alias selects the NIC by it.
  }

  # Talos reads its address from the NoCloud drive, so the nodes need no DHCP.
  initialization {
    datastore_id = var.vm_datastore

    ip_config {
      dynamic "ipv4" {
        for_each = local.has_ipv4 ? [local.nodes[count.index].address_ipv4] : []
        content {
          address = ipv4.value
          gateway = var.gateway
        }
      }

      dynamic "ipv6" {
        for_each = local.has_ipv6 ? [local.nodes[count.index].address_ipv6] : []
        content {
          address = ipv6.value
          gateway = var.gateway_ipv6
        }
      }
    }

    dns {
      servers = var.dns_servers
    }
  }

  operating_system {
    type = "l26"
  }

  serial_device {}

  lifecycle {
    # Talos upgrades nodes in place; a newer image is only for nodes added later.
    ignore_changes = [disk[0].import_from, description, protection, network_device[0].firewall]

    precondition {
      condition     = length(local.address_overlaps) == 0
      error_message = "Pod or service ranges overlap the nodes' network or each other: ${join("; ", local.address_overlaps)}. Set pod_subnets and service_subnets to ranges the network does not use."
    }
  }
}
