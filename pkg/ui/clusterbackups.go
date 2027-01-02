package ui

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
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

var (
	veleroV1        = schema.GroupVersion{Group: "velero.io", Version: "v1"}
	veleroBackups   = veleroV1.WithResource("backups")
	veleroRestores  = veleroV1.WithResource("restores")
	veleroSchedule  = veleroV1.WithResource("schedules")
	veleroLocation  = veleroV1.WithResource("backupstoragelocations")
	veleroVolumes   = veleroV1.WithResource("podvolumerestores")
	veleroSaved     = veleroV1.WithResource("podvolumebackups")
	veleroDeletions = veleroV1.WithResource("deletebackuprequests")
	veleroDownloads = veleroV1.WithResource("downloadrequests")
)

const (
	veleroTimeout    = 10 * time.Second
	veleroListLimit  = 500
	requestedBy      = "kubehenge.dev/requested-by"
	ownLocation      = "default"
	veleroBackupName = "velero.io/backup-name"
	veleroBackupUID  = "velero.io/backup-uid"
)

const stateFailed = "Failed"

const (
	veleroCompleted       = "Completed"
	veleroDeleting        = "Deleting"
	veleroPartiallyFailed = "PartiallyFailed"
	veleroInvalid         = "FailedValidation"
	veleroProcessed       = "Processed"
	locationAvailable     = "Available"
)

func veleroFinished(phase string) bool {
	return slices.Contains([]string{veleroCompleted, veleroPartiallyFailed, stateFailed, veleroInvalid}, phase)
}

func unfinished(items []unstructured.Unstructured, also ...string) string {
	for i := range items {
		phase, _, _ := unstructured.NestedString(items[i].Object, "status", "phase")
		if !veleroFinished(phase) && !slices.Contains(also, phase) {
			return items[i].GetName()
		}
	}
	return ""
}

type backupView struct {
	Name         string     `json:"name"`
	Phase        string     `json:"phase"`
	Scheduled    bool       `json:"scheduled"`
	By           string     `json:"by,omitempty"`
	Started      *time.Time `json:"started,omitempty"`
	Completed    *time.Time `json:"completed,omitempty"`
	Expires      *time.Time `json:"expires,omitempty"`
	Items        int64      `json:"items"`
	Total        int64      `json:"total"`
	Warnings     int64      `json:"warnings"`
	Errors       int64      `json:"errors"`
	Failure      string     `json:"failure,omitempty"`
	Refused      []string   `json:"refused,omitempty"`
	From         string     `json:"from,omitempty"`
	Target       string     `json:"target,omitempty"`
	Deleting     bool       `json:"deleting,omitempty"`
	DeleteErrors []string   `json:"deleteErrors,omitempty"`

	location string
}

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
	Refused            []string   `json:"refused,omitempty"`
	Volumes            int        `json:"volumes"`
	VolumesDone        int        `json:"volumesDone"`
	BytesDone          int64      `json:"bytesDone"`
	BytesTotal         int64      `json:"bytesTotal"`
}

type sourceView struct {
	Cluster    string `json:"cluster"`
	Phase      string `json:"phase,omitempty"`
	Message    string `json:"message,omitempty"`
	VolumeData bool   `json:"volumeData"`
}

type backupsView struct {
	SecondTarget          string     `json:"secondTarget,omitempty"`
	SecondLocation        string     `json:"secondLocation,omitempty"`
	SecondLocationMessage string     `json:"secondLocationMessage,omitempty"`
	SecondLastBackup      *time.Time `json:"secondLastBackup,omitempty"`

	Enabled         bool             `json:"enabled"`
	Target          string           `json:"target,omitempty"`
	Reachable       bool             `json:"reachable"`
	Message         string           `json:"message,omitempty"`
	Location        string           `json:"location,omitempty"`
	LocationMessage string           `json:"locationMessage,omitempty"`
	LastBackup      *time.Time       `json:"lastBackup,omitempty"`
	Backups         []backupView     `json:"backups"`
	Restores        []restoreView    `json:"restores"`
	Sources         []sourceView     `json:"sources"`
	Attention       []attentionView  `json:"attention"`
	CanBackUp       bool             `json:"canBackUp"`
	CanDelete       bool             `json:"canDelete"`
	CanRestore      bool             `json:"canRestore"`
	Blocked         map[string]block `json:"blocked,omitempty"`

	schedule       *unstructured.Unstructured
	secondSchedule *unstructured.Unstructured
}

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
		Enabled: b.Enabled, Target: b.Target, SecondTarget: b.SecondTarget,
		Backups: []backupView{}, Restores: []restoreView{}, Sources: []sourceView{}, Attention: []attentionView{},
	}
	if !b.Enabled {
		writeJSON(w, http.StatusOK, view)
		return
	}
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
	if err := s.noteMissingSecondKey(ctx, u.kube, c, &view); err != nil {
		s.kubeError(w, r, err)
		return
	}
	nameTargets(&b, view.Backups)
	view.Attention = append(view.Attention, targetsAttention(&b, view.schedule, view.secondSchedule, view.Backups, s.now())...)
	writeJSON(w, http.StatusOK, view)
}

