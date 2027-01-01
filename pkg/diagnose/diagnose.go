// Package diagnose writes a cluster's support bundle, with no secret in it.
package diagnose

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/redact"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	logLines       = 20000
	logBytes       = 32 << 20
	apiGroupSuffix = "cluster.x-k8s.io"
	fileMode       = 0o600
)

var ErrNotAppliance = errors.New("not on Kubehenge's appliance")

var errNoClientset = errors.New("no client to find the resources and read the logs with")

type Source struct {
	Kube                client.Client
	Clientset           kubernetes.Interface
	ControllerNamespace string
	Journal             func(ctx context.Context) ([]byte, error)
	UpdateJournal       func(ctx context.Context) ([]byte, error)
	UpdateStatus        func() ([]byte, error)
	ProxmoxVE           string
	RunLog              func() []string
	Explain             func(ctx context.Context) []string
	Now                 func() time.Time
}

type logSource struct {
	namespace, selector string
}

var providerLogs = []logSource{
	{namespace: "proxmox-infrastructure-system"},
	{namespace: "helm-addon-system"},
	{namespace: "capi-system"},
	{namespace: "in-cluster-ipam-system"},
	{namespace: "kubeadm-bootstrap-system"},
	{namespace: "rke2-bootstrap-system"},
	{namespace: "k3s-bootstrap-system"},
	{namespace: "talos-bootstrap-system"},
	{namespace: "kubeadm-control-plane-system"},
	{namespace: "rke2-control-plane-system"},
	{namespace: "k3s-control-plane-system"},
	{namespace: "talos-control-plane-system"},
}

func Name(namespace, cluster string, at time.Time) string {
	return fmt.Sprintf("%s-%s-%s.tar.gz", namespace, cluster, at.UTC().Format("20060102T150405Z"))
}

func ManagementName(at time.Time) string {
	return "management-" + at.UTC().Format("20060102T150405Z") + ".tar.gz"
}

const maxManagementEvents = 200

func WriteManagement(ctx context.Context, w io.Writer, src *Source) error {
	now := time.Now
	if src.Now != nil {
		now = src.Now
	}
	b := &bundle{src: src, at: now().UTC(), dir: "management", names: map[string]bool{}, all: true}
	gz := gzip.NewWriter(w)
	b.tar = tar.NewWriter(gz)
	b.lines("run-log.txt", src.RunLog)
	if src.Explain != nil {
		b.file("failure.txt", []byte(redactLines(src.Explain(ctx))))
	}
	b.events(ctx)
	b.logs(ctx)
	b.journal(ctx)
	b.updater(ctx)
	b.manifest()
	return errors.Join(b.err, b.tar.Close(), gz.Close())
}

func redactLines(lines []string) string {
	var kept redact.Lines
	for _, l := range lines {
		kept.Add(l)
	}
	return ended(kept.Out)
}

func ended(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

type bundle struct {
	src               *Source
	namespace         string
	cluster           string
	at                time.Time
	dir               string
	tar               *tar.Writer
	names             map[string]bool
	collected, failed []string
	err               error
	all               bool
}

func (b *bundle) lines(name string, get func() []string) {
	if get != nil {
		b.file(name, []byte(redactLines(get())))
	}
}

func Write(ctx context.Context, w io.Writer, src *Source, namespace, name string) error {
	cluster := &unstructured.Unstructured{}
	cluster.SetGroupVersionKind(clusterv1.GroupVersion.WithKind(clusterv1.ClusterKind))
	if err := src.Kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, cluster); err != nil {
		return fmt.Errorf("reading cluster %s/%s: %w", namespace, name, err)
	}
	now := time.Now
	if src.Now != nil {
		now = src.Now
	}
	b := &bundle{
		src: src, namespace: namespace, cluster: name, at: now().UTC(),
		dir: namespace + "-" + name, names: map[string]bool{name: true},
	}
	gz := gzip.NewWriter(w)
	b.tar = tar.NewWriter(gz)
	b.object(cluster)
	b.objects(ctx)
	b.bootLogs(ctx)
	b.events(ctx)
	b.logs(ctx)
	b.journal(ctx)
	b.manifest()
	return errors.Join(b.err, b.tar.Close(), gz.Close())
}

