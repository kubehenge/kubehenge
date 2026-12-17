package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const TemplatesDownAnnotation = "kubehenge.dev/templates-down"

const TemplateNodeDownCondition = "TemplateNodeDown"

const TemplateNodeDownReason = "NodeDown"

const NodeImageHeldCondition = "NodeImageHeld"

const NodeImageHeldTemplateNodeDown = "TemplateNodeDown"

func (b NodeImageBuilds) without(down []DownTemplate) NodeImageBuilds {
	out := NodeImageBuilds{}
	for key, list := range b {
		out[key] = slices.DeleteFunc(slices.Clone(list), func(at time.Time) bool {
			_, isDown := downBuild(down, key, at)
			return isDown
		})
	}
	return out
}

func downBuild(down []DownTemplate, lineKey string, at time.Time) (DownTemplate, bool) {
	for _, d := range down {
		if built, has := templates.BuildOf(d.Tags); has && built.Equal(at) && templates.LineKey(d.Tags) == lineKey {
			return d, true
		}
	}
	return DownTemplate{}, false
}

func nextBuild(builds NodeImageBuilds, down []DownTemplate, line []string, t, now time.Time, soak time.Duration) (waiting, bool) {
	from, ok := builds.Pick(line, t, soak)
	next, nextOK := builds.Pick(line, now, soak)
	if !ok || !nextOK || next.Equal(from) {
		return waiting{}, false
	}
	key := templates.LineKey(line)
	if _, runsDown := downBuild(down, key, from); runsDown {
		return waiting{from: from, to: next}, true
	}
	if up, upOK := builds.without(down).Pick(line, now, soak); upOK && !up.Equal(from) {
		return waiting{from: from, to: up}, true
	}
	blocked, _ := downBuild(down, key, next)
	return waiting{from: from, to: next, blocked: blocked}, false
}

func refreshTime(builds NodeImageBuilds, line []string, to, now time.Time, soak time.Duration) time.Time {
	if newest, ok := builds.Pick(line, now, soak); ok && newest.Equal(to) {
		return now
	}
	return to.Add(soak)
}

func (u *Upgrader) markNodeImageHeld(ctx context.Context, c *clusterv1.Cluster, blocked DownTemplate) error {
	found := meta.FindStatusCondition(c.Status.Conditions, NodeImageHeldCondition)
	var cond *metav1.Condition
	if blocked.Node != "" {
		cond = &metav1.Condition{Type: NodeImageHeldCondition, Status: metav1.ConditionTrue, Reason: NodeImageHeldTemplateNodeDown, Message: blocked.BuildMessage()}
	}
	switch {
	case cond == nil && found == nil:
		return nil
	case cond != nil && found != nil && found.Status == cond.Status && found.Reason == cond.Reason && found.Message == cond.Message:
		return nil
	}
	key := client.ObjectKeyFromObject(c)
	if _, err := markCluster(ctx, u.Client, nil, key, NodeImageHeldCondition, cond); err != nil {
		return err
	}
	// The write moved the resource version that the refresh's own patch is made against.
	if err := u.Client.Get(ctx, key, c); err != nil {
		return fmt.Errorf("reading the cluster again: %w", err)
	}
	return nil
}

type DownTemplate struct {
	Name string   `json:"name,omitempty"`
	VMID int      `json:"vmid"`
	Node string   `json:"node"`
	Tags []string `json:"tags"`
}

func (d DownTemplate) BuildMessage() string {
	at, _ := templates.BuildOf(d.Tags)
	return fmt.Sprintf("Build %s is on node %s, which is down", templates.BuildTag(at), d.Node)
}

func (d DownTemplate) What() string {
	if d.Name != "" {
		return d.Name
	}
	return fmt.Sprintf("VM %d", d.VMID)
}

func (d DownTemplate) Message() string {
	return fmt.Sprintf("Template %s is on node %s, which is down. Start the node, or move the template to a node that is up", d.What(), d.Node)
}

