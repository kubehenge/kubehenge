package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/utils/ptr"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	stepAddonChanges = "addon-changes"
	stepTalosUpgrade = "talos-upgrade"
	answerStop       = "stop"

	actionRestoreBackup = "restore_backup"
	actionRestoreEtcd   = "restore_etcd"
	settingReplicas     = "controlPlaneReplicas"
	silenceShift        = 8 * time.Hour
	silenceDay          = 24 * time.Hour
)

var errStopped = errors.New("nothing changed: they said stop")

func option(value, means string) assist.Option { return assist.Option{Value: value, Means: means} }

// answered asks for a consequence until the call holds one of the answers that fit now.
func mustAnswer(a *assist.Args, name, question string, options ...assist.Option) error {
	if slices.ContainsFunc(options, func(o assist.Option) bool { return o.Value == a.Answers[name] }) {
		return nil
	}
	return &assist.Question{Argument: "answers." + name, Question: question, Options: options}
}

func acceptOrStop(a *assist.Args, name, question string) error {
	if err := mustAnswer(a, name, question, option("accept", "Go on"), option(answerStop, "Change nothing")); err != nil {
		return err
	}
	if a.Answers[name] == answerStop {
		return errStopped
	}
	return nil
}

// picked keeps value when it is one of the options, fills it in when there is only one, and asks otherwise.
func picked(value *string, argument, question string, options []assist.Option) error {
	switch {
	case slices.ContainsFunc(options, func(o assist.Option) bool { return o.Value == *value }):
		return nil
	case *value == "" && len(options) == 1:
		*value = options[0].Value
		return nil
	}
	return &assist.Question{Argument: argument, Question: question, Options: options}
}

// theCluster is the call's cluster, nil when it names none that can be read. The preview says why.
func theCluster(ctx context.Context, u user, a *assist.Args) *clusterv1.Cluster {
	c := &clusterv1.Cluster{}
	if u.kube == nil || a.Cluster == "" || u.kube.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: a.Cluster}, c) != nil {
		return nil
	}
	return c
}

// settle fills in what has only one value and asks for what the call still lacks to be a request.
func (s *Server) settle(ctx context.Context, u user, action string, a *assist.Args) error {
	body := map[string]any{}
	if len(a.Body) > 0 && json.Unmarshal(a.Body, &body) != nil {
		return nil //nolint:nilerr // the replay says what is wrong with it
	}
	if action == createClusterAction {
		// A spec holds every setting of its cluster.
		if body["spec"] != nil {
			return nil
		}
		return s.settleCreate(ctx, u, a, body)
	}
	if action == "recover_management_cluster" && a.Step != "recover" {
		return s.settleManagementSnapshot(ctx, a)
	}
	c := theCluster(ctx, u, a)
	if c == nil {
		return nil
	}
	var err error
	switch action {
	case "cordon_machine", "reboot_machine", "replace_machine", "recover_control_plane", "forget_machine":
		return settleMachine(ctx, u, c, a)
	case "add_nodes", "remove_nodes":
		if a.Machine != "" {
			return settleMachine(ctx, u, c, a)
		}
		err = settlePools(c, a, body)
	case "upgrade_cluster":
		return s.settleVersion(ctx, c, a)
	case "continue_upgrade":
		return settleUpgradeStep(c, a)
	case actionRestoreBackup:
		err = s.settleBackup(ctx, u, c, body)
	case actionRestoreEtcd:
		return s.settleSnapshot(ctx, u, c, a)
	case "silence_alerts":
		if change, ok := body["change"].(bool); a.Undo || body["until"] != nil || ok && change {
			return nil
		}
		at := func(d time.Duration) string { return s.now().Add(d).UTC().Truncate(time.Minute).Format(time.RFC3339) }
		return &assist.Question{Argument: "until", Question: "Silence the alerts until when?", Options: []assist.Option{
			option(at(time.Hour), "One hour"), option(at(silenceShift), "Eight hours"), option(at(silenceDay), "One day"),
		}}
	default:
		return nil
	}
	if err != nil || len(body) == 0 {
		return err
	}
	if a.Body, err = json.Marshal(body); err != nil {
		return fmt.Errorf("writing the settings: %w", err)
	}
	return nil
}

