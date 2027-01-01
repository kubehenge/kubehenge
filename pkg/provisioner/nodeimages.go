package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	NodeImageAnnotation          = "kubehenge.dev/node-image"
	NodeImageRefreshedAnnotation = "kubehenge.dev/node-image-refreshed"
	NodeImageHeldAnnotation      = "kubehenge.dev/node-image-held"
	NodeImageBuildsAnnotation    = "kubehenge.dev/node-image-builds"
	NodeImageOlderAnnotation     = "kubehenge.dev/node-image-older"
	DefaultNodeImageSoak         = 24 * time.Hour
)

type NodeImageBuilds map[string][]time.Time

func ParseNodeImageBuilds(s string) (NodeImageBuilds, error) {
	raw := map[string][]string{}
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return nil, fmt.Errorf("reading %s: %w", NodeImageBuildsAnnotation, err)
	}
	out := NodeImageBuilds{}
	for line, stamps := range raw {
		for _, stamp := range stamps {
			at, err := time.Parse(time.RFC3339, stamp)
			if err != nil {
				return nil, fmt.Errorf("reading %s: line %s: %w", NodeImageBuildsAnnotation, line, err)
			}
			out[line] = append(out[line], at.UTC())
		}
		slices.SortFunc(out[line], time.Time.Compare)
	}
	return out, nil
}

func (b NodeImageBuilds) Encode() (string, error) {
	raw := map[string][]string{}
	for line, builds := range b {
		sorted := slices.SortedFunc(slices.Values(builds), time.Time.Compare)
		stamps := make([]string, len(sorted))
		for i, at := range sorted {
			stamps[i] = at.UTC().Format(time.RFC3339)
		}
		raw[line] = stamps
	}
	out, err := json.Marshal(raw)
	if err != nil {
		return "", fmt.Errorf("writing %s: %w", NodeImageBuildsAnnotation, err)
	}
	return string(out), nil
}

func (b NodeImageBuilds) Lines() []string {
	return slices.Sorted(maps.Keys(b))
}

func (b NodeImageBuilds) Pick(line []string, t time.Time, soak time.Duration) (time.Time, bool) {
	builds := b[templates.LineKey(line)]
	if len(builds) == 0 {
		return time.Time{}, false
	}
	picked := builds[0]
	for _, at := range builds {
		if !at.Add(soak).After(t) {
			picked = at
		}
	}
	return picked, true
}

func (b NodeImageBuilds) Waiting(line []string, t, now time.Time, soak time.Duration) (time.Time, bool) {
	at, ok := b.Pick(line, t, soak)
	next, nextOK := b.Pick(line, now, soak)
	if !ok || !nextOK || next.Equal(at) {
		return time.Time{}, false
	}
	return next, true
}

func (b NodeImageBuilds) Newer(line []string, than time.Time) (time.Time, bool) {
	for _, at := range b[templates.LineKey(line)] {
		if at.After(than) {
			return at, true
		}
	}
	return time.Time{}, false
}

func NodeImageTime(c *clusterv1.Cluster) (time.Time, error) {
	v, ok := c.Annotations[NodeImageAnnotation]
	if !ok {
		return c.CreationTimestamp.UTC(), nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("cluster %s/%s: %s: %w", c.Namespace, c.Name, NodeImageAnnotation, err)
	}
	return t.UTC(), nil
}

func RefreshesNodes(c *clusterv1.Cluster) bool {
	return !isTalos(c)
}

const NodeOSVariable = "nodeOS"

func ClusterNodeOS(c *clusterv1.Cluster) (templates.NodeOS, error) {
	o, set, err := optionalVariable[templates.NodeOS](c, NodeOSVariable)
	if err != nil || !set {
		return templates.DefaultNodeOS, err
	}
	return o, nil
}

func MachineLine(distribution, version string, os templates.NodeOS) ([]string, error) {
	t, err := MachineTemplate(distribution, version, os)
	if err != nil {
		return nil, err
	}
	return t.Tags, nil
}

func MachineTemplate(distribution, version string, os templates.NodeOS) (templates.Template, error) {
	req := templates.Request{Distribution: templates.Distribution(distribution), NodeOS: os}
	switch req.Distribution {
	case templates.RKE2, templates.K3s:
	case templates.Kubeadm:
		req.KubernetesVersion = version
	case templates.Talos:
		return templates.Template{}, fmt.Errorf("%s machines boot Talos images, which no template line refreshes", distribution)
	default:
		return templates.Template{}, fmt.Errorf("no template line for %s machines", distribution)
	}
	t, err := templates.Plan(&req)
	if err != nil {
		return templates.Template{}, fmt.Errorf("planning the template of %s %s machines on %s: %w", distribution, version, os, err)
	}
	return t, nil
}

