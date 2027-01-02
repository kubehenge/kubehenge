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
	ctrl "sigs.k8s.io/controller-runtime"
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

	// Where the cluster sent last, which it goes on with while the services cannot be looked up.
	senderMetricsKey = "metricsURL"
	senderLogsKey    = "logsURL"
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
// A workload's own cluster label is kept as exported_cluster, as Prometheus keeps one a scrape would overwrite.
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
		"writeRelabelConfigs": []any{
			map[string]any{"sourceLabels": []any{sharedClusterLabel}, "regex": "(.+)", "targetLabel": "exported_" + sharedClusterLabel},
			map[string]any{"targetLabel": sharedClusterLabel, "replacement": s.label},
		},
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
	sender, condition, err := r.lookUpServices(ctx, cluster, wanted, addons)
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("the shared services could not be looked up", "reason", err.Error())
		addons.servicesUnread = true
		condition = &metav1.Condition{Status: metav1.ConditionUnknown, Reason: "LookupFailed", Message: "sending stays as it was, the shared services could not be looked up: " + err.Error()}
		if sender, err = r.lastSender(ctx, cluster, wanted); err != nil {
			return err
		}
	}
	addons.send(sender)
	return r.markConnected(ctx, cluster, condition)
}

// lookUpServices says what the cluster sends to the services cluster now, and why not more.
func (r *Reconciler) lookUpServices(ctx context.Context, cluster *clusterv1.Cluster, wanted SharedServices, addons *Addons) (*sharedSender, *metav1.Condition, error) {
	record, found, err := ReadServices(ctx, liveOr(r.Reader, r.Client), r.ClassNamespace)
	if err != nil {
		return nil, nil, err
	}
	ca, gone := &meshCA{}, false
	if found {
		if ca, found, err = r.keptServicesCA(ctx); err != nil {
			return nil, nil, err
		}
		err = r.Client.Get(ctx, record.Cluster, &clusterv1.Cluster{})
		if gone = apierrors.IsNotFound(err); err != nil && !gone {
			return nil, nil, fmt.Errorf("reading the services cluster: %w", err)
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
	metricsURL, logsURL := "", ""
	if send("metrics", wanted.Metrics, record.Metrics, addons.Monitoring.Enabled) {
		metricsURL = record.MetricsURL()
	}
	if send("logs", wanted.Logs, record.Logs, addons.logsOn()) {
		logsURL = record.LogsURL()
	}
	var sender *sharedSender
	if metricsURL != "" || logsURL != "" {
		if sender, err = r.senderFor(ctx, cluster, ca, metricsURL, logsURL); err != nil {
			return nil, nil, err
		}
	}
	condition := &metav1.Condition{Status: metav1.ConditionTrue, Reason: "Connected", Message: strings.Join(lines, ". ")}
	if gone {
		sent, condition.Message = false, "the services cluster is gone. Sending goes on once it is made again"
	}
	if !sent {
		condition.Status, condition.Reason = metav1.ConditionFalse, "NotConnected"
	}
	return sender, condition, nil
}

func (a *Addons) send(s *sharedSender) {
	if s == nil {
		return
	}
	if s.metricsURL != "" && a.Monitoring.Enabled {
		a.Monitoring.sender = s
	}
	if s.logsURL != "" && a.logsOn() {
		a.Logs.Outputs = append(a.Logs.Outputs, LogOutput{Name: sharedOutput, Kind: logOutputLoki, Endpoint: s.logsURL, sender: s})
	}
}

func (r *Reconciler) lastSender(ctx context.Context, cluster *clusterv1.Cluster, wanted SharedServices) (*sharedSender, error) {
	secret := &corev1.Secret{}
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: cluster.Name + senderSecretSuffix}, secret)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading what the cluster sent with: %w", err)
	}
	s := senderOf(cluster, secret)
	if !wanted.Metrics {
		s.metricsURL = ""
	}
	if !wanted.Logs {
		s.logsURL = ""
	}
	return s, nil
}

func senderOf(cluster *clusterv1.Cluster, secret *corev1.Secret) *sharedSender {
	return &sharedSender{
		label: cluster.Namespace + "." + cluster.Name, metricsURL: string(secret.Data[senderMetricsKey]), logsURL: string(secret.Data[senderLogsKey]),
		ca: secret.Data[meshCAKey], cert: secret.Data[corev1.TLSCertKey], key: secret.Data[corev1.TLSPrivateKeyKey],
	}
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

func (r *Reconciler) senderFor(ctx context.Context, cluster *clusterv1.Cluster, ca *meshCA, metricsURL, logsURL string) (*sharedSender, error) {
	cert := meshCert{commonName: cluster.Namespace + "." + cluster.Name, usage: x509.ExtKeyUsageClientAuth, groups: []string{sendersGroup}}
	secret := &corev1.Secret{Namespace: cluster.Namespace, Name: cluster.Name + senderSecretSuffix}
	var keepErr error
	err := applyOwned(ctx, r.Client, cluster, secret, func(s *corev1.Secret) {
		if keepErr = ca.keep(s, &cert, time.Now()); keepErr == nil {
			s.Data[senderMetricsKey], s.Data[senderLogsKey] = []byte(metricsURL), []byte(logsURL)
		}
	})
	if err == nil {
		err = keepErr
	}
	if err != nil {
		return nil, err
	}
	return senderOf(cluster, secret), nil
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
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("the shared services could not be looked up, so the new cluster sends nothing", "reason", err.Error())
		return nil
	}
	if !found {
		return nil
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
