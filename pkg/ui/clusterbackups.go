package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// Velero's resources the backups view reads and makes.
var (
	veleroV1        = schema.GroupVersion{Group: "velero.io", Version: "v1"}
	veleroBackups   = veleroV1.WithResource("backups")
	veleroRestores  = veleroV1.WithResource("restores")
	veleroSchedule  = veleroV1.WithResource("schedules")
	veleroLocation  = veleroV1.WithResource("backupstoragelocations")
	veleroVolumes   = veleroV1.WithResource("podvolumerestores")
	veleroDeletions = veleroV1.WithResource("deletebackuprequests")
	veleroDownloads = veleroV1.WithResource("downloadrequests")
)

const (
	// veleroTimeout bounds each request to a workload cluster's API, so that a cluster that does
	// not answer holds up the view for no longer.
	veleroTimeout = 10 * time.Second
	// veleroListLimit is one page of a list. Backups are read to the last page.
	veleroListLimit = 500
	// requestedBy on a backup, restore or deletion names the Proxmox VE user who asked for it.
	requestedBy = "kubehenge.dev/requested-by"
	// ownLocation is the cluster's own backup location with SSE-C, the one a store can refuse.
	ownLocation = "default"
	// Velero's labels on a deletion, which its CLI sets too. They name the backup it deletes.
	veleroBackupName = "velero.io/backup-name"
	veleroBackupUID  = "velero.io/backup-uid"
)

// stateFailed is what Velero, a pod or a condition reports for something that failed.
const stateFailed = "Failed"

// Velero's phases of a backup or restore that the interface tells apart.
const (
	veleroCompleted       = "Completed"
	veleroDeleting        = "Deleting"
	veleroPartiallyFailed = "PartiallyFailed"
	veleroInvalid         = "FailedValidation"
	// veleroProcessed is where a DeleteBackupRequest or DownloadRequest ends.
	veleroProcessed = "Processed"
)

// veleroFinished tells whether a backup or restore in phase has ended, well or not.
func veleroFinished(phase string) bool {
	return slices.Contains([]string{veleroCompleted, veleroPartiallyFailed, stateFailed, veleroInvalid}, phase)
}

// unfinished names the first of a Velero list's backups or restores that has not ended, or "".
// A phase in also does not count: a backup being deleted is not running.
func unfinished(items []unstructured.Unstructured, also ...string) string {
	for i := range items {
		phase, _, _ := unstructured.NestedString(items[i].Object, "status", "phase")
		if !veleroFinished(phase) && !slices.Contains(also, phase) {
			return items[i].GetName()
		}
	}
	return ""
}

// backupView is a backup as the view lists it.
type backupView struct {
	Name      string     `json:"name"`
	Phase     string     `json:"phase"`
	Scheduled bool       `json:"scheduled"`
	By        string     `json:"by,omitempty"`
	Started   *time.Time `json:"started,omitempty"`
	Completed *time.Time `json:"completed,omitempty"`
	Expires   *time.Time `json:"expires,omitempty"`
	Items     int64      `json:"items"`
	Total     int64      `json:"total"`
	Warnings  int64      `json:"warnings"`
	Errors    int64      `json:"errors"`
	Failure   string     `json:"failure,omitempty"`
	// Refused are why Velero refused the backup before it began.
	Refused []string `json:"refused,omitempty"`
	// From names the cluster whose backup it is, when it is not the cluster's own.
	From string `json:"from,omitempty"`
	// Deleting is set once a deletion is asked for, until Velero has deleted it.
	Deleting bool `json:"deleting,omitempty"`
	// DeleteErrors are why Velero did not delete it when last asked to.
	DeleteErrors []string `json:"deleteErrors,omitempty"`

	location string
}