func (b *bundle) file(name string, data []byte) {
	if b.err != nil {
		return
	}
	hdr := &tar.Header{Name: b.dir + "/" + name, Mode: fileMode, Size: int64(len(data)), ModTime: b.at, Typeflag: tar.TypeReg}
	if err := b.tar.WriteHeader(hdr); err != nil {
		b.err = fmt.Errorf("writing the bundle: %w", err)
		return
	}
	if _, err := b.tar.Write(data); err != nil {
		b.err = fmt.Errorf("writing the bundle: %w", err)
		return
	}
	b.collected = append(b.collected, name)
}

func (b *bundle) fail(what string, err error) {
	b.failed = append(b.failed, what+": "+redact.Line(err.Error()))
}

func (b *bundle) object(o *unstructured.Unstructured) {
	if o.GetKind() == "Secret" {
		return
	}
	o = o.DeepCopy()
	unstructured.RemoveNestedField(o.Object, "metadata", "managedFields")
	redact.Object(o.Object)
	raw, err := yaml.Marshal(o.Object)
	if err != nil {
		b.fail(o.GetKind()+" "+o.GetName(), err)
		return
	}
	group := o.GroupVersionKind().Group
	if group == "" {
		group = "core"
	}
	b.names[o.GetName()] = true
	b.file(path.Join("objects", group, o.GetKind(), o.GetName()+".yaml"), raw)
}

func (b *bundle) objects(ctx context.Context) {
	if b.src.Clientset == nil {
		b.fail("the Cluster API objects", errNoClientset)
		return
	}
	kinds, err := clusterKinds(b.src.Clientset)
	if err != nil {
		b.fail("finding the Cluster API resources", err)
	}
	for _, gvk := range kinds {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
		err := b.src.Kube.List(ctx, list, client.InNamespace(b.namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: b.cluster})
		if err != nil {
			b.fail("listing "+gvk.Kind, err)
			continue
		}
		for i := range list.Items {
			b.object(&list.Items[i])
		}
	}
}

func clusterKinds(cs kubernetes.Interface) ([]schema.GroupVersionKind, error) {
	groups, lists, err := cs.Discovery().ServerGroupsAndResources()
	preferred := map[string]string{}
	for _, g := range groups {
		preferred[g.Name] = g.PreferredVersion.GroupVersion
	}
	var kinds []schema.GroupVersionKind
	seen := map[schema.GroupKind]bool{}
	for _, l := range lists {
		gv, parseErr := schema.ParseGroupVersion(l.GroupVersion)
		if parseErr != nil || gv.Group != apiGroupSuffix && !strings.HasSuffix(gv.Group, "."+apiGroupSuffix) {
			continue
		}
		if p, ok := preferred[gv.Group]; ok && p != "" && p != l.GroupVersion {
			continue
		}
		for i := range l.APIResources {
			r := &l.APIResources[i]
			gk := schema.GroupKind{Group: gv.Group, Kind: r.Kind}
			if !r.Namespaced || strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "list") || seen[gk] || r.Kind == clusterv1.ClusterKind {
				continue
			}
			seen[gk] = true
			kinds = append(kinds, gv.WithKind(r.Kind))
		}
	}
	slices.SortFunc(kinds, func(a, b schema.GroupVersionKind) int {
		return strings.Compare(a.Group+"/"+a.Kind, b.Group+"/"+b.Kind)
	})
	if err != nil {
		return kinds, fmt.Errorf("discovery: %w", err)
	}
	return kinds, nil
}

func (b *bundle) bootLogs(ctx context.Context) {
	cm := &corev1.ConfigMap{}
	err := b.src.Kube.Get(ctx, client.ObjectKey{Namespace: b.namespace, Name: provisioner.BootLogsConfigMap(b.cluster)}, cm)
	if err != nil {
		if client.IgnoreNotFound(err) != nil {
			b.fail("reading the boot logs", err)
		}
		return
	}
	raw, err := yaml.Marshal(cm.Data)
	if err != nil {
		b.fail("the boot logs", err)
		return
	}
	b.file("boot-logs.yaml", raw)
}

