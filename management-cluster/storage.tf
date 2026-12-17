locals {
  csi_plugin = yamldecode(file("${path.module}/../charts/kubehenge/values.yaml")).addons.csiPlugin
  # The plugin matches the nodes' topology.kubernetes.io/region label against this name.
  csi_region    = "kubehenge"
  storage_class = "kubehenge-management"
  storage_secret = {
    name      = "kubehenge-proxmox-csi"
    namespace = "kube-system"
  }
  backup_volume = {
    claim     = "kubehenge-backups"
    namespace = local.kubehenge_namespace
    node      = local.nodes[0].proxmox_node
    # Shared storage attaches the disk on any node. Its handle names no zone, the plugin's form for shared volumes.
    shared = coalesce(var.backup_volume.shared, try(data.proxmox_datastores.backup_volume.datastores[0].shared, false), false)
  }
  backup_volume_zone        = local.backup_volume.shared ? "" : local.backup_volume.node
  backup_volume_shares_host = !local.backup_volume.shared || length(data.proxmox_virtual_environment_nodes.all.names) < 2
}

data "proxmox_virtual_environment_nodes" "all" {}

data "proxmox_datastores" "backup_volume" {
  node_name = local.nodes[0].proxmox_node
  filters = {
    id = var.vm_datastore
  }
}

resource "proxmox_virtual_environment_role" "management_csi" {
  role_id    = "${var.cluster_name}-management-csi"
  privileges = ["VM.Audit", "VM.Config.Disk"]
}

# Proxmox VE refuses to remove a drive from a protected VM, so the plugin lifts the protection for each detach.
resource "proxmox_virtual_environment_role" "management_csi_protection" {
  role_id    = "${var.cluster_name}-management-csi-protection"
  privileges = ["VM.Config.Options"]
}

resource "proxmox_virtual_environment_user" "management_csi" {
  user_id = "${var.cluster_name}-management-csi@pve"
  comment = "The CSI plugin in Kubehenge management cluster ${var.cluster_name}; signs in with its API token only"
  groups  = [proxmox_virtual_environment_group.tokens.group_id]
}

resource "proxmox_user_token" "management_csi" {
  user_id               = proxmox_virtual_environment_user.management_csi.user_id
  token_name            = "csi"
  comment               = "The management cluster's CSI plugin"
  privileges_separation = false
}

locals {
  management_csi_acls = [
    { path = "/nodes", role = proxmox_virtual_environment_role.audit.role_id, propagate = true },
    { path = "/pool/${proxmox_virtual_environment_pool.management.pool_id}", role = proxmox_virtual_environment_role.management_csi.role_id, propagate = true },
    { path = "/pool/${proxmox_virtual_environment_pool.management.pool_id}", role = proxmox_virtual_environment_role.management_csi_protection.role_id, propagate = true },
    { path = "/storage/${var.vm_datastore}", role = proxmox_virtual_environment_role.cluster_storage.role_id, propagate = false },
  ]
}

resource "proxmox_acl" "management_csi" {
  for_each = { for a in local.management_csi_acls : "${a.path} ${a.role}" => a }

  user_id   = proxmox_virtual_environment_user.management_csi.user_id
  path      = each.value.path
  role_id   = each.value.role
  propagate = each.value.propagate
}

resource "proxmox_acl" "management_csi_backups" {
  user_id   = proxmox_virtual_environment_user.management_csi.user_id
  path      = "/vms/${proxmox_virtual_environment_vm.backups.vm_id}"
  role_id   = proxmox_virtual_environment_role.management_csi.role_id
  propagate = false
}

resource "proxmox_virtual_environment_user" "management_zones" {
  user_id = "${var.cluster_name}-management-zones@pve"
  comment = "Reads where Kubehenge management cluster ${var.cluster_name}'s VMs run; signs in with its API token only"
  groups  = [proxmox_virtual_environment_group.tokens.group_id]
}

resource "proxmox_user_token" "management_zones" {
  user_id               = proxmox_virtual_environment_user.management_zones.user_id
  token_name            = "zones"
  comment               = "Where the management cluster's VMs run"
  privileges_separation = false
}

resource "proxmox_acl" "management_zones" {
  user_id   = proxmox_virtual_environment_user.management_zones.user_id
  path      = "/pool/${proxmox_virtual_environment_pool.management.pool_id}"
  role_id   = proxmox_virtual_environment_role.templates_audit.role_id
  propagate = true
}

# The backup volume is the one disk of a VM that never starts. Proxmox VE deletes a disk with a VM
# only when the VM owns it, so losing every node VM leaves it.
resource "proxmox_virtual_environment_vm" "backups" {
  name        = "${var.cluster_name}-backups"
  description = "The backup volume of Kubehenge management cluster ${var.cluster_name}: etcd snapshots and exports. Protected, kept when the management cluster is removed."
  tags        = ["kubehenge", "management", "backups"]
  node_name   = local.backup_volume.node

  started                              = false
  on_boot                              = false
  protection                           = var.backup_volume.protection
  delete_unreferenced_disks_on_destroy = false

  scsi_hardware = "virtio-scsi-single"

  disk {
    datastore_id = var.vm_datastore
    interface    = "scsi0"
    size         = var.backup_volume.size_gb
    file_format  = "raw"
    discard      = "on"
    ssd          = true
  }

  operating_system {
    type = "l26"
  }
}

