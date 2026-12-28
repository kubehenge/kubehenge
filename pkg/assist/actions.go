// Package assist holds what AI assistants may do with Kubehenge.
package assist

// Category is a row of "What it may do".
type Category string

// The categories.
const (
	Read     Category = "Read"
	Logs     Category = "Logs"
	Secrets  Category = "Secrets"
	Care     Category = "Upkeep"
	Backup   Category = "Backup"
	Scale    Category = "Scale"
	Create   Category = "Create"
	Upgrade  Category = "Upgrade"
	Settings Category = "Settings"
	Repair   Category = "Machines"
	Destroy  Category = "Data loss"
	Trust    Category = "Security"
	Platform Category = "Appliance"
)

// Categories are the categories in the order they are shown.
var Categories = []Category{Read, Logs, Secrets, Care, Backup, Scale, Create, Upgrade, Settings, Repair, Destroy, Trust, Platform}

// Effect is what an action does to what there is.
type Effect string

// The effects. Loses is a cluster, machine, volume, backup or snapshot going, or a backup setting cut.
const (
	Reads   Effect = "reads"
	Changes Effect = "changes"
	Loses   Effect = "loses"
)

// State is what a choice sets a category to.
type State string

// The states. Read, Logs and Secrets are on or off, the others off, approval or allowed.
const (
	Off      State = "off"
	On       State = "on"
	Approval State = "approval"
	Allowed  State = "allowed"
)

// Action is one tool. Its Name is stable from the first release on.
type Action struct {
	Name     string
	Category Category
	// Switch is false for the tools that are always there.
	Switch      bool
	Effect      Effect
	Title       string
	Description string
	// Routes are the mux patterns of the interface that serve it.
	Routes []string
}

// ActionCredential stores and removes credentials.
const ActionCredential = "change_credential"

// The names of actions that are named in more than one place.
const (
	ActionAdd          = "add_nodes"
	ActionRemove       = "remove_nodes"
	ActionSettings     = "change_settings"
	ActionLossy        = "change_lossy_settings"
	ActionTrust        = "change_trusted_settings"
	ActionUpgrade      = "upgrade_cluster"
	ActionPause        = "pause_or_resume_cluster"
	ActionCreate       = "create_cluster"
	ActionSilence      = "silence_alerts"
	ActionContinue     = "continue_upgrade"
	ActionDefrag       = "defragment_etcd"
	ActionSnapshot     = "take_etcd_snapshot"
	ActionReplace      = "replace_machine"
	ActionDelete       = "delete_cluster"
	ActionDeleteBackup = "delete_backup"
	ActionRestoreEtcd  = "restore_etcd"
	ActionAbandon      = "abandon_deletion"
	ActionRollOut      = "roll_out_template"
)

// Routes that serve several actions.
const (
	patchCluster   = "PATCH /api/clusters/{namespace}/{name}"
	getCluster     = "GET /api/clusters/{namespace}/{name}"
	postSetup      = "POST /api/setup"
	putEtcdBackups = "PUT /api/appliance/etcd-backups"
	getNodes       = "GET /api/proxmox/nodes"
	getStorages    = "GET /api/proxmox/storages"
)