type event struct {
	Last    time.Time `json:"last"`
	Type    string    `json:"type"`
	Reason  string    `json:"reason"`
	Object  string    `json:"object"`
	Count   int32     `json:"count,omitempty"`
	Source  string    `json:"source,omitempty"`
	Message string    `json:"message"`
}

func (b *bundle) events(ctx context.Context) {
	var list corev1.EventList
	if err := b.src.Kube.List(ctx, &list, client.InNamespace(b.namespace)); err != nil {
		b.fail("listing the events", err)
		return
	}
	var out []event
	for i := range list.Items {
		e := &list.Items[i]
		if b.all && e.Type != corev1.EventTypeWarning || !b.all && !b.names[e.InvolvedObject.Name] {
			continue
		}
		last := e.LastTimestamp.Time
		if last.IsZero() {
			last = e.EventTime.Time
		}
		if last.IsZero() {
			last = e.CreationTimestamp.Time
		}
		source := e.Source.Component
		if source == "" {
			source = e.ReportingController
		}
		out = append(out, event{
			Last: last, Type: e.Type, Reason: e.Reason, Object: e.InvolvedObject.Kind + "/" + e.InvolvedObject.Name,
			Count: e.Count, Source: source, Message: redact.Text(e.Message),
		})
	}
	slices.SortStableFunc(out, func(x, y event) int { return x.Last.Compare(y.Last) })
	if b.all {
		out = out[max(0, len(out)-maxManagementEvents):]
	}
	raw, err := yaml.Marshal(out)
	if err != nil {
		b.fail("the events", err)
		return
	}
	b.file("events.yaml", raw)
}

func (b *bundle) logs(ctx context.Context) {
	if b.src.Clientset == nil {
		b.fail("the logs", errNoClientset)
		return
	}
	sources := append([]logSource{{namespace: b.src.ControllerNamespace, selector: "app.kubernetes.io/name=kubehenge-controller"}}, providerLogs...)
	for _, s := range sources {
		pods, err := b.src.Clientset.CoreV1().Pods(s.namespace).List(ctx, metav1.ListOptions{LabelSelector: s.selector})
		if err != nil {
			b.fail("listing the pods in "+s.namespace, err)
			continue
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			for j := range p.Spec.Containers {
				b.podLog(ctx, p, p.Spec.Containers[j].Name)
			}
		}
	}
}

func (b *bundle) podLog(ctx context.Context, p *corev1.Pod, container string) {
	what := "the log of " + p.Namespace + "/" + p.Name + " " + container
	stream, err := b.src.Clientset.CoreV1().Pods(p.Namespace).GetLogs(p.Name, &corev1.PodLogOptions{
		Container: container, TailLines: new(int64(logLines)), LimitBytes: new(int64(logBytes)), Timestamps: true,
	}).Stream(ctx)
	if err != nil {
		b.fail(what, err)
		return
	}
	defer func() { _ = stream.Close() }()
	kept, err := b.filter(io.LimitReader(stream, logBytes))
	if err != nil {
		b.fail(what, err)
	}
	b.file(path.Join("logs", p.Namespace, p.Name+"_"+container+".log"), kept)
}

func (b *bundle) journal(ctx context.Context) {
	if b.src.Journal == nil {
		return
	}
	raw, err := b.src.Journal(ctx)
	if errors.Is(err, ErrNotAppliance) {
		return
	}
	if err != nil {
		b.fail("reading the appliance's journals", err)
		return
	}
	kept, err := b.filter(strings.NewReader(string(raw)))
	if err != nil {
		b.fail("the appliance's journals", err)
	}
	b.file("logs/appliance/kubehenge.log", kept)
}

func newest(raw []byte) []byte {
	if len(raw) <= logBytes {
		return raw
	}
	raw = raw[len(raw)-logBytes:]
	if i := bytes.IndexByte(raw, '\n'); i >= 0 {
		raw = raw[i+1:]
	}
	return raw
}