// restoreView is a restore with how far its volumes have come.
type restoreView struct {
	Name               string     `json:"name"`
	Backup             string     `json:"backup"`
	Phase              string     `json:"phase"`
	By                 string     `json:"by,omitempty"`
	Namespaces         []string   `json:"namespaces,omitempty"`
	ExcludedNamespaces []string   `json:"excludedNamespaces,omitempty"`
	Resources          []string   `json:"resources,omitempty"`
	ExcludedResources  []string   `json:"excludedResources,omitempty"`
	VolumeData         bool       `json:"volumeData"`
	From               string     `json:"from,omitempty"`
	Started            *time.Time `json:"started,omitempty"`
	Completed          *time.Time `json:"completed,omitempty"`
	Items              int64      `json:"items"`
	Total              int64      `json:"total"`
	Warnings           int64      `json:"warnings"`
	Errors             int64      `json:"errors"`
	Failure            string     `json:"failure,omitempty"`
	// Refused are why Velero refused the restore before it began.
	Refused []string `json:"refused,omitempty"`
	// Volumes counts the pod volumes being restored, those done and the bytes of them all.
	Volumes     int   `json:"volumes"`
	VolumesDone int   `json:"volumesDone"`
	BytesDone   int64 `json:"bytesDone"`
	BytesTotal  int64 `json:"bytesTotal"`
}

// sourceView is a cluster whose backups the cluster reads, as its Velero's location for them stands.
type sourceView struct {
	Cluster string `json:"cluster"`
	// Phase is Available once Velero reaches the location.
	Phase   string `json:"phase,omitempty"`
	Message string `json:"message,omitempty"`
	// VolumeData tells whether the volumes' data of its backups can be restored here.
	VolumeData bool `json:"volumeData"`
}

// backupsView is what the backups view shows of a cluster.
type backupsView struct {
	Enabled bool   `json:"enabled"`
	Target  string `json:"target,omitempty"`
	// Reachable is false while Velero cannot be read, with the reason in Message.
	Reachable bool   `json:"reachable"`
	Message   string `json:"message,omitempty"`
	// Location is the phase of the backup location: Available once Velero reaches the target.
	Location        string        `json:"location,omitempty"`
	LocationMessage string        `json:"locationMessage,omitempty"`
	LastBackup      *time.Time    `json:"lastBackup,omitempty"`
	Backups         []backupView  `json:"backups"`
	Restores        []restoreView `json:"restores"`
	Sources         []sourceView  `json:"sources"`
	// Attention is what the health page says of the backups: overdue, or the last one failing.
	Attention  []attentionView `json:"attention"`
	CanBackUp  bool            `json:"canBackUp"`
	CanDelete  bool            `json:"canDelete"`
	CanRestore bool            `json:"canRestore"`
	// Blocked are the actions Velero's not answering keeps from starting now, each with why.
	Blocked map[string]block `json:"blocked,omitempty"`

	schedule *unstructured.Unstructured
}

// velero reaches the cluster's Velero as one of its backup identities, or says why it cannot yet.
func (s *Server) velero(ctx context.Context, u user, c *clusterv1.Cluster, id provisioner.Identity) (dynamic.Interface, string, error) {
	w, ranOut, err := s.reach(ctx, u.kube, c, id)
	switch {
	case err != nil:
		return nil, "", err
	case w != nil:
		return w.Dynamic, "", nil
	case !ranOut.IsZero():
		return nil, "Access to Velero expired. Waiting for the cluster to answer.", nil
	}
	found, err := backupCredentialStored(ctx, u.kube, s.Namespace, c)
	if err != nil {
		return nil, "", err
	}
	if !found {
		if backupsOf(c).SharedCredential {
			return nil, "The backup target has no key. Set one in Administration.", nil
		}
		return nil, "Velero needs the cluster's own access key. Store one in Options.", nil
	}
	return nil, "Setting up Velero.", nil
}

// openVelero reaches the cluster's Velero for a request that cannot do without it, answering the
// request when it cannot.
func (s *Server) openVelero(ctx context.Context, w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, id provisioner.Identity) (dynamic.Interface, bool) {
	v, why, err := s.velero(ctx, u, c, id)
	if err != nil {
		s.kubeError(w, r, err)
		return nil, false
	}
	if v == nil {
		writeError(w, http.StatusConflict, why)
		return nil, false
	}
	return v, true
}