func settleMachine(ctx context.Context, u user, c *clusterv1.Cluster, a *assist.Args) error {
	var list clusterv1.MachineList
	if err := u.kube.List(ctx, &list, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return fmt.Errorf("reading the machines: %w. Ask again in a minute", err)
	}
	if len(list.Items) == 0 {
		return nil
	}
	options := make([]assist.Option, 0, len(list.Items))
	for i := range list.Items {
		m := &list.Items[i]
		role := "Worker"
		if _, is := m.Labels[clusterv1.MachineControlPlaneLabel]; is {
			role = "Control plane"
		}
		options = append(options, option(m.Name, role+", "+cmp.Or(m.Status.Phase, "unknown")))
	}
	return picked(&a.Machine, "machine", "Which machine of "+c.Name+"?", options)
}

// textOf and objectOf are a setting of the wanted kind, empty otherwise.
func textOf(body map[string]any, key string) string {
	if text, ok := body[key].(string); ok {
		return text
	}
	return ""
}

func objectOf(body map[string]any, key string) map[string]any {
	if object, ok := body[key].(map[string]any); ok {
		return object
	}
	return nil
}

// settlePools turns a pool and its count into the change's workers, and asks for what is missing.
func settlePools(c *clusterv1.Cluster, a *assist.Args, body map[string]any) error {
	workers := objectOf(body, "workerPools")
	pools := provisioner.TopologyPools(c)
	options := make([]assist.Option, 0, len(pools))
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		md := &c.Spec.Topology.Workers.MachineDeployments[i]
		options = append(options, option(md.Name, fmt.Sprintf("%d workers", ptr.Deref(md.Replicas, 0))))
	}
	if len(body) == 0 || body["pool"] != nil || body["count"] != nil {
		name := textOf(body, "pool")
		for named := range poolsNamed(c, map[string]bool{name: true}, map[string][]string{}) {
			name = named
		}
		if err := picked(&name, "pool", "Which pool of "+c.Name+"?", options); err != nil {
			return err
		}
		n, given := body["count"]
		if !given {
			return &assist.Question{Argument: "count", Question: "How many workers shall pool " + name + " have afterwards?"}
		}
		workers = map[string]any{name: n}
		body["workerPools"] = workers
		delete(body, "pool")
		delete(body, "count")
	}
	for given := range poolsNamed(c, workers, map[string][]string{}) {
		if !slices.Contains(pools, given) {
			return &assist.Question{Argument: "pool", Question: c.Name + " has no pool " + given + ". Which one?", Options: options}
		}
		if err := turnOffAutoscaling(c, a, body, given); err != nil {
			return err
		}
	}
	return nil
}

// turnOffAutoscaling asks before it sets the workers of an autoscaled pool.
func turnOffAutoscaling(c *clusterv1.Cluster, a *assist.Args, body map[string]any, pool string) error {
	autoscaling := objectOf(body, "autoscaling")
	if _, set := autoscaling[pool]; set || !isAutoscaled(c, pool) {
		return nil
	}
	err := mustAnswer(a, "autoscaling", "Pool "+pool+" is autoscaled. Switch autoscaling off to set its workers?",
		option("turn_off", "Switch it off"), option(answerStop, "Change nothing"))
	if err != nil {
		return err
	}
	if a.Answers["autoscaling"] == answerStop {
		return errStopped
	}
	if autoscaling == nil {
		autoscaling = map[string]any{}
		body["autoscaling"] = autoscaling
	}
	autoscaling[pool] = nil
	return nil
}

// publishedFor are the releases a cluster of the class may run.
func (s *Server) publishedFor(ctx context.Context, class string, nodeOS templates.NodeOS) []string {
	d, _ := distribution(class)
	if d == string(templates.Kubeadm) {
		return s.kubeadmVersions(ctx, nodeOS).Versions
	}
	view := s.publishedVersions(ctx, d)
	return slices.Concat(view.Versions, view.Older)
}

func (s *Server) settleVersion(ctx context.Context, c *clusterv1.Cluster, a *assist.Args) error {
	nodeOS, err := provisioner.ClusterNodeOS(c)
	if err != nil {
		return nil //nolint:nilerr // the preview says what is wrong with the node OS
	}
	var options []assist.Option
	for _, v := range s.publishedFor(ctx, c.Spec.Topology.ClassRef.Name, nodeOS) {
		if v != c.Spec.Topology.Version && checkUpgrade(c, v) == "" {
			options = append(options, option(v, v))
		}
	}
	switch {
	case len(options) == 0 && a.Version == "":
		return errors.New("no newer version fits " + c.Name + ": it runs " + c.Spec.Topology.Version)
	case len(options) == 0 || checkUpgrade(c, a.Version) == "":
		return nil
	}
	return picked(&a.Version, settingVersion, "Upgrade "+c.Name+" to which version?", options)
}