locals {
  storage_values = {
    chartDigest = local.chart_digests.storage
    secret      = local.storage_secret.name
    image       = local.controller_image
    caCert      = var.proxmox_ca_certificate
    storageClass = {
      name    = local.storage_class
      storage = var.vm_datastore
    }
    backupVolume = {
      claim      = local.backup_volume.claim
      namespace  = local.backup_volume.namespace
      sizeGB     = var.backup_volume.size_gb
      handle     = "${local.csi_region}/${local.backup_volume_zone}/${var.vm_datastore}/${proxmox_virtual_environment_vm.backups.disk[0].path_in_datastore}"
      zone       = local.backup_volume_zone
      region     = local.csi_region
      nodes      = local.nodes[*].name
      sharesHost = local.backup_volume_shares_host
    }
  }
}

resource "helm_release" "storage" {
  name        = "kubehenge-storage"
  namespace   = local.storage_secret.namespace
  chart       = "${path.module}/charts/storage"
  replace     = true
  max_history = 10
  # The backup store becomes ready only once the plugin, installed after this release, attaches
  # the volume.
  wait = false

  values = [yamlencode(local.storage_values)]

  # Base64, which Helm's --set parsing leaves as it is.
  set_sensitive = [{
    name = "encodedConfig"
    value = base64encode(yamlencode({
      features = { provider = "capmox", controllerVMID = proxmox_virtual_environment_vm.backups.vm_id }
      clusters = [{
        url          = local.pve_relay ? "http://127.0.0.1:8006/api2/json" : "${trimsuffix(var.proxmox_endpoint, "/")}/api2/json"
        insecure     = var.proxmox_insecure
        token_id     = proxmox_user_token.management_csi.id
        token_secret = reverse(split("=", proxmox_user_token.management_csi.value))[0]
        region       = local.csi_region
      }]
    }))
    type = "string"
    }, {
    name  = "backupVolume.zonesToken"
    value = base64encode("${proxmox_user_token.management_zones.id}=${reverse(split("=", proxmox_user_token.management_zones.value))[0]}")
    type  = "string"
  }]

  depends_on = [helm_release.cluster_api_providers, proxmox_acl.management_csi, proxmox_acl.management_csi_backups, proxmox_acl.management_zones]
}

locals {
  # The plugin's controller reads its token and the CA through mounts that never refresh, so a change rolls it.
  csi_trust_hash = nonsensitive(sha256(jsonencode([var.proxmox_ca_certificate, proxmox_user_token.management_csi.value, var.proxmox_endpoint, var.proxmox_insecure])))

  # Only Kubehenge's build of the controller lifts a node VM's protection to detach a volume (proxmox_csi_build).
  csi_controller_upstream = local.csi_plugin.values.controller
  csi_controller = startswith(local.csi_controller_upstream.plugin.image.tag, "${local.proxmox_csi_build.release}@") ? merge(local.csi_controller_upstream, {
    plugin = merge(local.csi_controller_upstream.plugin, {
      image = merge(local.csi_controller_upstream.plugin.image, {
        repository = split("@", local.proxmox_csi_build.image)[0]
        tag        = "${local.proxmox_csi_build.release}-${substr(local.proxmox_csi_build.commit, 0, 12)}@${split("@", local.proxmox_csi_build.image)[1]}"
      })
    })
  }) : local.csi_controller_upstream
}

resource "helm_release" "proxmox_csi" {
  name        = "proxmox-csi"
  namespace   = local.storage_secret.namespace
  repository  = local.csi_plugin.repository
  chart       = "${local.csi_plugin.chart}@sha256:${split("@sha256:", local.csi_plugin.version)[1]}"
  version     = split("@sha256:", local.csi_plugin.version)[0]
  replace     = true
  max_history = 10
  wait        = true
  timeout     = 900

  values = [yamlencode(merge(local.csi_plugin.values, {
    controller              = merge(local.csi_controller, { podAnnotations = { "kubehenge.dev/proxmox-trust" = local.csi_trust_hash } })
    existingConfigSecret    = local.storage_secret.name
    existingConfigSecretKey = "config.yaml"
    # The chart has no CA setting, so the Proxmox VE CA takes the image's trust store's place.
    extraVolumes      = [{ name = "proxmox-ca", secret = { secretName = local.storage_secret.name, items = [{ key = "ca.crt", path = "ca.crt" }] } }]
    extraVolumeMounts = [{ name = "proxmox-ca", mountPath = "/etc/ssl/certs/ca-certificates.crt", subPath = "ca.crt", readOnly = true }]
    storageClass = [{
      name          = local.storage_class
      storage       = var.vm_datastore
      reclaimPolicy = "Retain"
      fstype        = "ext4"
    }]
    }, local.pve_relay ? {
    initContainers = [local.pve_relay_container]
  } : {}))]

  depends_on = [helm_release.storage]
}