func (s *Server) clusterBackups(w http.ResponseWriter, r *http.Request, u user) {
	c, access, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	b := backupsOf(c)
	view := backupsView{
		Enabled: b.Enabled, Target: b.Target,
		Backups: []backupView{}, Restores: []restoreView{}, Sources: []sourceView{}, Attention: []attentionView{},
	}
	if !b.Enabled {
		writeJSON(w, http.StatusOK, view)
		return
	}
	// The interface reads Secrets only in its own namespace, where it makes its clusters.
	if c.Namespace != s.Namespace {
		view.Message = "Backups show only for clusters in namespace " + s.Namespace + "."
		view.Blocked = veleroBlocks(c, view.Message)
		writeJSON(w, http.StatusOK, view)
		return
	}
	view.CanBackUp = access.held.Has(privChange)
	view.CanDelete = access.held.Has(privChange)
	view.CanRestore = access.held.Has(privKubeconfig)
	ctx, cancel := context.WithTimeout(r.Context(), veleroTimeout)
	defer cancel()
	v, why, err := s.velero(ctx, u, c, provisioner.IdentityBackups)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	if v == nil {
		view.Message = why
		view.Blocked = veleroBlocks(c, why)
		writeJSON(w, http.StatusOK, view)
		return
	}
	if err := readVelero(ctx, v, &view); err != nil {
		s.Log.InfoContext(r.Context(), "reading a cluster's backups", "cluster", c.Namespace+"/"+c.Name, "error", err)
		view.Message = "The cluster did not answer, or Velero is not running yet."
		view.Blocked = veleroBlocks(c, view.Message)
		writeJSON(w, http.StatusOK, view)
		return
	}
	view.Reachable = true
	view.Attention = append(view.Attention, backupsAttention(view.schedule, view.Backups, s.now())...)
	writeJSON(w, http.StatusOK, view)
}

// backupNamespacesView is what a restore offers to choose from.
type backupNamespacesView struct {
	// Present are the namespaces in use now that the backup does not leave out. Which it holds is not known.
	Present []string `json:"present"`
}

// backupNamespaces answers the namespaces of the cluster's own backup to choose from. Velero's Backup
// names none, and no identity lists namespaces, so they are those of the pods and claims there now.
func (s *Server) backupNamespaces(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	view := backupNamespacesView{Present: []string{}}
	if !backupsOf(c).Enabled || c.Namespace != s.Namespace {
		writeJSON(w, http.StatusOK, view)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), veleroTimeout)
	defer cancel()
	v, ok := s.openVelero(ctx, w, r, u, c, provisioner.IdentityBackups)
	if !ok {
		return
	}
	o, err := v.Resource(veleroBackups).Namespace(provisioner.VeleroNamespace).Get(ctx, r.PathValue("backup"), metav1.GetOptions{})
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	health, _, err := s.healthWorkload(ctx, u.kube, c, provisioner.IdentityHealth)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	if health != nil {
		view.Present = append(view.Present, namespacesInUse(ctx, health, o)...)
	}
	writeJSON(w, http.StatusOK, view)
}

// namespacesInUse are the namespaces of the pods and claims there now that the backup's choice of
// namespaces takes in. A read that fails adds none.
func namespacesInUse(ctx context.Context, health *Workload, backup *unstructured.Unstructured) []string {
	var names []string
	for opts := (metav1.ListOptions{Limit: veleroListLimit}); ; {
		pods, err := health.Kube.CoreV1().Pods(metav1.NamespaceAll).List(ctx, opts)
		if err != nil {
			break
		}
		for i := range pods.Items {
			names = append(names, pods.Items[i].Namespace)
		}
		if opts.Continue = pods.Continue; opts.Continue == "" {
			break
		}
	}
	for opts := (metav1.ListOptions{Limit: veleroListLimit}); ; {
		claims, err := health.Kube.CoreV1().PersistentVolumeClaims(metav1.NamespaceAll).List(ctx, opts)
		if err != nil {
			break
		}
		for i := range claims.Items {
			names = append(names, claims.Items[i].Namespace)
		}
		if opts.Continue = claims.Continue; opts.Continue == "" {
			break
		}
	}
	included, _, _ := unstructured.NestedStringSlice(backup.Object, "spec", "includedNamespaces")
	excluded, _, _ := unstructured.NestedStringSlice(backup.Object, "spec", "excludedNamespaces")
	slices.Sort(names)
	return slices.DeleteFunc(slices.Compact(names), func(n string) bool {
		every := len(included) == 0 || slices.Contains(included, "*")
		return slices.Contains(excluded, n) || (!every && !slices.Contains(included, n))
	})
}

