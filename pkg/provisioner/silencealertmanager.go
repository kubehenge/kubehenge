package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"k8s.io/client-go/kubernetes"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// silenceMatcher is one label match of an Alertmanager silence.
type silenceMatcher struct {
	Name    string `json:"name"`
	Value   string `json:"value"`
	IsRegex bool   `json:"isRegex"`
	IsEqual bool   `json:"isEqual"`
}

// alertmanagerSilence is a silence as Alertmanager's API v2 has it.
type alertmanagerSilence struct {
	ID        string           `json:"id,omitempty"`
	Matchers  []silenceMatcher `json:"matchers"`
	StartsAt  time.Time        `json:"startsAt"`
	EndsAt    time.Time        `json:"endsAt"`
	CreatedBy string           `json:"createdBy"`
	Comment   string           `json:"comment"`
	Status    silenceStatus    `json:"status,omitzero"`
}

const serviceProxy = "proxy"

type silenceStatus struct {
	State string `json:"state,omitempty"`
}

// silenceNodeLabel is the label of an alert that names its node.
const silenceNodeLabel = "node"

// silenceExpired is the state of a silence that has ended.
const silenceExpired = "expired"

// AlertmanagerAPI is the part of a workload cluster's Alertmanager that silences use.
type AlertmanagerAPI interface {
	silences(ctx context.Context) ([]alertmanagerSilence, error)
	// set makes the silence, or changes the one s.ID names, and returns its ID.
	set(ctx context.Context, s *alertmanagerSilence) (string, error)
	expire(ctx context.Context, id string) error
}

// proxyAlertmanager reaches Alertmanager through the workload cluster's API server, as the
// interface reads its alerts.
type proxyAlertmanager struct {
	kube kubernetes.Interface
}

func (*proxyAlertmanager) path(tail ...string) []string {
	return append([]string{"/api/v1/namespaces", MonitoringNamespace, "services", AlertmanagerProxyName, serviceProxy}, tail...)
}

func (p *proxyAlertmanager) silences(ctx context.Context) ([]alertmanagerSilence, error) {
	body, err := p.kube.CoreV1().RESTClient().Get().AbsPath(p.path("api/v2/silences")...).DoRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Alertmanager's silences: %w", err)
	}
	var out []alertmanagerSilence
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("reading Alertmanager's silences: %w", err)
	}
	return out, nil
}

func (p *proxyAlertmanager) set(ctx context.Context, s *alertmanagerSilence) (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("encoding a silence: %w", err)
	}
	body, err := p.kube.CoreV1().RESTClient().Post().AbsPath(p.path("api/v2/silences")...).
		SetHeader("Content-Type", "application/json").Body(bytes.NewReader(raw)).DoRaw(ctx)
	if err != nil {
		return "", fmt.Errorf("making a silence in Alertmanager: %w", err)
	}
	var out struct {
		ID string `json:"silenceID"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.ID == "" {
		return "", fmt.Errorf("reading Alertmanager's answer to a silence: %w", err)
	}
	return out.ID, nil
}

func (p *proxyAlertmanager) expire(ctx context.Context, id string) error {
	if _, err := p.kube.CoreV1().RESTClient().Delete().AbsPath(p.path("api/v2/silence", url.PathEscape(id))...).DoRaw(ctx); err != nil {
		return fmt.Errorf("expiring a silence in Alertmanager: %w", err)
	}
	return nil
}

// Alertmanager reaches the cluster's Alertmanager, and found is false until the cluster's API server
// can be reached.
func (rs *Remotes) Alertmanager(ctx context.Context, cluster *clusterv1.Cluster) (AlertmanagerAPI, bool, error) { //nolint:ireturn // tests stand in for it
	r, found, err := rs.get(ctx, cluster)
	if err != nil || !found {
		return nil, found, err
	}
	cs, err := kubernetes.NewForConfig(r.config)
	if err != nil {
		return nil, false, fmt.Errorf("a client for cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	return &proxyAlertmanager{kube: cs}, true, nil
}
