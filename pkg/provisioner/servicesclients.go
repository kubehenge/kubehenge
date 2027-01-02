package provisioner

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	SharedServicesVariable = "sharedServices"
	ServicesConnected      = "ServicesConnected"

	senderSecretSuffix = "-services-sender"
	sharedOutput       = "services"
	sharedClusterLabel = "cluster"

	// A Secret's keys hold no name a log output can have, so these never meet a user's.
	senderCAKey   = "_services.ca"
	senderCertKey = "_services.crt"
	senderKeyKey  = "_services.key"
)

type SharedServices struct {
	Metrics bool `json:"metrics"`
	Logs    bool `json:"logs"`
}

func SharedServicesOf(c *clusterv1.Cluster) (SharedServices, error) {
	shared, _, err := optionalVariable[SharedServices](c, SharedServicesVariable)
	if HostsServices(c) {
		return SharedServices{}, nil
	}
	return shared, err
}

// sharedSender is what a cluster sends to the services cluster with. A URL left empty sends nothing there.
type sharedSender struct {
	label               string
	metricsURL, logsURL string
	ca, cert, key       []byte
}

func (s *sharedSender) version() string {
	sum := sha256.Sum256(append(append([]byte{}, s.ca...), s.cert...))
	return sharedOutput + "=" + s.logsURL + "/" + hex.EncodeToString(sum[:])
}

// The label is set on what goes to the services cluster alone, so that local metrics and alerts stay as they were.
func (s *sharedSender) remoteWrite() map[string]any {
	selector := func(key string) map[string]any { return map[string]any{"name": prometheusSecret, "key": key} }
	return map[string]any{
		"name": ServicesName,
		"url":  s.metricsURL,
		"tlsConfig": map[string]any{
			"ca":        map[string]any{"secret": selector(senderCAKey)},
			"cert":      map[string]any{"secret": selector(senderCertKey)},
			"keySecret": selector(senderKeyKey),
		},
		"writeRelabelConfigs": []any{map[string]any{"targetLabel": sharedClusterLabel, "replacement": s.label}},
	}
}

// A services cluster that is dead, slow or full must not hold up the local Loki: loki.write blocks its
// source while it retries, so it gives a batch up after one retry.
func (s *sharedSender) lokiWrite() string {
	file := func(key string) string { return strconv.Quote(logOutputsPath + "/" + key) }
	return fmt.Sprintf(`loki.write %q {
  external_labels = { %s = %s }
  endpoint {
    url                 = %s
    max_backoff_retries = 1
    max_backoff_period  = "5s"
    remote_timeout      = "5s"
    tls_config {
      ca_file     = %s
      cert_file   = %s
      key_file    = %s
      min_version = "TLS13"
    }
  }
}
`, sharedOutput, sharedClusterLabel, strconv.Quote(s.label), strconv.Quote(s.logsURL), file(senderCAKey), file(senderCertKey), file(senderKeyKey))
}

// connectServices adds to the add-ons where the cluster sends its metrics and logs. It asks the services
// cluster nothing, so that one that is down or gone holds nothing up.
func (r *Reconciler) connectServices(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) error {
	if HostsServices(cluster) {
		return r.receiveServices(ctx, cluster, addons)
	}
	wanted, err := SharedServicesOf(cluster)
	if err != nil {
		return err
	}
	if !wanted.Metrics && !wanted.Logs {
		if meta.FindStatusCondition(cluster.Status.Conditions, ServicesConnected) == nil {
			return nil
		}
		return r.markConnected(ctx, cluster, nil)
	}
	record, found, err := ReadServices(ctx, liveOr(r.Reader, r.Client), r.ClassNamespace)
	if err != nil {
		return err
	}
	ca := &meshCA{}
	if found {
		if ca, found, err = r.keptServicesCA(ctx); err != nil {
			return err
		}
	}
	var lines []string
	sent := true
	send := func(service string, want bool, offered string, runs bool) bool {
		var why string
		switch {
		case !want:
			return false
		case !runs:
			why = " wait: the add-on is switched off on this cluster"
		case !found:
			why = " wait: there is no services cluster"
		case offered == "":
			why = " wait: the services cluster does not take them"
		default:
			lines = append(lines, service+" are sent to the services cluster")
			return true
		}
		sent, lines = false, append(lines, service+why)
		return false
	}
	metrics := send("metrics", wanted.Metrics, record.Metrics, addons.Monitoring.Enabled)
	logs := send("logs", wanted.Logs, record.Logs, addons.logsOn())
	if metrics || logs {
		sender, err := r.senderFor(ctx, cluster, ca)
		if err != nil {
			return err
		}
		if metrics {
			sender.metricsURL = record.MetricsURL()
			addons.Monitoring.sender = sender
		}
		if logs {
			sender.logsURL = record.LogsURL()
			addons.Logs.Outputs = append(addons.Logs.Outputs, LogOutput{Name: sharedOutput, Kind: logOutputLoki, Endpoint: sender.logsURL, sender: sender})
		}
	}
	condition := &metav1.Condition{Status: metav1.ConditionTrue, Reason: "Connected", Message: strings.Join(lines, ". ")}
	if !sent {
		condition.Status, condition.Reason = metav1.ConditionFalse, "NotConnected"
	}
	return r.markConnected(ctx, cluster, condition)
}