// veleroBlocks are the backup actions that wait for Velero to answer, with the first sentence of
// what the view says of it as the reason, and the Options page where the cluster lacks its key.
func veleroBlocks(c *clusterv1.Cluster, message string) map[string]block {
	why, _, _ := strings.Cut(message, ". ")
	b := block{Why: strings.TrimSuffix(why, ".")}
	if strings.Contains(message, "Options") {
		b.Link = "/clusters/" + clusterKey(c.Namespace, c.Name) + "/options"
	}
	return map[string]block{actionBackUp: b, actionRestore: b, actionDeleteBackup: b}
}

// backupCredentialStored tells whether the Secret the controller takes Velero's keys for the store
// from exists. Whether it holds the right keys is the controller's to say.
func backupCredentialStored(ctx context.Context, kube client.Client, keys string, c *clusterv1.Cluster) (bool, error) {
	b := backupsOf(c)
	// A Secret of the owner's own is in the workload cluster, where the interface does not look.
	if b.ExistingSecret != "" {
		return true, nil
	}
	namespace, name := c.Namespace, provisioner.ClusterBackupCredentialName(c.Name)
	if b.SharedCredential {
		namespace, name = keys, provisioner.TargetKeySecretName(b.Target)
	}
	err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &corev1.Secret{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading Secret %s: %w", name, err)
	}
	return true, nil
}

// backupsOf reads a cluster's backups variable. Unset or unreadable, they are off.
func backupsOf(c *clusterv1.Cluster) provisioner.Backups {
	var b provisioner.Backups
	if raw := variableValue(c, "backups"); raw != nil && json.Unmarshal(raw, &b) != nil {
		return provisioner.Backups{}
	}
	return b
}

// readBackupRuns reads the schedule, which is nil when there is none, and the backups, of the
// cluster's own location and of those of the clusters it reads, newest first.
func readBackupRuns(ctx context.Context, v dynamic.Interface) (*unstructured.Unstructured, []backupView, error) {
	ns := provisioner.VeleroNamespace
	schedule, err := v.Resource(veleroSchedule).Namespace(ns).Get(ctx, provisioner.VeleroSchedule, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		schedule = nil
	case err != nil:
		return nil, nil, fmt.Errorf("reading the schedule: %w", err)
	}
	backups, err := listBackups(ctx, v)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the backups: %w", err)
	}
	out := make([]backupView, 0, len(backups))
	for i := range backups {
		out = append(out, backupOf(&backups[i]))
	}
	slices.SortFunc(out, func(a, b backupView) int { return newest(a.Started, b.Started, a.Name, b.Name) })
	return schedule, out, nil
}

// listBackups reads every backup. The API lists them by name, so one page alone holds the oldest.
func listBackups(ctx context.Context, v dynamic.Interface) ([]unstructured.Unstructured, error) {
	var all []unstructured.Unstructured
	opts := metav1.ListOptions{Limit: veleroListLimit}
	for {
		page, err := v.Resource(veleroBackups).Namespace(provisioner.VeleroNamespace).List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("reading a page of backups: %w", err)
		}
		all = append(all, page.Items...)
		if opts.Continue = page.GetContinue(); opts.Continue == "" {
			return all, nil
		}
	}
}

// newest orders the newest first, then by name. One not yet started goes first.
func newest(a, b *time.Time, an, bn string) int {
	if c := cmpTime(b, a); c != 0 {
		return c
	}
	return strings.Compare(bn, an)
}