type backupNamespacesView struct {
	Present []string `json:"present"`
	Held    []string `json:"held,omitzero"`
	Size    int64    `json:"size,omitempty"`
}

func (s *Server) backupNamespaces(w http.ResponseWriter, r *http.Request, u user) {
	c, access, ok := s.cluster(w, r, u)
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
	request := r.Context()
	var contents sync.WaitGroup
	if access.held.Has(privKubeconfig) && u.namespaces.has(c.Namespace) {
		contents.Go(func() {
			view.Size = volumeDataSize(ctx, v, o.GetName())
			held, err := s.heldNamespaces(request, u, c, v, o.GetName())
			if err != nil {
				s.Log.InfoContext(ctx, "reading a backup's contents", "cluster", c.Namespace+"/"+c.Name, "backup", o.GetName(), "error", err)
			}
			view.Held = held
		})
	}
	if health != nil {
		view.Present = append(view.Present, namespacesInUse(ctx, health, o)...)
	}
	contents.Wait()
	writeJSON(w, http.StatusOK, view)
}

func volumeDataSize(ctx context.Context, v dynamic.Interface, backup string) int64 {
	list, err := v.Resource(veleroSaved).Namespace(provisioner.VeleroNamespace).List(ctx,
		metav1.ListOptions{LabelSelector: "velero.io/backup-name=" + backup})
	if err != nil {
		return 0
	}
	var size int64
	for i := range list.Items {
		size += intAt(&list.Items[i], "status", "progress", "totalBytes")
	}
	return size
}

func (s *Server) heldNamespaces(ctx context.Context, u user, c *clusterv1.Cluster, v dynamic.Interface, backup string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, veleroTimeout)
	defer cancel()
	of, err := restoredFrom(ctx, v, c, backup)
	if err != nil {
		return nil, err
	}
	link, err := veleroDownloadLink(ctx, v, "BackupResourceList", backup)
	if err != nil {
		return nil, err
	}
	targets := &provisioner.ClusterTargets{Client: u.kube, ClassNamespace: s.ClassNamespace, CredentialNamespace: s.Namespace}
	body, err := targets.VeleroDownload(ctx, c, of, link)
	if err != nil {
		return nil, fmt.Errorf("reading the resource list: %w", err)
	}
	defer func() { _ = body.Close() }()
	return namespacesListed(body)
}

