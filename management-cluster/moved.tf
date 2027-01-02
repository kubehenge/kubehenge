moved {
  from = proxmox_virtual_environment_pool.workload
  to   = module.account.proxmox_virtual_environment_pool.workload
}

moved {
  from = proxmox_virtual_environment_pool.templates
  to   = module.account.proxmox_virtual_environment_pool.templates
}

moved {
  from = proxmox_virtual_environment_role.audit
  to   = module.account.proxmox_virtual_environment_role.audit
}

moved {
  from = proxmox_virtual_environment_role.templates_audit
  to   = module.account.proxmox_virtual_environment_role.templates_audit
}

moved {
  from = proxmox_virtual_environment_role.allocate_space
  to   = module.account.proxmox_virtual_environment_role.allocate_space
}

moved {
  from = proxmox_virtual_environment_role.cluster_api_vms
  to   = module.account.proxmox_virtual_environment_role.cluster_api_vms
}

moved {
  from = proxmox_virtual_environment_role.cluster_api_templates
  to   = module.account.proxmox_virtual_environment_role.cluster_api_templates
}

moved {
  from = proxmox_virtual_environment_role.cluster_api_bootstrap
  to   = module.account.proxmox_virtual_environment_role.cluster_api_bootstrap
}

moved {
  from = proxmox_virtual_environment_role.cluster_api_network
  to   = module.account.proxmox_virtual_environment_role.cluster_api_network
}

moved {
  from = proxmox_virtual_environment_role.provisioner_network
  to   = module.account.proxmox_virtual_environment_role.provisioner_network
}

moved {
  from = proxmox_virtual_environment_role.cluster_vms
  to   = module.account.proxmox_virtual_environment_role.cluster_vms
}

moved {
  from = proxmox_virtual_environment_role.cluster_storage
  to   = module.account.proxmox_virtual_environment_role.cluster_storage
}

moved {
  from = proxmox_virtual_environment_role.provisioner_pools
  to   = module.account.proxmox_virtual_environment_role.provisioner_pools
}

moved {
  from = proxmox_virtual_environment_role.provisioner_users
  to   = module.account.proxmox_virtual_environment_role.provisioner_users
}

moved {
  from = proxmox_virtual_environment_role.provisioner_realm
  to   = module.account.proxmox_virtual_environment_role.provisioner_realm
}

moved {
  from = proxmox_virtual_environment_role.ha
  to   = module.account.proxmox_virtual_environment_role.ha
}

moved {
  from = proxmox_virtual_environment_role.etcd_restore
  to   = module.account.proxmox_virtual_environment_role.etcd_restore
}

moved {
  from = proxmox_virtual_environment_role.template_builder_vms
  to   = module.account.proxmox_virtual_environment_role.template_builder_vms
}

moved {
  from = proxmox_virtual_environment_role.template_builder_files
  to   = module.account.proxmox_virtual_environment_role.template_builder_files
}

moved {
  from = proxmox_virtual_environment_role.template_builder_network
  to   = module.account.proxmox_virtual_environment_role.template_builder_network
}

moved {
  from = proxmox_virtual_environment_user.cluster_api
  to   = module.account.proxmox_virtual_environment_user.cluster_api
}

moved {
  from = proxmox_virtual_environment_user.provisioner
  to   = module.account.proxmox_virtual_environment_user.provisioner
}

moved {
  from = proxmox_virtual_environment_user.ha
  to   = module.account.proxmox_virtual_environment_user.ha
}

moved {
  from = proxmox_virtual_environment_user.etcd_restore
  to   = module.account.proxmox_virtual_environment_user.etcd_restore
}

moved {
  from = proxmox_virtual_environment_user.template_builder
  to   = module.account.proxmox_virtual_environment_user.template_builder
}

moved {
  from = proxmox_virtual_environment_group.tokens
  to   = module.account.proxmox_virtual_environment_group.tokens
}

moved {
  from = proxmox_virtual_environment_group.clusters
  to   = module.account.proxmox_virtual_environment_group.clusters
}

moved {
  from = proxmox_virtual_environment_group.clusters_audit
  to   = module.account.proxmox_virtual_environment_group.clusters_audit
}

moved {
  from = proxmox_user_token.cluster_api
  to   = module.account.proxmox_user_token.cluster_api
}

moved {
  from = proxmox_user_token.provisioner
  to   = module.account.proxmox_user_token.provisioner
}

moved {
  from = proxmox_user_token.ha
  to   = module.account.proxmox_user_token.ha
}

moved {
  from = proxmox_user_token.etcd_restore
  to   = module.account.proxmox_user_token.etcd_restore
}

moved {
  from = proxmox_user_token.template_builder
  to   = module.account.proxmox_user_token.template_builder
}

moved {
  from = proxmox_acl.cluster_api
  to   = module.account.proxmox_acl.cluster_api
}

moved {
  from = proxmox_acl.clusters
  to   = module.account.proxmox_acl.clusters
}

moved {
  from = proxmox_acl.clusters_audit
  to   = module.account.proxmox_acl.clusters_audit
}

moved {
  from = proxmox_acl.ha
  to   = module.account.proxmox_acl.ha
}

moved {
  from = proxmox_acl.etcd_restore
  to   = module.account.proxmox_acl.etcd_restore
}

moved {
  from = proxmox_acl.provisioner
  to   = module.account.proxmox_acl.provisioner
}

moved {
  from = proxmox_acl.template_builder
  to   = module.account.proxmox_acl.template_builder
}