// readVelero fills the view from Velero's resources.
func readVelero(ctx context.Context, v dynamic.Interface, view *backupsView) error {
	ns := provisioner.VeleroNamespace
	locations, err := v.Resource(veleroLocation).Namespace(ns).List(ctx, metav1.ListOptions{Limit: veleroListLimit})
	if err != nil {
		return fmt.Errorf("listing the backup locations: %w", err)
	}
	sources := map[string]string{}
	for i := range locations.Items {
		l := &locations.Items[i]
		phase, _, _ := unstructured.NestedString(l.Object, "status", "phase")
		message, _, _ := unstructured.NestedString(l.Object, "status", "message")
		source := l.GetAnnotations()[provisioner.BackupSourceAnnotation]
		if source == "" {
			// The cluster's own: the one its backups go to before one it keeps older ones in.
			current, _, _ := unstructured.NestedBool(l.Object, "spec", "default")
			if provisioner.OwnBackupLocation(l.GetName()) && (current || view.Location == "") {
				view.Location, view.LocationMessage = phase, message
			}
			continue
		}
		sources[l.GetName()] = source
		if slices.ContainsFunc(view.Sources, func(s sourceView) bool { return s.Cluster == source }) {
			continue
		}
		view.Sources = append(view.Sources, sourceView{
			Cluster: source, Phase: phase, Message: message,
			VolumeData: l.GetAnnotations()[provisioner.VolumeDataAnnotation] == "true",
		})
	}
	slices.SortFunc(view.Sources, func(a, b sourceView) int { return strings.Compare(a.Cluster, b.Cluster) })
	schedule, backups, err := readBackupRuns(ctx, v)
	if err != nil {
		return err
	}
	view.schedule = schedule
	if schedule != nil {
		view.LastBackup = timeAt(schedule, "status", "lastBackup")
	}
	deletions, err := v.Resource(veleroDeletions).Namespace(ns).List(ctx, metav1.ListOptions{Limit: veleroListLimit})
	if err != nil {
		return fmt.Errorf("listing the deletions: %w", err)
	}
	from := map[string]string{}
	for i := range backups {
		b := &backups[i]
		if !provisioner.OwnBackupLocation(b.location) {
			b.From = cmp.Or(sources[b.location], strings.TrimPrefix(b.location, "cluster-"))
		}
		from[b.Name] = b.From
		deletionOf(b, deletions.Items)
	}
	view.Backups = backups
	restores, err := v.Resource(veleroRestores).Namespace(ns).List(ctx, metav1.ListOptions{Limit: veleroListLimit})
	if err != nil {
		return fmt.Errorf("listing the restores: %w", err)
	}
	volumes, err := v.Resource(veleroVolumes).Namespace(ns).List(ctx, metav1.ListOptions{Limit: veleroListLimit})
	if err != nil {
		return fmt.Errorf("listing the volume restores: %w", err)
	}
	for i := range restores.Items {
		x := restoreOf(&restores.Items[i], volumes.Items)
		x.From = from[x.Backup]
		view.Restores = append(view.Restores, x)
	}
	slices.SortFunc(view.Restores, func(a, b restoreView) int { return newest(a.Started, b.Started, a.Name, b.Name) })
	return nil
}

// deletionOf marks a backup being deleted while a deletion of it waits or runs, and says why the
// newest that ended did not delete it.
func deletionOf(b *backupView, deletions []unstructured.Unstructured) {
	var last *unstructured.Unstructured
	for i := range deletions {
		d := &deletions[i]
		if name, _, _ := unstructured.NestedString(d.Object, "spec", "backupName"); name != b.Name {
			continue
		}
		if phase, _, _ := unstructured.NestedString(d.Object, "status", "phase"); phase != veleroProcessed {
			b.Deleting = true
			continue
		}
		if last == nil || d.GetCreationTimestamp().After(last.GetCreationTimestamp().Time) {
			last = d
		}
	}
	if b.Phase == veleroDeleting {
		b.Deleting = true
	}
	if last != nil && !b.Deleting {
		b.DeleteErrors, _, _ = unstructured.NestedStringSlice(last.Object, "status", "errors")
	}
}

// cmpTime orders times, an unset one, not yet started, after every other.
func cmpTime(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	return a.Compare(*b)
}

func timeAt(o *unstructured.Unstructured, fields ...string) *time.Time {
	s, _, _ := unstructured.NestedString(o.Object, fields...)
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	return &t
}