func settleUpgradeStep(c *clusterv1.Cluster, a *assist.Args) error {
	changes := addonChangesOf(c)
	addons := changes != nil && len(changes.Changes) > 0
	talos := c.Annotations[provisioner.TalosUpgradeFailedAnnotation] != ""
	switch {
	case a.Step == stepTalosUpgrade:
		a.Step = ""
	case a.Step != "" || !addons:
	case !talos:
		a.Step = stepAddonChanges
	default:
		return &assist.Question{Argument: "step", Question: "Continue which step of " + c.Name + "?", Options: []assist.Option{
			option(stepTalosUpgrade, "Retry the failed Talos upgrade"), option(stepAddonChanges, "Apply the add-on changes"),
		}}
	}
	return nil
}

// backupList are the cluster's completed backups, newest first.
func (s *Server) backupList(ctx context.Context, u user, c *clusterv1.Cluster) ([]backupView, error) {
	ctx, cancel := context.WithTimeout(ctx, veleroTimeout)
	defer cancel()
	v, why, err := s.velero(ctx, u, c, provisioner.IdentityBackups)
	switch {
	case err != nil:
		return nil, fmt.Errorf("reading the backups: %w", err)
	case v == nil:
		return nil, errors.New(why)
	}
	_, all, err := readBackupRuns(ctx, v)
	return slices.DeleteFunc(all, func(b backupView) bool { return b.Phase != veleroCompleted }), err
}

func dated(at *time.Time) string {
	if at == nil {
		return "Not dated"
	}
	return at.UTC().Format("2 January 2006 15:04") + " UTC"
}

func (s *Server) settleBackup(ctx context.Context, u user, c *clusterv1.Cluster, body map[string]any) error {
	name := textOf(body, runBackup)
	if name != "" {
		return nil
	}
	list, err := s.backupList(ctx, u, c)
	if err != nil || len(list) == 0 {
		return fmt.Errorf("%s has no backup that can be read. Call list_backups", c.Name)
	}
	var options []assist.Option
	for i := range list {
		options = append(options, option(list[i].Name, dated(list[i].Started)))
	}
	if err := picked(&name, runBackup, "Restore which backup of "+c.Name+"?", options); err != nil {
		return err
	}
	body[runBackup] = name
	return nil
}

func (s *Server) settleSnapshot(ctx context.Context, u user, c *clusterv1.Cluster, a *assist.Args) error {
	if a.Snapshot != "" {
		return nil
	}
	settings, _ := provisioner.EtcdSnapshotsOf(c)
	list, err := s.listSnapshots(ctx, u, c, settings.Target)
	if err != nil || len(list) == 0 {
		return fmt.Errorf("%s has no etcd snapshot that can be read. Call list_backups", c.Name)
	}
	var options []assist.Option
	for i := range list {
		options = append(options, option(list[i].Name, dated(&list[i].Time)))
	}
	return picked(&a.Snapshot, "snapshot", "Restore which etcd snapshot of "+c.Name+"?", options)
}

func (s *Server) settleManagementSnapshot(ctx context.Context, a *assist.Args) error {
	if a.Snapshot != "" || s.Appliance == nil {
		return nil
	}
	list, err := s.Appliance.ListEtcdSnapshots(ctx)
	if err != nil || len(list) == 0 {
		return errors.New("the management cluster has no etcd snapshot that can be read. Call list_backups with view management")
	}
	var options []assist.Option
	for i := range list {
		options = append(options, option(list[i].Name, dated(&list[i].Time)))
	}
	return picked(&a.Snapshot, "snapshot", "Recover the management cluster from which etcd snapshot?", options)
}

func (s *Server) settleCreate(ctx context.Context, u user, a *assist.Args, body map[string]any) error {
	var classes clusterv1.ClusterClassList
	if u.kube == nil || u.kube.List(ctx, &classes, client.InNamespace(s.ClassNamespace)) != nil {
		classes.Items = nil
	}
	for _, name := range []string{"name", "class", settingVersion, settingReplicas} {
		if body[name] != nil && body[name] != "" {
			continue
		}
		value := ""
		options := s.createChoices(ctx, name, textOf(body, "class"), classes.Items)
		if err := picked(&value, name, "Which "+name+" shall the new cluster have?", options); err != nil {
			return err
		}
		body[name] = value
	}
	if err := s.askTemplate(ctx, a, body); err != nil {
		return err
	}
	class := textOf(body, "class")
	if i := slices.IndexFunc(classes.Items, func(c clusterv1.ClusterClass) bool { return c.Name == class }); i >= 0 {
		if err := s.settleTies(ctx, u, &classes.Items[i], body); err != nil {
			return err
		}
	}
	filled, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("writing the new cluster: %w", err)
	}
	a.Body = filled
	return nil
}