// Actions are every tool.
var Actions = []Action{
	{
		Name: "list_clusters", Category: Read, Switch: true, Effect: Reads,
		Title:       "List clusters",
		Description: "Lists the clusters you may see with their state. Needed only when you do not know a cluster's name.",
		Routes:      []string{"GET /api/clusters"},
	},
	{
		Name: "get_cluster", Category: Read, Switch: true, Effect: Reads,
		Title:       "Read a cluster",
		Description: "Gives one cluster's settings, machines and pools.",
		Routes:      []string{getCluster, "GET /api/clusters/{namespace}/{name}/gitops/key", "GET /api/clusters/{namespace}/{name}/certificates/ca", "GET /api/clusters/{namespace}/{name}/spec"},
	},
	{
		Name: "check_cluster_health", Category: Read, Switch: true, Effect: Reads,
		Title:       "Check health",
		Description: "Says what is wrong with a cluster or with all of them.",
		Routes:      []string{"GET /api/clusters/{namespace}/{name}/health", "GET /api/fleet/health"},
	},
	{
		Name: "check_upgrade", Category: Read, Switch: true, Effect: Reads,
		Title:       "Check an upgrade",
		Description: "Lists what stands in the way of a cluster's upgrade.",
		Routes:      []string{"GET /api/clusters/{namespace}/{name}/upgrade-checks"},
	},
	{
		Name: "get_history", Category: Read, Switch: true, Effect: Reads,
		Title:       "Read history",
		Description: "Gives the runs, events and activity of the clusters.",
		Routes:      []string{"GET /api/runs", "GET /api/activity", "GET /api/clusters/{namespace}/{name}/activity", "GET /api/clusters/{namespace}/{name}/events"},
	},
	{
		Name: "list_backups", Category: Read, Switch: true, Effect: Reads,
		Title:       "List backups",
		Description: "Lists backups, restores and etcd snapshots.",
		Routes:      []string{"GET /api/clusters/{namespace}/{name}/backups", "GET /api/clusters/{namespace}/{name}/backups/{backup}/namespaces", "GET /api/clusters/{namespace}/{name}/etcd-snapshots", "GET /api/removed-etcd-snapshots/{namespace}", "GET /api/appliance/etcd-backups/snapshots"},
	},
	{
		Name: "get_appliance", Category: Read, Switch: true, Effect: Reads,
		Title:       "Read the appliance",
		Description: "Gives the appliance's state, version, upgrades and notification targets.",
		Routes:      []string{"GET /api/setup", "GET /api/setup/health", "GET /api/appliance/upgrades", "GET /api/appliance/reboot-ready", "GET /api/appliance/etcd-backups", "GET /api/notifications", "GET /api/appliance/certificate", "GET /api/appliance/certificate/acme/providers", "GET /api/tokens"},
	},
	{
		Name: "get_capacity", Category: Read, Switch: true, Effect: Reads,
		Title:       "Read capacity",
		Description: "Gives the free room on the Proxmox VE nodes and storages.",
		Routes:      []string{getNodes, getStorages},
	},
	{
		Name: "list_templates", Category: Read, Switch: true, Effect: Reads,
		Title:       "List templates",
		Description: "Lists VM templates, their builds and the pinned releases.",
		Routes:      []string{"GET /api/templates", "GET /api/template-builds", "GET /api/release-pins"},
	},
	{
		Name: "get_setting_options", Category: Read, Switch: true, Effect: Reads,
		Title:       "Read setting options",
		Description: "Gives the values a cluster setting can take.",
		Routes:      []string{"GET /api/classes", "GET /api/versions/{distribution}", "GET /api/talos/releases", getNodes, getStorages, "GET /api/proxmox/nodes/{node}/bridges", "GET /api/proxmox/nodes/{node}/dns", "GET /api/proxmox/nodes/{node}/timezone", "POST /api/proxmox/nodes/{node}/bridges/{bridge}/free", "GET /api/proxmox/ha-rules", "GET /api/proxmox/datacenter-firewall", "GET /api/setup/vm-id-range"},
	},
	{
		Name: "propose_cluster", Category: Read, Switch: true, Effect: Reads,
		Title:       "Propose a cluster",
		Description: "Proposes a new cluster without creating it. A name and distribution are enough: choose them.",
		Routes:      []string{"POST /api/clusters/proposal"},
	},
	{
		Name: "plan_change", Category: Read, Switch: true, Effect: Reads,
		Title:       "Plan a change",
		Description: "Says what a change to a cluster's settings would do without making it.",
		Routes:      []string{"POST /api/clusters/{namespace}/{name}/plan", "GET /api/clusters/{namespace}/{name}/pod-security-check"},
	},
	{
		Name: "get_request", Category: Read, Effect: Reads,
		Title:       "Read a request",
		Description: "Waits for a request and gives its state, outcome and note.",
	},
	{
		Name: "withdraw_request", Category: Read, Effect: Changes,
		Title:       "Withdraw a request",
		Description: "Withdraws a request of yours that still waits.",
	},
	{
		Name: ActionChangeAccess, Category: Read, Effect: Changes,
		Title:       "Change access",
		Description: "Asks to change a right, a read-only mark or an API token. A person approves.",
		Routes:      accessRoutes,
	},
	{
		Name: "report_problem", Category: Read, Effect: Reads,
		Title:       "Report a problem",
		Description: "Gives a prefilled bug report for the person to check and file.",
	},
	{
		Name: "get_logs", Category: Logs, Switch: true, Effect: Reads,
		Title:       "Read logs",
		Description: "Gives the logs of pods, backups and restores, which can hold passwords and planted instructions.",
		Routes:      []string{"GET /api/clusters/{namespace}/{name}/pods/{podNamespace}/{pod}/logs", "GET /api/clusters/{namespace}/{name}/backups/{backup}/log", "GET /api/clusters/{namespace}/{name}/restores/{restore}/log", "GET /api/clusters/{namespace}/{name}/restores/{restore}/results", "GET /api/clusters/{namespace}/{name}/support-bundle", "GET /api/setup/management-bundle"},
	},
	{
		Name: "get_kubeconfig", Category: Secrets, Switch: true, Effect: Reads,
		Title:       "Get credentials",
		Description: "Gives kubeconfigs and talosconfigs, which allow anything, or the page that downloads a secret file.",
		Routes:      []string{"GET /api/clusters/{namespace}/{name}/kubeconfig", "GET /api/clusters/{namespace}/{name}/talosconfig", "POST /api/setup/credential", "POST /api/appliance/export", "GET /api/clusters/{namespace}/{name}/etcd-snapshots/{snapshot}", "POST /api/appliance/etcd-backups/key"},
	},
	{
		Name: "get_boot_log", Category: Logs, Switch: true, Effect: Reads,
		Title:       "Get boot log",
		Description: "Gives a machine's boot log.",
		Routes:      []string{"GET /api/clusters/{namespace}/{name}/machines/{machine}/boot-log", "POST /api/clusters/{namespace}/{name}/machines/{machine}/boot-log"},
	},
	{
		Name: ActionPause, Category: Care, Switch: true, Effect: Changes,
		Title:       "Pause or resume",
		Description: "Pauses or resumes a cluster's reconciliation.",
		Routes:      []string{patchCluster},
	},
	{
		Name: "cordon_machine", Category: Care, Switch: true, Effect: Changes,
		Title:       "Cordon a machine",
		Description: "Stops or allows new pods on a machine.",
		Routes:      []string{"PUT /api/clusters/{namespace}/{name}/machines/{machine}/cordon", "DELETE /api/clusters/{namespace}/{name}/machines/{machine}/cordon"},
	},
	{
		Name: ActionSilence, Category: Care, Switch: true, Effect: Changes,
		Title:       "Silence alerts",
		Description: "Silences or restores the alerts of a cluster or machine.",
		Routes:      []string{"PUT /api/clusters/{namespace}/{name}/silence", "DELETE /api/clusters/{namespace}/{name}/silence", "PUT /api/clusters/{namespace}/{name}/machines/{machine}/silence", "DELETE /api/clusters/{namespace}/{name}/machines/{machine}/silence"},
	},
	{
		Name: ActionDefrag, Category: Care, Switch: true, Effect: Changes,
		Title:       "Defragment etcd",
		Description: "Defragments a cluster's etcd database.",
		Routes:      []string{"POST /api/clusters/{namespace}/{name}/etcd-defrag"},
	},
	{
		Name: "test_notifications", Category: Care, Switch: true, Effect: Changes,
		Title:       "Test notifications",
		Description: "Sends a test to every notification target.",
		Routes:      []string{"POST /api/notifications/test"},
	},
	{
		Name: "back_up_cluster", Category: Backup, Switch: true, Effect: Changes,
		Title:       "Back up cluster",
		Description: "Takes a backup of a cluster now.",
		Routes:      []string{"POST /api/clusters/{namespace}/{name}/backups"},
	},
	{
		Name: ActionSnapshot, Category: Backup, Switch: true, Effect: Changes,
		Title:       "Take etcd snapshot",
		Description: "Takes a snapshot of a cluster's etcd now.",
		Routes:      []string{"POST /api/clusters/{namespace}/{name}/etcd-snapshots"},
	},
	{
		Name: "snapshot_management_cluster", Category: Backup, Switch: true, Effect: Changes,
		Title:       "Snapshot management cluster",
		Description: "Takes a snapshot of the management cluster's etcd now.",
		Routes:      []string{"POST /api/appliance/etcd-backups/snapshots"},
	},
	{
		Name: ActionAdd, Category: Scale, Switch: true, Effect: Changes,
		Title:       "Add nodes",
		Description: "Raises the wanted number of nodes in an existing pool.",
		Routes:      []string{patchCluster},
	},
	{
		Name: ActionCreate, Category: Create, Switch: true, Effect: Changes,
		Title:       "Create a cluster",
		Description: "Creates a new cluster.",
		Routes:      []string{"POST /api/clusters", "POST /api/cluster-specs", "POST /api/namespaces/{namespace}"},
	},
	{
		Name: ActionUpgrade, Category: Upgrade, Switch: true, Effect: Changes,
		Title:       "Upgrade a cluster",
		Description: "Upgrades a cluster's Kubernetes or node OS release.",
		Routes:      []string{patchCluster},
	},
	{
		Name: ActionContinue, Category: Upgrade, Switch: true, Effect: Changes,
		Title:       "Continue an upgrade",
		Description: "Retries a held upgrade, accepts what stands in its way or applies waiting add-on changes now.",
		Routes:      []string{"DELETE /api/clusters/{namespace}/{name}/talos-upgrade-failure", "POST /api/clusters/{namespace}/{name}/addon-changes", "POST /api/clusters/{namespace}/{name}/upgrade-checks/accept"},
	},
	{
		Name: ActionSettings, Category: Settings, Switch: true, Effect: Changes,
		Title:       "Change settings",
		Description: "Changes cluster settings that lose nothing and widen no trust.",
		Routes:      []string{patchCluster},
	},
	{
		Name: ActionRemove, Category: Repair, Switch: true, Effect: Loses,
		Title:       "Remove nodes",
		Description: "Lowers a pool's number of nodes or removes a named machine.",
		Routes:      []string{patchCluster, "DELETE /api/clusters/{namespace}/{name}/machines/{machine}"},
	},
	{
		Name: "reboot_machine", Category: Repair, Switch: true, Effect: Changes,
		Title:       "Reboot a machine",
		Description: "Reboots one machine of a cluster.",
		Routes:      []string{"POST /api/clusters/{namespace}/{name}/machines/{machine}/reboot"},
	},
	{
		Name: ActionReplace, Category: Repair, Switch: true, Effect: Loses,
		Title:       "Replace a machine",
		Description: "Has a machine replaced, or takes that back before it starts.",
		Routes:      []string{"PUT /api/clusters/{namespace}/{name}/machines/{machine}/replacement", "DELETE /api/clusters/{namespace}/{name}/machines/{machine}/replacement"},
	},
	{
		Name: ActionDelete, Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Delete a cluster",
		Description: "Deletes a cluster with its VMs and volumes.",
		Routes:      []string{"DELETE /api/clusters/{namespace}/{name}"},
	},
	{
		Name: ActionDeleteBackup, Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Delete a backup",
		Description: "Deletes a backup or the etcd snapshots of a removed cluster.",
		Routes:      []string{"DELETE /api/clusters/{namespace}/{name}/backups/{backup}", "DELETE /api/removed-etcd-snapshots/{namespace}/{name}"},
	},
	{
		Name: "restore_backup", Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Restore a backup",
		Description: "Restores a cluster's objects and volumes from a backup.",
		Routes:      []string{"POST /api/clusters/{namespace}/{name}/restores"},
	},
	{
		Name: ActionRestoreEtcd, Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Restore etcd",
		Description: "Restores a cluster's etcd from a snapshot and loses what came after.",
		Routes:      []string{"GET /api/clusters/{namespace}/{name}/etcd-snapshots/{snapshot}/restore-plan", "POST /api/clusters/{namespace}/{name}/etcd-restores"},
	},
	{
		Name: "recover_control_plane", Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Recover control plane",
		Description: "Rebuilds a control plane that lost its majority.",
		Routes:      []string{"GET /api/clusters/{namespace}/{name}/control-plane-recovery", "POST /api/clusters/{namespace}/{name}/control-plane-recovery"},
	},
	{
		Name: "forget_machine", Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Drop a lost machine",
		Description: "Gives up on a machine whose Proxmox VE node is gone.",
		Routes:      []string{"PUT /api/clusters/{namespace}/{name}/machines/{machine}/forgotten"},
	},
	{
		Name: ActionAbandon, Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Force stuck deletion",
		Description: "Gives up on a stuck deletion and leaves what it could not remove.",
		Routes:      []string{"POST /api/clusters/{namespace}/{name}/abandon-deletion"},
	},
	{
		Name: ActionLossy, Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Settings that delete",
		Description: "Changes settings that remove a node, a volume or a backup safeguard.",
		Routes:      []string{patchCluster, putEtcdBackups, "DELETE /api/appliance/etcd-backups"},
	},
	{
		Name: ActionTrust, Category: Trust, Switch: true, Effect: Changes,
		Title:       "Change trusted settings",
		Description: "Changes settings that can run code, weaken a guard or send data elsewhere.",
		Routes:      []string{patchCluster, "POST /api/clusters/{namespace}/{name}/gitops/trust-host-key"},
	},
	{
		Name: "rotate_deploy_key", Category: Trust, Switch: true, Effect: Changes,
		Title:       "Rotate deploy key",
		Description: "Replaces the key GitOps reads a cluster's repository with.",
		Routes:      []string{"POST /api/clusters/{namespace}/{name}/gitops/rotate-key"},
	},
	{
		Name: "set_release_pin", Category: Trust, Switch: true, Effect: Changes,
		Title:       "Pin a release",
		Description: "Adds, checks or removes a pinned RKE2 or k3s release.",
		Routes:      []string{"POST /api/release-pins/check", "POST /api/release-pins", "DELETE /api/release-pins/{version}"},
	},
	{
		Name: "upgrade_appliance", Category: Platform, Switch: true, Effect: Changes,
		Title:       "Upgrade the appliance",
		Description: "Upgrades the Kubehenge appliance.",
		Routes:      []string{"POST /api/appliance/upgrades"},
	},
	{
		Name: "set_appliance_upgrades", Category: Platform, Switch: true, Effect: Changes,
		Title:       "Set appliance upgrades",
		Description: "Sets when the appliance and management cluster upgrade by themselves.",
		Routes:      []string{"PUT /api/appliance/upgrades/settings", "PUT /api/appliance/upgrades/management", "DELETE /api/appliance/upgrades/management", "POST /api/appliance/upgrades/management/token"},
	},
	{
		Name: "change_management_cluster", Category: Platform, Switch: true, Effect: Changes,
		Title:       "Change management cluster",
		Description: "Sets up or changes the management cluster, takes it over, imports its state or replaces its keys, and sets up its etcd backups.",
		Routes:      []string{postSetup, "POST /api/setup/check", "POST /api/setup/time-zone", "POST /api/setup/site-ca-roll", putEtcdBackups, "POST /api/setup/take-over", "POST /api/setup/reconnect", "POST /api/setup/cancel", "PUT /api/setup/state-passphrase", "POST /api/appliance/spec-key/rotation", "POST /api/appliance/import"},
	},
	{
		Name: "build_template", Category: Platform, Switch: true, Effect: Changes,
		Title:       "Build a template",
		Description: "Builds VM templates.",
		Routes:      []string{"POST /api/templates", "POST /api/templates/refresh", "POST /api/template-builds"},
	},
	{
		Name: ActionRollOut, Category: Platform, Switch: true, Effect: Changes,
		Title:       "Roll out template",
		Description: "Replaces nodes so that they run a newer template.",
		Routes:      []string{"POST /api/templates/{vmid}/rollout"},
	},
	{
		Name: "delete_template", Category: Platform, Switch: true, Effect: Loses,
		Title:       "Delete a template",
		Description: "Deletes a VM template.",
		Routes:      []string{"DELETE /api/templates/{vmid}"},
	},
	{
		Name: "add_appliance_backup", Category: Platform, Switch: true, Effect: Changes,
		Title:       "Back up appliance",
		Description: "Adds a Proxmox VE backup job for the appliance.",
		Routes:      []string{"POST /api/appliance/backup-job"},
	},
	{
		Name: "change_certificate", Category: Platform, Switch: true, Effect: Changes,
		Title:       "Change certificate",
		Description: "Changes the interface's certificate or address. A person enters any key or credential.",
		Routes:      []string{"PUT /api/appliance/certificate", "DELETE /api/appliance/certificate", "POST /api/appliance/certificate/self-signed", "POST /api/appliance/certificate/appliance-ca", "PUT /api/appliance/certificate/address", "PUT /api/appliance/certificate/acme", "POST /api/appliance/certificate/acme/order"},
	},
	{
		Name: ActionCredential, Category: Trust, Switch: true, Effect: Changes,
		Title:       "Change a credential",
		Description: "Stores or removes a credential of a cluster or of the appliance, or the key of a backup target. A person enters it.",
		Routes:      []string{"PUT /api/backup-targets/{target}/key", "DELETE /api/backup-targets/{target}/key", "PUT /api/credentials/{purpose}", "DELETE /api/credentials/{purpose}", "PUT /api/clusters/{namespace}/{name}/credentials/{purpose}", "DELETE /api/clusters/{namespace}/{name}/credentials/{purpose}", "POST /api/clusters/{namespace}/{name}/secrets"},
	},
	{
		Name: "recover_management_cluster", Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Recover management cluster",
		Description: "Restores, recreates or recovers the management cluster from a snapshot.",
		Routes:      []string{"POST /api/appliance/etcd-backups/snapshots/{name}/restore", "POST /api/appliance/etcd-backups/snapshots/{name}/recreate", "POST /api/appliance/etcd-backups/recover"},
	},
	{
		Name: "remove_management_cluster", Category: Destroy, Switch: true, Effect: Loses,
		Title:       "Remove management cluster",
		Description: "Removes the management cluster, which must hold no other cluster.",
		Routes:      []string{"POST /api/setup/remove"},
	},
}

// Choice is one of the answers to "What it may do".
type Choice struct {
	Name   string             `json:"name"`
	States map[Category]State `json:"states"`
}

// Choices are the four answers, from the narrowest to the widest.
var Choices = []Choice{
	choice("Look only", Off, Off, Off),
	choice("Ask me first", Approval, Approval, Approval),
	choice("Routine on its own", Allowed, Approval, Approval),
	choice("Full control", Allowed, Allowed, Allowed),
}

// choice sets care to Care and Backup, changes to Scale to Repair, and guarded to Destroy, Trust and Platform.
func choice(name string, care, changes, guarded State) Choice {
	return Choice{Name: name, States: map[Category]State{
		Read: On, Logs: On, Secrets: Off,
		Care: care, Backup: care,
		Scale: changes, Create: changes, Upgrade: changes, Settings: changes, Repair: changes,
		Destroy: guarded, Trust: guarded, Platform: guarded,
	}}
}