func intAt(o *unstructured.Unstructured, fields ...string) int64 {
	n, _, _ := unstructured.NestedFieldNoCopy(o.Object, fields...)
	switch n := n.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

func backupOf(o *unstructured.Unstructured) backupView {
	phase, _, _ := unstructured.NestedString(o.Object, "status", "phase")
	failure, _, _ := unstructured.NestedString(o.Object, "status", "failureReason")
	location, _, _ := unstructured.NestedString(o.Object, "spec", "storageLocation")
	refused, _, _ := unstructured.NestedStringSlice(o.Object, "status", "validationErrors")
	// Writing is what needs SSE-C to be allowed, which AWS no longer does on new buckets.
	if location == ownLocation && strings.Contains(failure, "AccessDenied") {
		failure += ". If the bucket refuses SSE-C, allow it there, or tick No SSE-C on the backup target."
	}
	started, completed := veleroTimes(o, phase)
	return backupView{
		Name: o.GetName(), Phase: cmp.Or(phase, "New"),
		Scheduled: o.GetLabels()["velero.io/schedule-name"] != "",
		By:        o.GetAnnotations()[requestedBy],
		Started:   started, Completed: completed,
		Expires: timeAt(o, "status", "expiration"),
		Items:   intAt(o, "status", "progress", "itemsBackedUp"), Total: intAt(o, "status", "progress", "totalItems"),
		Warnings: intAt(o, "status", "warnings"), Errors: intAt(o, "status", "errors"), Failure: failure,
		Refused: refused, location: location,
	}
}

// veleroTimes are when a backup or restore started and completed. Velero stamps neither on one it
// refuses, which was over as soon as it was made.
func veleroTimes(o *unstructured.Unstructured, phase string) (*time.Time, *time.Time) {
	if made := o.GetCreationTimestamp(); phase == veleroInvalid && !made.IsZero() {
		return &made.Time, &made.Time
	}
	return timeAt(o, "status", "startTimestamp"), timeAt(o, "status", "completionTimestamp")
}

// saidWhy is what Velero says stopped a backup or restore: its failure, else why it refused it.
func saidWhy(failure string, refused []string) string {
	return cmp.Or(failure, strings.Join(refused, ". "))
}

func restoreOf(o *unstructured.Unstructured, volumes []unstructured.Unstructured) restoreView {
	text := func(fields ...string) string { s, _, _ := unstructured.NestedString(o.Object, fields...); return s }
	list := func(fields ...string) []string {
		s, _, _ := unstructured.NestedStringSlice(o.Object, fields...)
		return s
	}
	namespaces := list("spec", "includedNamespaces")
	if len(namespaces) == 1 && namespaces[0] == "*" {
		namespaces = nil
	}
	resources := list("spec", "includedResources")
	if len(resources) == 1 && resources[0] == "*" {
		resources = nil
	}
	// Velero restores the volumes unless told otherwise. Kubehenge's restores without them leave the
	// pods out too, for their controllers to start again on empty volumes.
	excluded := list("spec", "excludedResources")
	restorePVs, set, _ := unstructured.NestedBool(o.Object, "spec", "restorePVs")
	started, completed := veleroTimes(o, text("status", "phase"))
	view := restoreView{
		Name: o.GetName(), Backup: text("spec", "backupName"), Phase: cmp.Or(text("status", "phase"), "New"),
		By:         o.GetAnnotations()[requestedBy],
		Namespaces: namespaces, ExcludedNamespaces: list("spec", "excludedNamespaces"),
		Resources: resources, ExcludedResources: excluded,
		VolumeData: (!set || restorePVs) && !slices.Contains(excluded, "pods"),
		Started:    started, Completed: completed,
		Items: intAt(o, "status", "progress", "itemsRestored"), Total: intAt(o, "status", "progress", "totalItems"),
		Warnings: intAt(o, "status", "warnings"), Errors: intAt(o, "status", "errors"), Failure: text("status", "failureReason"),
		Refused: list("status", "validationErrors"),
	}
	for i := range volumes {
		pv := &volumes[i]
		// Velero cuts the name label at 63 characters, so the UID label matches too.
		labels, uid := pv.GetLabels(), string(o.GetUID())
		if labels["velero.io/restore-name"] != o.GetName() && (uid == "" || labels["velero.io/restore-uid"] != uid) {
			continue
		}
		view.Volumes++
		if p, _, _ := unstructured.NestedString(pv.Object, "status", "phase"); p == veleroCompleted {
			view.VolumesDone++
		}
		view.BytesDone += intAt(pv, "status", "progress", "bytesDone")
		view.BytesTotal += intAt(pv, "status", "progress", "totalBytes")
	}
	return view
}

func (s *Server) backUpChecks(ctx context.Context, w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster) (dynamic.Interface, *unstructured.Unstructured, bool) {
	if !backupsOf(c).Enabled {
		writeError(w, http.StatusConflict, "backups are off for this cluster")
		return nil, nil, false
	}
	if s.refuseWhileChanging(w, c) {
		return nil, nil, false
	}
	v, ok := s.openVelero(ctx, w, r, u, c, provisioner.IdentityBackups)
	if !ok {
		return nil, nil, false
	}
	backups, err := listBackups(ctx, v)
	if err != nil {
		s.veleroError(w, r, c, err)
		return nil, nil, false
	}
	if name := unfinished(backups, veleroDeleting); name != "" {
		writeError(w, http.StatusConflict, fmt.Sprintf("backup %s is still running. Back up again once it has finished", name))
		return nil, nil, false
	}
	schedule, err := v.Resource(veleroSchedule).Namespace(provisioner.VeleroNamespace).Get(ctx, provisioner.VeleroSchedule, metav1.GetOptions{})
	if err != nil {
		s.veleroError(w, r, c, err)
		return nil, nil, false
	}
	return v, schedule, true
}

// backUp starts a backup at once, as the schedule would make one.
func (s *Server) backUp(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), veleroTimeout)
	defer cancel()
	v, schedule, ok := s.backUpChecks(ctx, w, r, u, c)
	if !ok {
		return
	}
	template, _, _ := unstructured.NestedMap(schedule.Object, "spec", "template")
	backup := &unstructured.Unstructured{Object: map[string]any{"spec": template}}
	backup.SetAPIVersion(veleroBackups.GroupVersion().String())
	backup.SetKind("Backup")
	backup.SetGenerateName("kubehenge-")
	backup.SetAnnotations(map[string]string{requestedBy: u.ticket.Username})
	made, err := v.Resource(veleroBackups).Namespace(provisioner.VeleroNamespace).Create(ctx, backup, metav1.CreateOptions{})
	if err != nil {
		s.veleroError(w, r, c, err)
		return
	}
	s.Log.InfoContext(r.Context(), "started a backup", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "backup", made.GetName())
	writeJSON(w, http.StatusCreated, backupOf(made))
}

