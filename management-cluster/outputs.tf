output "kubeconfig" {
  description = "Kubeconfig of the management cluster."
  value       = talos_cluster_kubeconfig.this.kubeconfig_raw
  sensitive   = true
}

output "talosconfig" {
  description = "talosctl configuration for the management cluster's nodes."
  value       = data.talos_client_configuration.this.talos_config
  sensitive   = true
}

output "proxmox_objects" {
  description = "What this configuration created on Proxmox VE, so a destroy can be checked."
  value = {
    endpoint         = var.proxmox_endpoint
    nodes            = var.proxmox_nodes
    pools            = [proxmox_virtual_environment_pool.management.pool_id, module.account.workload_pool, module.account.template_pool]
    workload_pool    = module.account.workload_pool
    template_pool    = module.account.template_pool
    template_storage = local.template_builder.storage
    roles = concat(module.account.roles, [
      proxmox_virtual_environment_role.management_csi.role_id,
      proxmox_virtual_environment_role.management_csi_protection.role_id,
    ], module.account.optional_roles)
    users = concat(
      module.account.users,
      [
        proxmox_virtual_environment_user.management_csi.user_id,
        proxmox_virtual_environment_user.management_zones.user_id,
      ],
      module.account.optional_users,
    )
    groups        = concat([module.account.clusters_group, module.account.tokens_group], module.account.clusters_audit_groups)
    vm_ids        = proxmox_virtual_environment_vm.node[*].vm_id
    backups_vm_id = proxmox_virtual_environment_vm.backups.vm_id
    images        = { for node, d in proxmox_download_file.talos : node => d.id }
  }
}

output "api_endpoint" {
  description = "Kubernetes API of the management cluster."
  value       = local.api_endpoint
}