// createChoices are the values one of a new cluster's own fields may take, none for its name.
func (s *Server) createChoices(ctx context.Context, field, class string, classes []clusterv1.ClusterClass) []assist.Option {
	var options []assist.Option
	switch field {
	case "class":
		for i := range classes {
			if d, ok := distribution(classes[i].Name); ok {
				options = append(options, option(classes[i].Name, templates.Distribution(d).Title()))
			}
		}
	case settingVersion:
		for _, v := range s.publishedFor(ctx, class, templates.DefaultNodeOS) {
			options = append(options, option(v, v))
		}
	case settingReplicas:
		for _, n := range []int{1, 3, 5} {
			options = append(options, option(strconv.Itoa(n), strconv.Itoa(n)+" control planes"))
		}
	}
	return options
}

// askTemplate asks whether to build the node template a kubeadm cluster still lacks.
func (s *Server) askTemplate(ctx context.Context, a *assist.Args, body map[string]any) error {
	class, version := textOf(body, "class"), textOf(body, settingVersion)
	if d, _ := distribution(class); d != string(templates.Kubeadm) || objectOf(body, "variables")[provisioner.NodeOSVariable] != nil ||
		slices.Contains(s.publishedFor(ctx, class, templates.DefaultNodeOS), version) {
		return nil
	}
	err := mustAnswer(a, "template", "No template runs "+version+" yet. Build one first?",
		option("build", "Call build_template, then create the cluster"))
	if err != nil {
		return err
	}
	return errors.New("nothing changed: call build_template for " + version + ", then create_cluster again")
}

// settleTies fills each setting of the class that has one possible value and asks for one with several.
func (s *Server) settleTies(ctx context.Context, u user, class *clusterv1.ClusterClass, body map[string]any) error {
	variables := objectOf(body, "variables")
	if variables == nil {
		variables = map[string]any{}
	}
	set := false
	for i := range class.Spec.Variables {
		changed, err := s.settleSetting(ctx, u, &class.Spec.Variables[i], variables)
		if err != nil {
			return err
		}
		set = set || changed
	}
	releases := class.Annotations[provisioner.TalosTemplatesAnnotation]
	if d, _ := distribution(class.Name); releases != "" && d == string(templates.Talos) {
		changed, err := tie(variables, provisioner.TalosVersionVariable, "variables."+provisioner.TalosVersionVariable,
			"Which Talos release shall it run?", strings.Split(releases, ","))
		if err != nil {
			return err
		}
		set = set || changed
	}
	if set {
		body["variables"] = variables
	}
	return nil
}

func (s *Server) settleSetting(ctx context.Context, u user, v *clusterv1.ClusterClassVariable, variables map[string]any) (bool, error) {
	schema := &v.Schema.OpenAPIV3Schema
	switch v.Name {
	case "storage":
		return tie(variables, v.Name, "variables.storage", "Which storage shall its disks be on?",
			s.storageChoices(ctx, u, enumOf(schema.Enum)))
	case settingNetwork:
		network := objectOf(variables, v.Name)
		if network == nil {
			network = map[string]any{}
		}
		bridge := schema.Properties["bridge"]
		changed, err := tie(network, "bridge", "variables.network.bridge", "Which bridge shall its machines be on?",
			s.bridgeChoices(ctx, u, enumOf(bridge.Enum)))
		if changed {
			variables[v.Name] = network
		}
		return changed, err
	case "cni":
		if ptr.Deref(v.Required, false) && schema.Default == nil {
			return tie(variables, v.Name, "variables.cni", "Which CNI shall it have?", enumOf(schema.Enum))
		}
	}
	return false, nil
}

// tie sets in[key] to its only value, or asks which of several.
func tie(in map[string]any, key, argument, question string, values []string) (bool, error) {
	if len(values) == 0 {
		return false, nil
	}
	options := make([]assist.Option, len(values))
	for i, v := range values {
		options[i] = option(v, v)
	}
	value := textOf(in, key)
	if err := picked(&value, argument, question, options); err != nil {
		return false, err
	}
	in[key] = value
	return true, nil
}