// deleteRequest confirms a backup's deletion with the backup's name, typed again.
type deleteRequest struct {
	Confirm string `json:"confirm"`
}

func (s *Server) backupToDelete(ctx context.Context, w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, name string,
) (dynamic.Interface, *unstructured.Unstructured, backupView) {
	if len(validation.IsDNS1123Subdomain(name)) > 0 {
		writeError(w, http.StatusNotFound, "no such backup")
		return nil, nil, backupView{}
	}
	if !backupsOf(c).Enabled {
		writeError(w, http.StatusConflict, "backups are off for this cluster")
		return nil, nil, backupView{}
	}
	v, ok := s.openVelero(ctx, w, r, u, c, provisioner.IdentityBackups)
	if !ok {
		return nil, nil, backupView{}
	}
	backup, view, ok := s.deletableBackup(ctx, w, r, v, c, name)
	if !ok {
		return nil, nil, backupView{}
	}
	return v, backup, view
}

// deleteBackup has Velero delete one of the cluster's own backups before it runs out, with what it
// holds in the target, through a DeleteBackupRequest, as Velero's CLI does. It needs VM.Allocate on
// the cluster's pool, as deleting the cluster does.
func (s *Server) deleteBackup(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	name := r.PathValue("backup")
	var req deleteRequest
	if !readJSON(w, r, &req) {
		return
	}
	if req.Confirm != name {
		writeError(w, http.StatusUnprocessableEntity, "type the backup's name to confirm")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), veleroTimeout)
	defer cancel()
	v, backup, view := s.backupToDelete(ctx, w, r, u, c, name)
	if backup == nil {
		return
	}
	deletion := deleteBackupRequest(backup, u.ticket.Username)
	if _, err := v.Resource(veleroDeletions).Namespace(provisioner.VeleroNamespace).Create(ctx, deletion, metav1.CreateOptions{}); err != nil {
		s.veleroError(w, r, c, err)
		return
	}
	s.Log.InfoContext(r.Context(), "asked to delete a backup", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "backup", name)
	view.Deleting, view.DeleteErrors = true, nil
	writeJSON(w, http.StatusAccepted, view)
}