func encodeTemplatesDown(down []DownTemplate) (string, error) {
	if len(down) == 0 {
		return "", nil
	}
	sorted := slices.SortedFunc(slices.Values(down), func(a, b DownTemplate) int { return a.VMID - b.VMID })
	out, err := json.Marshal(sorted)
	if err != nil {
		return "", fmt.Errorf("writing %s: %w", TemplatesDownAnnotation, err)
	}
	return string(out), nil
}

func ClassTemplatesDown(class *clusterv1.ClusterClass) ([]DownTemplate, error) {
	recorded := class.Annotations[TemplatesDownAnnotation]
	if recorded == "" {
		return nil, nil
	}
	var down []DownTemplate
	if err := json.Unmarshal([]byte(recorded), &down); err != nil {
		return nil, fmt.Errorf("reading %s: %w", TemplatesDownAnnotation, err)
	}
	return down, nil
}

func clusterTemplateDown(c *clusterv1.Cluster, down []DownTemplate, builds NodeImageBuilds, soak time.Duration) (DownTemplate, bool, error) {
	if len(down) == 0 {
		return DownTemplate{}, false, nil
	}
	wanted, err := clonedFrom(c, builds, soak)
	if err != nil {
		return DownTemplate{}, false, err
	}
	for _, d := range down {
		tags := templates.NormaliseTags(d.Tags)
		if slices.ContainsFunc(wanted, func(w []string) bool { return slices.Equal(w, tags) }) {
			return d, true, nil
		}
	}
	return DownTemplate{}, false, nil
}

func clonedFrom(c *clusterv1.Cluster, builds NodeImageBuilds, soak time.Duration) ([][]string, error) {
	if isTalos(c) {
		image, err := TalosImage(c)
		if err != nil {
			return nil, err
		}
		line, err := TalosLine(image)
		if err != nil {
			return nil, err
		}
		return [][]string{templates.NormaliseTags(line)}, nil
	}
	t, err := NodeImageTime(c)
	if err != nil {
		return nil, err
	}
	lines, err := ClusterLines(c)
	if err != nil {
		return nil, err
	}
	var wanted [][]string
	for _, line := range lines {
		if at, ok := builds.Pick(line, t, soak); ok {
			wanted = append(wanted, templates.NormaliseTags(append(slices.Clone(line), templates.BuildTag(at))))
		}
	}
	return wanted, nil
}

func (h *Hooks) checkTemplateNode(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	down, err := ClassTemplatesDown(class)
	if err != nil || len(down) == 0 {
		return err
	}
	builds := NodeImageBuilds{}
	if !isTalos(cluster) {
		if builds, err = recordedBuilds(class); err != nil {
			return nil //nolint:nilerr // nothing to judge by yet
		}
	}
	d, found, err := clusterTemplateDown(cluster, down, builds, h.Soak)
	if err != nil || !found {
		return err
	}
	return fmt.Errorf("%s", d.Message()) //nolint:err113 // says all a person needs
}

func (p *TemplateVersions) markTemplateNodes(ctx context.Context, down []DownTemplate, builds NodeImageBuilds) {
	eachCluster(ctx, p.Client, p.ClassNamespace, "template-versions", func(ctx context.Context, cluster *clusterv1.Cluster) error {
		if !cluster.DeletionTimestamp.IsZero() {
			return nil
		}
		var cond *metav1.Condition
		d, found, err := clusterTemplateDown(cluster, down, builds, p.Soak)
		if err != nil {
			return err
		}
		if found {
			cond = &metav1.Condition{Type: TemplateNodeDownCondition, Status: metav1.ConditionTrue, Reason: TemplateNodeDownReason, Message: d.Message()}
		}
		_, err = markCluster(ctx, p.Client, nil, client.ObjectKeyFromObject(cluster), TemplateNodeDownCondition, cond)
		return err
	})
}

func downTemplates(resources []DownTemplate) string {
	names := make([]string, len(resources))
	for i, d := range resources {
		names[i] = fmt.Sprintf("%s on %s", d.What(), d.Node)
	}
	return strings.Join(names, ", ")
}