func ClusterLines(c *clusterv1.Cluster) ([][]string, error) {
	dist := strings.TrimPrefix(c.Spec.Topology.ClassRef.Name, ClassPrefix)
	os, err := ClusterNodeOS(c)
	if err != nil {
		return nil, err
	}
	versions := []string{c.Spec.Topology.Version}
	if cp := c.Status.ControlPlane; cp != nil {
		for _, v := range cp.Versions {
			versions = append(versions, v.Version)
		}
	}
	if w := c.Status.Workers; w != nil {
		for _, v := range w.Versions {
			versions = append(versions, v.Version)
		}
	}
	var lines [][]string
	seen := map[string]bool{}
	for _, v := range versions {
		line, err := MachineLine(dist, v, os)
		if err != nil {
			return nil, err
		}
		if key := templates.LineKey(line); !seen[key] {
			seen[key] = true
			lines = append(lines, line)
		}
	}
	return lines, nil
}

const proxmoxMachineTemplate = "ProxmoxMachineTemplate"

func kindOf(item *runtimehooksv1.GeneratePatchesRequestItem) string {
	var object metav1.TypeMeta
	if len(item.Object.Raw) == 0 || json.Unmarshal(item.Object.Raw, &object) != nil {
		return ""
	}
	return object.Kind
}

type nodeImages struct {
	hooks   *Hooks
	cluster *clusterv1.Cluster

	loaded        bool
	refreshed     bool
	distribution  string
	os            templates.NodeOS
	t             time.Time
	builds        NodeImageBuilds
	talos         []string
	talosContract string
}

func (n *nodeImages) load(ctx context.Context) error {
	if n.loaded {
		return nil
	}
	c := n.cluster
	var err error
	n.distribution = strings.TrimPrefix(c.Spec.Topology.ClassRef.Name, ClassPrefix)
	n.refreshed = RefreshesNodes(c)
	n.loaded = true
	if isTalos(c) {
		var image string
		if image, err = TalosImage(c); err != nil {
			return err
		}
		if n.talosContract, err = templates.TalosContract(image); err != nil {
			return fmt.Errorf("cluster %s/%s: %w", c.Namespace, c.Name, err)
		}
		n.talos, err = TalosLine(image)
		return err
	}
	if !n.refreshed {
		return nil
	}
	if n.os, err = ClusterNodeOS(c); err != nil {
		return err
	}
	if n.t, err = NodeImageTime(c); err != nil {
		return err
	}
	n.builds, err = ClassBuilds(ctx, n.hooks.Reader, c)
	return err
}

func (n *nodeImages) patch(ctx context.Context, item *runtimehooksv1.GeneratePatchesRequestItem) ([]byte, error) {
	if err := n.load(ctx); err != nil {
		return nil, err
	}
	if n.talos != nil {
		return selectTags(n.talos)
	}
	if !n.refreshed {
		return nil, nil
	}
	version, err := builtinVersion(item.Variables, item.HolderReference.Kind != "MachineDeployment")
	if err != nil {
		return nil, err
	}
	line, err := MachineLine(n.distribution, version, n.os)
	if err != nil {
		return nil, err
	}
	at, ok := n.builds.Pick(line, n.t, n.hooks.Soak)
	if !ok {
		return nil, fmt.Errorf("the template pool holds no template %s. The controller builds it on its own", strings.Join(line, ";"))
	}
	return selectTags(templates.NormaliseTags(append(slices.Clone(line), templates.BuildTag(at))))
}

const (
	talosControlPlaneTemplate = "TalosControlPlaneTemplate"
	talosConfigTemplate       = "TalosConfigTemplate"
)

var talosContractPaths = map[string]string{
	talosControlPlaneTemplate: "/spec/template/spec/controlPlaneConfig/controlplane/talosVersion",
	talosConfigTemplate:       "/spec/template/spec/talosVersion",
}

func (n *nodeImages) contract(ctx context.Context, item *runtimehooksv1.GeneratePatchesRequestItem) ([]byte, error) {
	if err := n.load(ctx); err != nil {
		return nil, err
	}
	if n.talos == nil {
		return nil, nil
	}
	patch, err := json.Marshal([]map[string]any{addOp(talosContractPaths[kindOf(item)], n.talosContract)})
	if err != nil {
		return nil, fmt.Errorf("patching the Talos configuration schema: %w", err)
	}
	return patch, nil
}

func selectTags(tags []string) ([]byte, error) {
	patch, err := json.Marshal([]map[string]any{
		{"op": "replace", "path": templateSpec + "/templateSelector/matchTags", "value": tags},
	})
	if err != nil {
		return nil, fmt.Errorf("patching the template selector: %w", err)
	}
	return patch, nil
}

func (p *UpgradePolicy) RefreshesNodeImages() bool {
	return p.NodeImages == nil || *p.NodeImages
}

func (w *Window) Next(from time.Time) (time.Time, error) {
	open, err := w.Open(from)
	if err != nil || open {
		return from, err
	}
	loc, hm, err := w.zoneAndStart()
	if err != nil {
		return time.Time{}, err
	}
	t := from.In(loc)
	const horizon = 62
	for ahead := range horizon {
		day := t.AddDate(0, 0, ahead)
		opens := time.Date(day.Year(), day.Month(), day.Day(), hm.Hour(), hm.Minute(), 0, 0, loc)
		if w.onDay(day) && opens.After(from) {
			return opens, nil
		}
	}
	return time.Time{}, fmt.Errorf("the window does not open within %d days", horizon)
}