// deletableBackup reads one of the cluster's own backups that has finished and is not being deleted
// yet, with its view. It answers the request when there is no such backup.
func (s *Server) deletableBackup(ctx context.Context, w http.ResponseWriter, r *http.Request, v dynamic.Interface, c *clusterv1.Cluster, name string) (*unstructured.Unstructured, backupView, bool) {
	ns := provisioner.VeleroNamespace
	backup, err := v.Resource(veleroBackups).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		s.veleroError(w, r, c, err)
		return nil, backupView{}, false
	}
	view := backupOf(backup)
	deletions, err := v.Resource(veleroDeletions).Namespace(ns).List(ctx, metav1.ListOptions{Limit: veleroListLimit})
	if err != nil {
		s.veleroError(w, r, c, err)
		return nil, backupView{}, false
	}
	deletionOf(&view, deletions.Items)
	var why string
	switch {
	case !provisioner.OwnBackupLocation(view.location):
		why = fmt.Sprintf("backup %s is another cluster's, and is deleted there", name)
	case view.Deleting:
		why = fmt.Sprintf("backup %s is being deleted already", name)
	case !veleroFinished(view.Phase):
		why = fmt.Sprintf("backup %s is still running. Delete it once it has finished", name)
	}
	if why == "" {
		restores, err := v.Resource(veleroRestores).Namespace(ns).List(ctx, metav1.ListOptions{Limit: veleroListLimit})
		if err != nil {
			s.veleroError(w, r, c, err)
			return nil, backupView{}, false
		}
		reading := slices.DeleteFunc(slices.Clone(restores.Items), func(x unstructured.Unstructured) bool {
			from, _, _ := unstructured.NestedString(x.Object, "spec", "backupName")
			return from != name
		})
		if restore := unfinished(reading); restore != "" {
			why = fmt.Sprintf("backup %s is being restored by %s. Delete it once the restore has finished", name, restore)
		}
	}
	if why != "" {
		writeError(w, http.StatusConflict, why)
		return nil, backupView{}, false
	}
	return backup, view, true
}

// deleteBackupRequest is the DeleteBackupRequest that has Velero delete the backup, labelled as
// Velero's CLI labels one. A name too long for a label's value goes by the backup's UID alone.
func deleteBackupRequest(backup *unstructured.Unstructured, by string) *unstructured.Unstructured {
	name := backup.GetName()
	labels := map[string]string{veleroBackupUID: string(backup.GetUID())}
	if len(validation.IsValidLabelValue(name)) == 0 {
		labels[veleroBackupName] = name
	}
	deletion := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"backupName": name}}}
	deletion.SetAPIVersion(veleroDeletions.GroupVersion().String())
	deletion.SetKind("DeleteBackupRequest")
	deletion.SetGenerateName(name + "-")
	deletion.SetLabels(labels)
	deletion.SetAnnotations(map[string]string{requestedBy: by})
	return deletion
}

// allowBackupSources checks the rights a cluster's backups variable needs to read the backups of
// the clusters it newly names in readFrom: Sys.Modify on each one's pool, as the admin kubeconfig
// does, since the cluster's Velero then holds the key to whatever their backups hold, Secrets
// among it. It answers the request when they fail. The validator checks the rest.
func (s *Server) allowBackupSources(w http.ResponseWriter, r *http.Request, u user, namespace string, value, old json.RawMessage) bool {
	var now, before provisioner.Backups
	if json.Unmarshal(value, &now) != nil {
		return true
	}
	if old != nil && json.Unmarshal(old, &before) != nil {
		before = provisioner.Backups{}
	}
	for _, source := range now.ReadFrom {
		if slices.Contains(before.ReadFrom, source) {
			continue
		}
		pool, err := s.poolPath(namespace, source)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return false
		}
		if !s.require(w, r, u, pool, privKubeconfig) {
			return false
		}
	}
	return true
}

// veleroError answers with what the workload cluster refused.
func (s *Server) veleroError(w http.ResponseWriter, r *http.Request, c *clusterv1.Cluster, err error) {
	switch {
	case apierrors.IsNotFound(err):
		writeError(w, http.StatusNotFound, "no such backup, or Velero is not running yet")
	case apierrors.IsInvalid(err) || apierrors.IsAlreadyExists(err):
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "Velero did not answer in time")
	default:
		s.Log.InfoContext(r.Context(), "a cluster's Velero request failed", "cluster", c.Namespace+"/"+c.Name, "error", err)
		writeError(w, http.StatusBadGateway, "the cluster did not answer")
	}
}
