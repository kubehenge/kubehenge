output "bridges" {
  description = "Each bridge's zone, name and ACL path."
  value       = local.bridges
}

output "workload_pool" {
  description = "The workload pool."
  value       = proxmox_virtual_environment_pool.workload.pool_id
}

output "template_pool" {
  description = "The template pool."
  value       = proxmox_virtual_environment_pool.templates.pool_id
}

output "clusters_group" {
  description = "Group of the clusters' users."
  value       = proxmox_virtual_environment_group.clusters.group_id
}

output "clusters_audit_groups" {
  description = "Group whose clusters hold Sys.Audit on /, where made."
  value       = proxmox_virtual_environment_group.clusters_audit[*].group_id
}

output "tokens_group" {
  description = "Group of the users with API tokens."
  value       = proxmox_virtual_environment_group.tokens.group_id
}

output "audit_role" {
  description = "Role with Sys.Audit."
  value       = proxmox_virtual_environment_role.audit.role_id
}

output "templates_audit_role" {
  description = "Role that sees templates."
  value       = proxmox_virtual_environment_role.templates_audit.role_id
}

output "cluster_storage_role" {
  description = "Role that uses space on a storage."
  value       = proxmox_virtual_environment_role.cluster_storage.role_id
}

output "cluster_vms_role" {
  description = "Role of a cluster's user on its own VMs."
  value       = proxmox_virtual_environment_role.cluster_vms.role_id
}

output "roles" {
  description = "Roles every install has."
  value = [
    proxmox_virtual_environment_role.audit.role_id,
    proxmox_virtual_environment_role.allocate_space.role_id,
    proxmox_virtual_environment_role.cluster_vms.role_id,
    proxmox_virtual_environment_role.cluster_storage.role_id,
    proxmox_virtual_environment_role.provisioner_pools.role_id,
    proxmox_virtual_environment_role.provisioner_users.role_id,
    proxmox_virtual_environment_role.provisioner_realm.role_id,
    proxmox_virtual_environment_role.templates_audit.role_id,
    proxmox_virtual_environment_role.cluster_api_vms.role_id,
    proxmox_virtual_environment_role.cluster_api_templates.role_id,
    proxmox_virtual_environment_role.cluster_api_bootstrap.role_id,
    proxmox_virtual_environment_role.cluster_api_network.role_id,
  ]
}

output "optional_roles" {
  description = "Roles made only where used."
  value = concat(
    proxmox_virtual_environment_role.ha[*].role_id,
    proxmox_virtual_environment_role.provisioner_network[*].role_id,
    proxmox_virtual_environment_role.template_builder_vms[*].role_id,
    proxmox_virtual_environment_role.template_builder_files[*].role_id,
    proxmox_virtual_environment_role.template_builder_network[*].role_id,
    proxmox_virtual_environment_role.etcd_restore[*].role_id,
  )
}

output "users" {
  description = "Users every install has."
  value       = [proxmox_virtual_environment_user.cluster_api.user_id, proxmox_virtual_environment_user.provisioner.user_id]
}

output "optional_users" {
  description = "Users made only where used."
  value = concat(
    proxmox_virtual_environment_user.ha[*].user_id,
    proxmox_virtual_environment_user.template_builder[*].user_id,
    proxmox_virtual_environment_user.etcd_restore[*].user_id,
  )
}

output "cluster_api_token_id" {
  description = "ID of Cluster API's token."
  value       = proxmox_user_token.cluster_api.id
}

output "cluster_api_token" {
  description = "Cluster API's token, as user@realm!name=secret."
  value       = proxmox_user_token.cluster_api.value
  sensitive   = true
}

output "provisioner_token" {
  description = "The controller's token."
  value       = proxmox_user_token.provisioner.value
  sensitive   = true
}

output "ha_token" {
  description = "The token for Proxmox VE HA, where made."
  value       = one(proxmox_user_token.ha[*].value)
  sensitive   = true
}

output "builder_token" {
  description = "The template builder's token, where made."
  value       = one(proxmox_user_token.template_builder[*].value)
  sensitive   = true
}

output "restore_token" {
  description = "The token for etcd restores, where made."
  value       = one(proxmox_user_token.etcd_restore[*].value)
  sensitive   = true
}

output "objects" {
  description = "Every pool, role, user, group, token and ACL, for the tests."
  value = {
    pool = {
      workload  = proxmox_virtual_environment_pool.workload
      templates = proxmox_virtual_environment_pool.templates
    }
    role = {
      audit                    = proxmox_virtual_environment_role.audit
      templates_audit          = proxmox_virtual_environment_role.templates_audit
      allocate_space           = proxmox_virtual_environment_role.allocate_space
      cluster_api_vms          = proxmox_virtual_environment_role.cluster_api_vms
      cluster_api_templates    = proxmox_virtual_environment_role.cluster_api_templates
      cluster_api_bootstrap    = proxmox_virtual_environment_role.cluster_api_bootstrap
      cluster_api_network      = proxmox_virtual_environment_role.cluster_api_network
      provisioner_network      = proxmox_virtual_environment_role.provisioner_network
      cluster_vms              = proxmox_virtual_environment_role.cluster_vms
      cluster_storage          = proxmox_virtual_environment_role.cluster_storage
      provisioner_pools        = proxmox_virtual_environment_role.provisioner_pools
      provisioner_users        = proxmox_virtual_environment_role.provisioner_users
      provisioner_realm        = proxmox_virtual_environment_role.provisioner_realm
      ha                       = proxmox_virtual_environment_role.ha
      etcd_restore             = proxmox_virtual_environment_role.etcd_restore
      template_builder_vms     = proxmox_virtual_environment_role.template_builder_vms
      template_builder_files   = proxmox_virtual_environment_role.template_builder_files
      template_builder_network = proxmox_virtual_environment_role.template_builder_network
    }
    user = {
      cluster_api      = proxmox_virtual_environment_user.cluster_api
      provisioner      = proxmox_virtual_environment_user.provisioner
      ha               = proxmox_virtual_environment_user.ha
      etcd_restore     = proxmox_virtual_environment_user.etcd_restore
      template_builder = proxmox_virtual_environment_user.template_builder
    }
    group = {
      tokens         = proxmox_virtual_environment_group.tokens
      clusters       = proxmox_virtual_environment_group.clusters
      clusters_audit = proxmox_virtual_environment_group.clusters_audit
    }
    token = {
      cluster_api      = proxmox_user_token.cluster_api
      provisioner      = proxmox_user_token.provisioner
      ha               = proxmox_user_token.ha
      etcd_restore     = proxmox_user_token.etcd_restore
      template_builder = proxmox_user_token.template_builder
    }
    acl = {
      cluster_api      = proxmox_acl.cluster_api
      clusters         = proxmox_acl.clusters
      clusters_audit   = proxmox_acl.clusters_audit
      ha               = proxmox_acl.ha
      etcd_restore     = proxmox_acl.etcd_restore
      provisioner      = proxmox_acl.provisioner
      template_builder = proxmox_acl.template_builder
    }
  }
  sensitive = true
}
