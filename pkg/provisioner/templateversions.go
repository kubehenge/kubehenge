package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const KubeadmVersionsAnnotation = "kubehenge.dev/kubeadm-versions"

const NodeOSTemplatesAnnotation = "kubehenge.dev/node-os-templates"

const TalosTemplatesAnnotation = "kubehenge.dev/talos-templates"

type TemplateVersions struct {
	Client         client.Client
	ClassNamespace string
	Proxmox        *proxmox.Client
	Interval       time.Duration
	Soak           time.Duration
	Reader         client.Reader
	Now            func() time.Time
	Location       string

	loggedDown string
	record     map[string]map[string]string
}

func (*TemplateVersions) NeedLeaderElection() bool { return true }

func (p *TemplateVersions) Start(ctx context.Context) error {
	t := time.NewTicker(p.Interval)
	defer t.Stop()
	for {
		if err := p.publish(ctx); err != nil && ctx.Err() == nil {
			logFailure(ctrl.LoggerFrom(ctx).WithName("template-versions"), err, "recording the templates on the ClusterClasses")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (p *TemplateVersions) offer(ctx context.Context, seen *poolTemplates) error {
	kubeadm, err := encodeKubeadmVersions(seen.kubeadm)
	if err != nil {
		return err
	}
	return errors.Join(
		p.annotate(ctx, "kubeadm", KubeadmVersionsAnnotation, kubeadm),
		p.annotate(ctx, "rke2", NodeOSTemplatesAnnotation, joinNodeOSes(seen.nodeOSes[templates.RKE2])),
		p.annotate(ctx, "k3s", NodeOSTemplatesAnnotation, joinNodeOSes(seen.nodeOSes[templates.K3s])),
		p.annotate(ctx, "talos", TalosTemplatesAnnotation, strings.Join(seen.talos, ",")),
	)
}

func (p *TemplateVersions) publish(ctx context.Context) error {
	if p.Location == "" {
		return errors.Join(p.publishTemplates(ctx), p.publishSnapshotStorages(ctx))
	}
	record, err := templateRecord(ctx, p.Client, p.ClassNamespace, p.Location)
	if err != nil {
		return err
	}
	p.record = map[string]map[string]string{}
	for distribution, annotations := range record {
		p.record[distribution] = maps.Clone(annotations)
	}
	errs := []error{p.publishTemplates(ctx), p.publishSnapshotStorages(ctx)}
	if !maps.EqualFunc(record, p.record, maps.Equal) {
		errs = append(errs, writeTemplateRecord(ctx, p.Client, p.ClassNamespace, p.Location, p.record))
	}
	return errors.Join(errs...)
}

func (p *TemplateVersions) publishSnapshotStorages(ctx context.Context) error {
	storages, err := snapshotStorages(ctx, p.Proxmox)
	if err != nil {
		return err
	}
	list := strings.Join(storages, ",")
	return errors.Join(
		p.annotate(ctx, "kubeadm", SnapshotStoragesAnnotation, list),
		p.annotate(ctx, "rke2", SnapshotStoragesAnnotation, list),
		p.annotate(ctx, "k3s", SnapshotStoragesAnnotation, list),
		p.annotate(ctx, "talos", SnapshotStoragesAnnotation, list),
	)
}

func (p *TemplateVersions) publishTemplates(ctx context.Context) error {
	seen, err := listPoolTemplates(ctx, p.Proxmox)
	if err != nil {
		return err
	}
	builds, err := seen.builds.Encode()
	if err != nil {
		return err
	}
	down, err := encodeTemplatesDown(seen.down)
	if err != nil {
		return err
	}
	if now := downTemplates(seen.down); now != p.loggedDown {
		log := ctrl.LoggerFrom(ctx).WithName("template-versions")
		if now == "" {
			log.Info("every template node is online again")
		} else {
			log.Info("templates on nodes that are down are left out of the templates on offer", "templates", now)
		}
		p.loggedDown = now
	}
	older, err := seen.older.Encode()
	if err != nil {
		return err
	}
	err = errors.Join(
		p.retryOlder(ctx, &seen),
		p.healMissing(ctx, &seen),
		p.annotate(ctx, "kubeadm", TemplatesDownAnnotation, down),
		p.annotate(ctx, "rke2", TemplatesDownAnnotation, down),
		p.annotate(ctx, "k3s", TemplatesDownAnnotation, down),
		p.annotate(ctx, "talos", TemplatesDownAnnotation, down),
		p.offer(ctx, &seen),
		p.annotate(ctx, "kubeadm", NodeImageBuildsAnnotation, builds),
		p.annotate(ctx, "rke2", NodeImageBuildsAnnotation, builds),
		p.annotate(ctx, "k3s", NodeImageBuildsAnnotation, builds),
		p.annotate(ctx, "kubeadm", NodeImageOlderAnnotation, older),
		p.annotate(ctx, "rke2", NodeImageOlderAnnotation, older),
		p.annotate(ctx, "k3s", NodeImageOlderAnnotation, older),
	)
	p.markTemplateNodes(ctx, seen.down, seen.builds)
	return err
}

func encodeKubeadmVersions(versions map[templates.NodeOS][]kubeVersion) (string, error) {
	raw := map[string][]string{}
	for nodeOS, list := range versions {
		for _, v := range list {
			raw[nodeOS.String()] = append(raw[nodeOS.String()], v.Raw)
		}
	}
	out, err := json.Marshal(raw)
	if err != nil {
		return "", fmt.Errorf("writing %s: %w", KubeadmVersionsAnnotation, err)
	}
	return string(out), nil
}

func ParseKubeadmVersions(s string) (map[string][]string, error) {
	out := map[string][]string{}
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("reading %s: %w", KubeadmVersionsAnnotation, err)
	}
	return out, nil
}

func joinNodeOSes(list []templates.NodeOS) string {
	out := make([]string, len(list))
	for i, o := range list {
		out[i] = o.String()
	}
	return strings.Join(out, ",")
}

func (p *TemplateVersions) annotate(ctx context.Context, distribution, key, value string) error {
	if p.Location != "" {
		if p.record[distribution] == nil {
			p.record[distribution] = map[string]string{}
		}
		p.record[distribution][key] = value
		return nil
	}
	class := &clusterv1.ClusterClass{}
	err := p.Client.Get(ctx, client.ObjectKey{Namespace: p.ClassNamespace, Name: ClassPrefix + distribution}, class)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the %s ClusterClass: %w", distribution, err)
	}
	if got, ok := class.Annotations[key]; ok && got == value {
		return nil
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, key, value)
	if err := p.Client.Patch(ctx, class, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("annotating the %s ClusterClass: %w", distribution, err)
	}
	return nil
}