func (r *Reconciler) markConnected(ctx context.Context, cluster *clusterv1.Cluster, condition *metav1.Condition) error {
	if _, err := markCluster(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(cluster), ServicesConnected, condition); err != nil {
		return fmt.Errorf("marking what the cluster sends: %w", err)
	}
	return nil
}

func (r *Reconciler) keptServicesCA(ctx context.Context) (*meshCA, bool, error) {
	s := &corev1.Secret{}
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: r.ClassNamespace, Name: ServicesName}, s)
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading the services CA: %w", err)
	}
	ca, err := parseNamedCA("shared services' CA", s.Data[meshCAKey], s.Data[servicesCAKeyKey])
	return ca, err == nil, err
}

func (r *Reconciler) senderFor(ctx context.Context, cluster *clusterv1.Cluster, ca *meshCA) (*sharedSender, error) {
	label := cluster.Namespace + "." + cluster.Name
	cert := meshCert{commonName: label, usage: x509.ExtKeyUsageClientAuth, groups: []string{sendersGroup}}
	secret := &corev1.Secret{Namespace: cluster.Namespace, Name: cluster.Name + senderSecretSuffix}
	var keepErr error
	err := applyOwned(ctx, r.Client, cluster, secret, func(s *corev1.Secret) { keepErr = ca.keep(s, &cert, time.Now()) })
	if err == nil {
		err = keepErr
	}
	if err != nil {
		return nil, err
	}
	return &sharedSender{
		label: label, ca: secret.Data[meshCAKey], cert: secret.Data[corev1.TLSCertKey], key: secret.Data[corev1.TLSPrivateKeyKey],
	}, nil
}

// receiveServices makes a services cluster's Prometheus and Loki take the others' once their certificate is written.
func (r *Reconciler) receiveServices(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) error {
	host, _, err := ServicesOf(cluster)
	if err != nil {
		return err
	}
	if addons.Logs.SizeGiB == 0 {
		addons.Logs.SizeGiB = centralDiskGiB
	}
	record, found, err := ReadServices(ctx, liveOr(r.Reader, r.Client), r.ClassNamespace)
	if err != nil || !found || record.Cluster != client.ObjectKeyFromObject(cluster) {
		return err
	}
	addons.Monitoring.receives = host.Metrics && record.Metrics != ""
	addons.Logs.receives = host.Logs && record.Logs != ""
	return nil
}

// defaultSharedServices connects a new cluster to what the services cluster takes, and keeps what a cluster
// uses when a later write leaves it out.
func (d *ClusterDefaulter) defaultSharedServices(ctx context.Context, c *clusterv1.Cluster) error {
	named := func(v clusterv1.ClusterVariable) bool { return v.Name == SharedServicesVariable }
	if slices.ContainsFunc(c.Spec.Topology.Variables, named) {
		return nil
	}
	if req, err := admission.RequestFromContext(ctx); err == nil && req.Operation == admissionv1.Update {
		var old clusterv1.Cluster
		if err = json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return fmt.Errorf("reading the stored cluster: %w", err)
		}
		if i := slices.IndexFunc(old.Spec.Topology.Variables, named); i >= 0 {
			c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, old.Spec.Topology.Variables[i])
		}
		return nil
	}
	if d.Hooks.Reader == nil || HostsServices(c) {
		return nil
	}
	addons, err := addonsOf(c)
	if err != nil {
		return nil //nolint:nilerr // refused by the checks of the variables
	}
	record, found, err := ReadServices(ctx, d.Hooks.Reader, d.Hooks.ClassNamespace)
	if err != nil || !found {
		return err
	}
	shared := SharedServices{
		Metrics: record.Metrics != "" && addons.Monitoring.Enabled,
		Logs:    record.Logs != "" && addons.logsOn(),
	}
	if !shared.Metrics && !shared.Logs {
		return nil
	}
	raw, err := json.Marshal(shared)
	if err != nil {
		return fmt.Errorf("writing the shared services: %w", err)
	}
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: SharedServicesVariable, Value: apiextensionsv1.JSON{Raw: raw}})
	return nil
}