func enumOf(values []apiextensionsv1.JSON) []string {
	var out []string
	for _, v := range values {
		var text string
		if json.Unmarshal(v.Raw, &text) == nil {
			out = append(out, text)
		}
	}
	return out
}

// storageChoices are the storages a new cluster's disks may go on.
func (s *Server) storageChoices(ctx context.Context, u user, allowed []string) []string {
	views, err := s.userStorages(ctx, u)
	if err != nil {
		return nil
	}
	var out []string
	for i := range views {
		name := views[i].Storage.Storage
		if views[i].Usable && (allowed == nil || slices.Contains(allowed, name)) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// bridgeChoices are the bridges a new cluster's machines may go on.
func (s *Server) bridgeChoices(ctx context.Context, u user, allowed []string) []string {
	nodes, err := s.Accounts.Nodes(ctx, u.ticket)
	if err != nil {
		return allowed
	}
	usable := map[string]bool{}
	for i := range nodes {
		views, err := s.userBridges(ctx, u, nodes[i].Node)
		if err != nil {
			continue
		}
		for j := range views {
			usable[views[j].Bridge.Bridge] = usable[views[j].Bridge.Bridge] || views[j].Usable
		}
	}
	var out []string
	if allowed != nil {
		for _, name := range allowed {
			if seenUsable, seen := usable[name]; seenUsable || !seen {
				out = append(out, name)
			}
		}
		return out
	}
	for name, ok := range usable {
		if ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// instead answers a backup asked of a cluster that has nowhere to put one.
func instead(ctx context.Context, u user, action string, a *assist.Args) error {
	c := theCluster(ctx, u, a)
	if action != "back_up_cluster" || c == nil || backupsOf(c).Enabled {
		return nil
	}
	err := mustAnswer(a, "instead", c.Name+" has no backup target. Set one on its Backups page, or take an etcd snapshot now?",
		option("etcd_snapshot", "Take an etcd snapshot"), option(answerStop, "Change nothing"))
	if err != nil {
		return err
	}
	if a.Answers["instead"] == answerStop {
		return errStopped
	}
	return errors.New("nothing changed: call take_etcd_snapshot")
}

// consequences asks what the person may know and Kubehenge does not, after the preview.
func (s *Server) consequences(ctx context.Context, u user, action string, a *assist.Args, p *preview) error {
	if i := slices.IndexFunc(p.Warnings, func(w previewWarning) bool { return w.Code == warnFindings }); i >= 0 {
		return acceptOrStop(a, "findings", "The upgrade checks found this: "+p.Warnings[i].Text+" Go on?")
	}
	c := theCluster(ctx, u, a)
	if c == nil {
		return nil
	}
	switch action {
	case deleteClusterAction:
		if err := s.askBackup(ctx, u, c, a); err != nil {
			return err
		}
		return askSnapshots(c, a, p)
	case actionRestoreBackup, actionRestoreEtcd:
		if meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterControlPlaneAvailableCondition) {
			return s.askBackup(ctx, u, c, a)
		}
	case "delete_backup":
		if list, err := s.backupList(ctx, u, c); err == nil && a.Step == "" && len(list) == 1 && list[0].Name == a.Backup {
			return mustAnswer(a, assist.AnswerLastBackup, a.Backup+" is the last backup of "+c.Name+". Delete it anyway?",
				option("delete", "Delete it"), option(assist.BackUpFirst, "Back up, then delete"))
		}
	case "abandon_deletion":
		var stays []string
		for _, item := range p.Kept {
			stays = append(stays, item.Kind+" "+item.Name)
		}
		return acceptOrStop(a, "left_behind", "These stay in Proxmox VE: "+strings.Join(stays, ", ")+". Accept that?")
	}
	return nil
}

func (s *Server) askBackup(ctx context.Context, u user, c *clusterv1.Cluster, a *assist.Args) error {
	question := c.Name + " has no backup target. Set one on its Backups page first, or go on without a backup?"
	options := []assist.Option{option("have_one", "There is one already"), option(effectNone, "No backup")}
	if backupsOf(c).Enabled {
		question = "Back up " + c.Name + " first?"
		switch list, err := s.backupList(ctx, u, c); {
		case err != nil:
		case len(list) == 0:
			question += " It has no backup yet."
		default:
			question += " The last backup is from " + dated(list[0].Started) + "."
		}
		options = append([]assist.Option{option(assist.BackupTakeFirst, "Back up first, as part of this request")}, options...)
	}
	return mustAnswer(a, assist.AnswerBackup, question, options...)
}

func askSnapshots(c *clusterv1.Cluster, a *assist.Args, p *preview) error {
	var body map[string]any
	if len(a.Body) > 0 && json.Unmarshal(a.Body, &body) != nil {
		return nil //nolint:nilerr // the preview says what is wrong with it
	}
	has := slices.ContainsFunc(append(slices.Clone(p.Kept), p.Lost...), func(i previewItem) bool { return i.Kind == "Snapshot" })
	if _, given := body["deleteEtcdSnapshots"]; given || !has {
		return nil
	}
	return &assist.Question{
		Argument: "deleteEtcdSnapshots", Question: "Delete the etcd snapshots of " + c.Name + " too?",
		Options: []assist.Option{option("false", "Keep them"), option("true", "Delete them")},
	}
}

// allowQuestion offers to change the rights that refuse a call.
func allowQuestion(action string, d assist.Decision) error {
	why := d.Reason
	if d.Reason == "Switched off" {
		why = actionTitle(action) + " is switched off for this assistant"
	}
	if i := slices.IndexFunc(assist.Actions, func(a assist.Action) bool {
		return d.Reason == a.Title+" is switched off for this assistant"
	}); i >= 0 {
		action = assist.Actions[i].Name
	}
	return &assist.Question{
		Argument: assist.ActionChangeAccess, Question: why + ". Allow this?",
		Options: []assist.Option{assist.AllowOption(action, d.Code)},
	}
}

// notTaken turns a request the store does not take into what to ask.
func notTaken(ctx context.Context, store *assist.Store, n *assist.Request, err error) error {
	refused, full := errors.Is(err, assist.ErrRefusedBefore), errors.Is(err, assist.ErrTooManyWaiting)
	if !refused && !full {
		return err
	}
	all, failed := store.Requests(ctx)
	if failed != nil {
		return err
	}
	var when time.Time
	var waiting []assist.Option
	for i := range all {
		q := &all[i]
		switch {
		case q.State == assist.Refused && q.Action == n.Action && q.Finished.After(when):
			when = q.Finished
		case q.Grant == n.Grant && (q.State == assist.Waiting || q.State == assist.Delayed):
			waiting = append(waiting, option(q.ID, strings.TrimSpace(actionTitle(q.Action)+" "+strings.Join(q.Clusters, ", "))))
		}
	}
	if full {
		return &assist.Question{Argument: "withdraw_request", Question: "Too many requests wait. Which shall be withdrawn?", Options: waiting}
	}
	return &assist.Question{
		Argument: "answers." + assist.AnswerAskedAgain,
		Question: "They refused this at " + when.UTC().Format("15:04") + " UTC. Did they ask for it again?",
		Options:  []assist.Option{option("yes", "They asked for it again")},
	}
}

// accessPreview shows what a change of access would change.
func (s *Server) accessPreview(ctx context.Context, u user, rep *assist.Replay) (*preview, *previewRefusal) {
	p := &preview{}
	var body struct {
		Switches map[string]assist.State `json:"switches"`
		Loss     assist.Loss             `json:"loss"`
		ReadOnly bool                    `json:"readOnly"`
		Name     string                  `json:"name"`
		Privsep  bool                    `json:"privsep"`
	}
	if no := readSettings(rep.Body, &body); no != nil {
		return nil, no
	}
	switch {
	case rep.Values["id"] != "":
		g, err := s.grants.Grant(ctx, rep.Values["id"])
		if err != nil {
			return nil, &previewRefusal{Status: http.StatusNotFound, Message: err.Error()}
		}
		for name, state := range body.Switches {
			p.change(actionTitle(name), string(g.State(name)), string(state))
		}
		if body.Loss != "" {
			p.change("A loss", string(g.Loss), string(body.Loss))
		}
	case rep.Values["namespace"] != "":
		cluster := rep.Values["namespace"] + "/" + rep.Values["name"]
		marks := readOnlyMarks(ctx, u, []string{cluster})
		if marks == nil {
			return nil, &previewRefusal{Status: http.StatusServiceUnavailable, Message: "the cluster cannot be read. Ask again in a minute"}
		}
		on := map[bool]string{true: "on", false: switchedOff}
		p.touch(kindCluster, cluster)
		p.change("Read only for assistants", on[marks[cluster]], on[body.ReadOnly])
	case rep.Method == http.MethodPost:
		p.change("API token", "", body.Name)
		if !body.Privsep {
			p.note(warnAllRights, "Has all your rights")
		}
	default:
		p.lose("API token", rep.Values["name"])
	}
	return p.done()
}