func (b *bundle) updater(ctx context.Context) {
	if b.src.UpdateJournal != nil {
		raw, err := b.src.UpdateJournal(ctx)
		switch {
		case errors.Is(err, ErrNotAppliance):
		case err != nil:
			b.fail("reading the updater's journal", err)
		default:
			b.file("logs/appliance/kubehenge-update.log", []byte(redactLines(strings.Split(strings.TrimRight(string(newest(raw)), "\n"), "\n"))))
		}
	}
	if b.src.UpdateStatus != nil {
		raw, err := b.src.UpdateStatus()
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			b.fail("reading the updater's status.json", err)
		default:
			b.file("logs/appliance/update-status.json", []byte(redactLines(strings.Split(strings.TrimRight(string(newest(raw)), "\n"), "\n"))))
		}
	}
}

var quoted = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

func (b *bundle) filter(r io.Reader) ([]byte, error) {
	var kept redact.Lines
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), logBytes)
	for scan.Scan() {
		if line := scan.Text(); b.all || b.mentions(line) {
			kept.Add(line)
		}
	}
	if err := scan.Err(); err != nil {
		return []byte(ended(kept.Out)), fmt.Errorf("reading the log: %w", err)
	}
	return []byte(ended(kept.Out)), nil
}

func (b *bundle) mentions(line string) bool {
	inNamespace, named := false, false
	for _, m := range quoted.FindAllStringSubmatch(line, -1) {
		s := m[1]
		if ns, name, ok := strings.Cut(s, "/"); ok && ns == b.namespace && b.names[name] {
			return true
		}
		inNamespace = inNamespace || s == b.namespace
		named = named || b.names[s]
	}
	return inNamespace && named
}

func (b *bundle) manifest() {
	var s strings.Builder
	if b.all {
		fmt.Fprintf(&s, "Support bundle of the management cluster, written %s.\n\n", b.at.Format(time.RFC3339))
	} else {
		fmt.Fprintf(&s, "Support bundle of cluster %s/%s, written %s.\n\n", b.namespace, b.cluster, b.at.Format(time.RFC3339))
	}
	fmt.Fprintf(&s, "Kubehenge %s, Proxmox VE %s.\n", release.Version, cmp.Or(b.src.ProxmoxVE, "version not read"))
	s.WriteString("It holds no Secret. Secrets in what it holds are replaced by " + redact.Mark + ", but a log can still hold one the redaction misses: read it before you share it.\n")
	if !b.all {
		s.WriteString("The logs hold only the lines that name one of the objects under objects/.\n")
	}
	s.WriteString("\n")
	s.WriteString("Collected:\n")
	for _, c := range b.collected {
		s.WriteString("  ")
		s.WriteString(c)
		s.WriteString("\n")
	}
	if len(b.failed) > 0 {
		s.WriteString("\nNot collected:\n")
		for _, f := range b.failed {
			s.WriteString("  ")
			s.WriteString(f)
			s.WriteString("\n")
		}
	}
	b.file("manifest.txt", []byte(s.String()))
}

const applianceUnit = "/etc/systemd/system/kubehenge.service"

func ApplianceJournal(ctx context.Context) ([]byte, error) {
	return unitJournal(ctx, "kubehenge.service")
}

func ApplianceUpdateJournal(ctx context.Context) ([]byte, error) {
	return unitJournal(ctx, "kubehenge-update.service")
}

func unitJournal(ctx context.Context, unit string) ([]byte, error) {
	for _, p := range []string{"/run/systemd/system", applianceUnit} {
		if _, err := os.Stat(p); err != nil {
			return nil, ErrNotAppliance
		}
	}
	out, err := exec.CommandContext(ctx, "journalctl", "--no-pager", "--output", "short-iso", "--lines", "50000", "--unit", unit).Output() //nolint:gosec // unit is one of the appliance's two fixed unit names
	if err != nil {
		return nil, fmt.Errorf("journalctl: %w", err)
	}
	return out, nil
}
