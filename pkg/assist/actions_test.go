package assist

import (
	"slices"
	"strings"
	"testing"
)

func TestTheTableNamesEveryToolOnce(t *testing.T) {
	t.Parallel()
	want := map[Category]string{ //nolint:gosec // tool names, no credentials
		Read: "list_clusters get_cluster check_cluster_health check_upgrade get_history list_backups get_appliance " +
			"get_capacity list_templates get_setting_options propose_cluster plan_change get_request withdraw_request change_access report_problem",
		Logs:     "get_logs get_boot_log",
		Secrets:  "get_kubeconfig",
		Care:     "pause_or_resume_cluster cordon_machine silence_alerts defragment_etcd test_notifications",
		Backup:   "back_up_cluster take_etcd_snapshot snapshot_management_cluster",
		Scale:    "add_nodes",
		Create:   "create_cluster",
		Upgrade:  "upgrade_cluster continue_upgrade",
		Settings: "change_settings",
		Repair:   "remove_nodes reboot_machine replace_machine",
		Destroy: "delete_cluster delete_backup restore_backup restore_etcd recover_control_plane forget_machine " +
			"abandon_deletion change_lossy_settings recover_management_cluster remove_management_cluster",
		Trust: "change_trusted_settings rotate_deploy_key set_release_pin change_credential",
		Platform: "change_plugin upgrade_appliance set_appliance_upgrades change_management_cluster build_template roll_out_template " +
			"delete_template add_appliance_backup change_certificate",
	}
	got := make(map[Category][]string)
	for _, a := range Actions {
		got[a.Category] = append(got[a.Category], a.Name)
		always := slices.Contains([]string{"get_request", "withdraw_request", ActionChangeAccess, "report_problem"}, a.Name)
		if a.Switch == always {
			t.Errorf("%s: switch = %t", a.Name, a.Switch)
		}
		if a.Title == "" || !strings.HasSuffix(a.Description, ".") {
			t.Errorf("%s has no title or sentence", a.Name)
		}
	}
	for _, c := range Categories {
		if names := strings.Join(got[c], " "); names != want[c] {
			t.Errorf("%s holds %q, want %q", c, names, want[c])
		}
	}
	if len(got) != len(Categories) {
		t.Errorf("actions are in %d categories of %d", len(got), len(Categories))
	}
}

func TestEveryChoiceSetsEveryCategory(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"Look only":          "on,on,off,off,off,off,off,off,off,off,off,off,off",
		"Ask me first":       "on,on,off,approval,approval,approval,approval,approval,approval,approval,approval,approval,approval",
		"Routine on its own": "on,on,off,allowed,allowed,approval,approval,approval,approval,approval,approval,approval,approval",
		"Full control":       "on,on,off,allowed,allowed,allowed,allowed,allowed,allowed,allowed,allowed,allowed,allowed",
	}
	for _, c := range Choices {
		states := make([]string, 0, len(Categories))
		for _, category := range Categories {
			states = append(states, string(c.States[category]))
		}
		if got := strings.Join(states, ","); got != want[c.Name] {
			t.Errorf("%s = %q, want %q", c.Name, got, want[c.Name])
		}
	}
	if len(Choices) != len(want) {
		t.Errorf("%d choices", len(Choices))
	}
}
