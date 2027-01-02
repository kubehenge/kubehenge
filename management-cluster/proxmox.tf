resource "proxmox_virtual_environment_pool" "management" {
  pool_id = var.management_pool
  comment = "Kubehenge management cluster ${var.cluster_name}"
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

module "account" {
  source = "./modules/proxmox-account"

  cluster_name        = var.cluster_name
  workload_pool       = var.workload_pool
  template_pool       = var.template_pool
  workload_datastores = var.workload_datastores
  workload_bridges    = var.workload_bridges
  other_bridges       = compact([var.bridge])
  bootstrap_datastore = var.bootstrap_datastore
  proxmox_ha          = var.proxmox_ha
  etcd_restore        = var.etcd_restore
  cluster_sys_audit   = var.cluster_sys_audit
  node_boot_logs      = var.node_boot_logs
  template_builder    = local.template_builder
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
  # Without migrate, a VM given another node is made again, which loses its etcd member.
  migrate    = true
  depends_on = [proxmox_virtual_environment_vm.backups]

  machine         = "q35"
  scsi_hardware   = "virtio-scsi-single"
  on_boot         = true
  stop_on_destroy = true
  # Proxmox VE refuses to destroy a protected VM, from its interface and API alike.
  protection = true
  # A reboot on a hardware change would take every node down at once. New cores or memory apply
  # when a Talos upgrade reboots the nodes one by one.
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
    bridge  = module.account.bridges[var.bridge].name
    vlan_id = var.vlan_id
    model   = "virtio"
    mtu     = var.mtu
  }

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
    # Talos upgrades nodes in place. The CSI plugin changes protection and description around each
    # detach, outside the plan.
    ignore_changes = [disk[0].import_from, description, protection, network_device[0].firewall]

    precondition {
      condition     = length(local.address_overlaps) == 0
      error_message = "Pod or service ranges overlap the nodes' network or each other: ${join("; ", local.address_overlaps)}. Set pod_subnets and service_subnets to ranges the network does not use."
    }
  }
}