func namespacesListed(r io.Reader) ([]string, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("reading the resource list: %w", err)
	}
	var kinds map[string][]string
	if err := json.NewDecoder(io.LimitReader(zr, maxResultsSize)).Decode(&kinds); err != nil {
		return nil, fmt.Errorf("reading the resource list: %w", err)
	}
	names := []string{}
	for kind, items := range kinds {
		for _, item := range items {
			if namespace, _, namespaced := strings.Cut(item, "/"); namespaced {
				names = append(names, namespace)
			} else if kind == "v1/Namespace" {
				names = append(names, item)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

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

func veleroBlocks(c *clusterv1.Cluster, message string) map[string]block {
	why, _, _ := strings.Cut(message, ". ")
	b := block{Why: strings.TrimSuffix(why, ".")}
	if strings.Contains(message, "Options") {
		b.Link = "/clusters/" + clusterKey(c.Namespace, c.Name) + "/options"
	}
	return map[string]block{actionBackUp: b, actionRestore: b, actionDeleteBackup: b}
}

func backupCredentialStored(ctx context.Context, kube client.Client, keys string, c *clusterv1.Cluster) (bool, error) {
	b := backupsOf(c)
	if b.ExistingSecret != "" || b.Target == provisioner.ServicesTargetName {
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

func backupsOf(c *clusterv1.Cluster) provisioner.Backups {
	var b provisioner.Backups
	if raw := variableValue(c, "backups"); raw != nil && json.Unmarshal(raw, &b) != nil {
		return provisioner.Backups{}
	}
	return b
}

func readBackupRuns(ctx context.Context, v dynamic.Interface) (*unstructured.Unstructured, []backupView, error) {
	schedule, err := readSchedule(ctx, v, provisioner.VeleroSchedule)
	if err != nil {
		return nil, nil, err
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

func newest(a, b *time.Time, an, bn string) int {
	if c := cmpTime(b, a); c != 0 {
		return c
	}
	return strings.Compare(bn, an)
}

func readLocations(locations []unstructured.Unstructured, view *backupsView) map[string]string {
	sources := map[string]string{}
	for i := range locations {
		l := &locations[i]
		phase, _, _ := unstructured.NestedString(l.Object, "status", "phase")
		message, _, _ := unstructured.NestedString(l.Object, "status", "message")
		source := l.GetAnnotations()[provisioner.BackupSourceAnnotation]
		if source == "" {
			current, _, _ := unstructured.NestedBool(l.Object, "spec", "default")
			if provisioner.SecondBackupLocation(l.GetName()) {
				if view.SecondLocation == "" || phase != locationAvailable {
					view.SecondLocation, view.SecondLocationMessage = phase, message
				}
				continue
			}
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
	return sources
}

func readSecondSchedule(ctx context.Context, v dynamic.Interface, view *backupsView) error {
	if view.SecondTarget == "" {
		return nil
	}
	schedule, err := readSchedule(ctx, v, provisioner.VeleroSecondSchedule)
	if err != nil {
		return err
	}
	view.secondSchedule = schedule
	if schedule != nil {
		view.SecondLastBackup = timeAt(schedule, "status", "lastBackup")
	}
	return nil
}

func readVelero(ctx context.Context, v dynamic.Interface, view *backupsView) error {
	ns := provisioner.VeleroNamespace
	locations, err := v.Resource(veleroLocation).Namespace(ns).List(ctx, metav1.ListOptions{Limit: veleroListLimit})
	if err != nil {
		return fmt.Errorf("listing the backup locations: %w", err)
	}
	sources := readLocations(locations.Items, view)
	schedule, backups, err := readBackupRuns(ctx, v)
	if err != nil {
		return err
	}
	view.schedule = schedule
	if schedule != nil {
		view.LastBackup = timeAt(schedule, "status", "lastBackup")
	}
	if err = readSecondSchedule(ctx, v, view); err != nil {
		return err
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

// Velero stamps no times on a backup or restore it refuses.
func veleroTimes(o *unstructured.Unstructured, phase string) (*time.Time, *time.Time) {
	if made := o.GetCreationTimestamp(); phase == veleroInvalid && !made.IsZero() {
		return &made.Time, &made.Time
	}
	return timeAt(o, "status", "startTimestamp"), timeAt(o, "status", "completionTimestamp")
}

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
	made, err := backUpNow(ctx, v, schedule, u.ticket.Username)
	if err != nil {
		s.veleroError(w, r, c, err)
		return
	}
	if backupsOf(c).SecondTarget != "" {
		second, err := readSchedule(ctx, v, provisioner.VeleroSecondSchedule)
		if err == nil && second != nil {
			_, err = backUpNow(ctx, v, second, u.ticket.Username)
		}
		if err != nil {
			s.veleroError(w, r, c, err)
			return
		}
	}
	s.Log.InfoContext(r.Context(), "started a backup", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "backup", made.GetName())
	writeJSON(w, http.StatusCreated, backupOf(made))
}

func backUpNow(ctx context.Context, v dynamic.Interface, schedule *unstructured.Unstructured, by string) (*unstructured.Unstructured, error) {
	template, _, _ := unstructured.NestedMap(schedule.Object, "spec", "template")
	backup := &unstructured.Unstructured{Object: map[string]any{"spec": template}}
	backup.SetAPIVersion(veleroBackups.GroupVersion().String())
	backup.SetKind("Backup")
	backup.SetGenerateName("kubehenge-")
	backup.SetAnnotations(map[string]string{requestedBy: by})
	made, err := v.Resource(veleroBackups).Namespace(provisioner.VeleroNamespace).Create(ctx, backup, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("starting the backup: %w", err)
	}
	return made, nil
}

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
