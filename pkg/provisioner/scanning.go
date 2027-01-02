package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const VulnerabilitiesCondition = "Vulnerabilities"

const (
	scanningAddon     = "scanning"
	scanningRelease   = "trivy-operator"
	scanningNamespace = "trivy-system"
	scanningPriority  = "kubehenge-scanning"
	scanningTrust     = "kubehenge-trust"
	scanningSecret    = "trivy-operator-trivy-config"
	scanningTrustFile = "/etc/ssl/certs/kubehenge.pem"
	scanningTokenKey  = "trivy.serverToken"
	scanningService   = "trivy-service:4954"

	// The one named exception to pinning by digest: the list is new every day.
	vulnerabilityDB = "ghcr.io/aquasecurity/trivy-db"
	javaDB          = "ghcr.io/aquasecurity/trivy-java-db"

	// Pods of this priority never evict others, and are the first to go when a node is short.
	scanningPriorityValue = -10

	listOldAfter      = 72 * time.Hour
	reportPage        = 200
	namespacesInLine  = 3
	dockerHub         = "docker.io"
	dockerHubAsPulled = "index.docker.io"
)

var trivyCRDs = []string{
	"clustercompliancereports", "clusterconfigauditreports", "clusterinfraassessmentreports", "clusterrbacassessmentreports",
	"clustersbomreports", "clustervulnerabilityreports", "configauditreports", "exposedsecretreports", "infraassessmentreports",
	"rbacassessmentreports", "sbomreports", "vulnerabilityreports",
}

type Scanning struct {
	Enabled bool `json:"enabled"`
}

// scanSettings is what a cluster scans with. An empty server means one of its own.
type scanSettings struct {
	server    string
	token     []byte
	trust     string
	mirrors   []RegistryMirror
	dashboard bool
}

// connectScanning says what the cluster's scanner uses: the services cluster's server while one is offered.
func (r *Reconciler) connectScanning(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) error {
	host, hosts, err := ServicesOf(cluster)
	if err != nil {
		return err
	}
	s := &addons.scanner
	s.dashboard = addons.Scanning.Enabled || hosts && host.Scanning
	if !addons.Scanning.Enabled {
		return nil
	}
	own, _, err := optionalVariable[[]RegistryMirror](cluster, registryMirrorsVariable)
	if err != nil {
		return err
	}
	record, found, err := ReadServices(ctx, liveOr(r.Reader, r.Client), r.ClassNamespace)
	if err != nil {
		return err
	}
	served, err := ServiceMirrorsFor(cluster, &record)
	if err != nil {
		return err
	}
	s.mirrors = slices.Concat(own, served)
	if s.trust, err = registryTrust(cluster, s.mirrors); err != nil {
		return err
	}
	if !found || record.Scanning == "" {
		return nil
	}
	return r.useSharedScanner(ctx, &record, addons)
}

func (r *Reconciler) useSharedScanner(ctx context.Context, record *ServicesRecord, addons *Addons) error {
	err := r.Client.Get(ctx, record.Cluster, &clusterv1.Cluster{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the services cluster: %w", err)
	}
	kept := &corev1.Secret{}
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: r.ClassNamespace, Name: ServicesName}, kept); err != nil {
		return client.IgnoreNotFound(err)
	}
	s := &addons.scanner
	s.server, s.token = "https://"+record.at(ScanningPort), kept.Data[servicesScanTokenKey]
	s.trust = strings.TrimSpace(s.trust + "\n" + record.CA)
	if addons.viaProxy.on() {
		addons.viaProxy.noProxy = unique(append(slices.Clone(addons.viaProxy.noProxy), record.Address, cmp.Or(record.Hostname, record.Address)))
	}
	return nil
}

// mirrorServing is where a mirror serves a registry's repositories, and whether it does so without TLS.
func mirrorServing(mirrors []RegistryMirror, registry string) (prefix string, plain, found bool) {
	for _, name := range []string{registry, "*"} {
		i := slices.IndexFunc(mirrors, func(m RegistryMirror) bool { return m.Registry == name && len(m.Endpoints) > 0 })
		if i < 0 {
			continue
		}
		u, err := url.Parse(mirrors[i].Endpoints[0])
		if err != nil {
			continue
		}
		path := strings.Trim(strings.TrimPrefix(u.Path, mirrorAPIPath), "/")
		return strings.TrimSuffix(u.Host+"/"+path, "/"), u.Scheme == "http", true
	}
	return "", false, false
}

func imageValues(i Image) map[string]any {
	return map[string]any{"registry": i.Registry, "repository": i.Repository, "tag": i.Tag + "@sha256:" + i.Digest}
}

func scanningChart(charts *Charts, addons *Addons) chartProxy {
	return chartProxy{scanningAddon, scanningRelease, scanningNamespace, charts.TrivyOperator, scanningValues(charts, addons)}
}

func scanningValues(charts *Charts, addons *Addons) map[string]any {
	s := &addons.scanner
	trust := map[string]any{"name": scanningTrust, "mountPath": scanningTrustFile, "subPath": "ca.pem", "readOnly": true}
	volume := map[string]any{"name": scanningTrust, "configMap": map[string]any{"name": scanningTrust}}
	trivy := map[string]any{
		"image":             imageValues(charts.TrivyImage),
		"existingSecret":    true,
		"severity":          "CRITICAL,HIGH",
		"ignoreUnfixed":     true,
		"priorityClassName": scanningPriority,
		"resources": map[string]any{
			"requests": map[string]any{"cpu": "100m", "memory": "256Mi"},
			"limits":   map[string]any{"cpu": "500m", "memory": "512Mi"},
		},
		"server": map[string]any{
			"extraServerVolumes": map[string]any{"volumes": []any{volume}, "volumeMounts": []any{trust}},
			"resources": map[string]any{
				"requests": map[string]any{"cpu": "100m", "memory": "256Mi"},
				"limits":   map[string]any{"memory": "1Gi"},
			},
		},
	}
	scanningSources(trivy, s.mirrors)
	if s.server != "" {
		trivy["mode"], trivy["serverURL"] = "ClientServer", s.server
	}
	if p := addons.viaProxy; p.on() && p.auth == nil {
		trivy["httpProxy"], trivy["httpsProxy"], trivy["noProxy"] = p.url, p.https(), p.exceptions()
	}
	return map[string]any{
		"resources":         reserved(cpu10m, "128Mi"),
		"image":             imageValues(charts.TrivyOperatorImage),
		"priorityClassName": scanningPriority,
		"serviceMonitor":    map[string]any{"enabled": addons.Monitoring.Enabled},
		"operator": map[string]any{
			"builtInTrivyServer":            s.server == "",
			"scanJobsConcurrentLimit":       1,
			"sbomGenerationEnabled":         false,
			"configAuditScannerEnabled":     false,
			"rbacAssessmentScannerEnabled":  false,
			"infraAssessmentScannerEnabled": false,
			"clusterComplianceEnabled":      false,
			"exposedSecretScannerEnabled":   false,
		},
		"trivyOperator": map[string]any{
			"scanJobPodPriorityClassName": scanningPriority,
			"scanJobCustomVolumes":        []any{volume},
			"scanJobCustomVolumesMount":   []any{trust},
		},
		"trivy": trivy,
	}
}

// scanningSources points the list and the image pulls at the cluster's mirrors: the scanner pulls for itself,
// past the nodes' settings.
func scanningSources(trivy map[string]any, mirrors []RegistryMirror) {
	for key, repository := range map[string]string{"db": vulnerabilityDB, "javaDb": javaDB} {
		registry, path, _ := strings.Cut(repository, "/")
		if prefix, plain, ok := mirrorServing(mirrors, registry); ok {
			registry, path, _ = strings.Cut(prefix+"/"+path, "/")
			if plain {
				trivy["dbRepositoryInsecure"] = "true"
			}
		}
		trivy[key+"Registry"], trivy[key+"Repository"] = registry, path
	}
	pulls, plainHosts := map[string]any{}, map[string]any{}
	for host := range registryUpstreams {
		prefix, plain, ok := mirrorServing(mirrors, host)
		if !ok {
			continue
		}
		name := host
		if host == dockerHub {
			name = dockerHubAsPulled
		}
		pulls[name] = prefix
		if plain {
			plainHosts[strings.ReplaceAll(name, ".", "-")], _, _ = strings.Cut(prefix, "/")
		}
	}
	trivy["registry"] = map[string]any{"mirror": pulls}
	trivy["nonSslRegistries"] = plainHosts
}

// reconcileScanning writes what the chart expects in the cluster, and says on the Cluster what was found.
func (r *Reconciler) reconcileScanning(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) error {
	if !addons.Scanning.Enabled {
		return nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return err
	}
	cond, err := r.scan(ctx, workload, addons)
	if err != nil {
		r.Remotes.forget(cluster)
		ctrl.LoggerFrom(ctx).Info("the cluster's scanner could not be read", "reason", err.Error())
		if meta.FindStatusCondition(cluster.Status.Conditions, VulnerabilitiesCondition) != nil {
			return nil
		}
		cond = &metav1.Condition{Status: metav1.ConditionUnknown, Reason: "WaitingForScanner", Message: "waiting for the scanner"}
	}
	_, err = markCluster(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(cluster), VulnerabilitiesCondition, cond)
	if err != nil {
		return fmt.Errorf("marking the vulnerabilities: %w", err)
	}
	return nil
}

func (r *Reconciler) scan(ctx context.Context, workload remote, addons *Addons) (*metav1.Condition, error) {
	if err := prepareScanning(ctx, workload.client, addons); err != nil {
		return nil, err
	}
	reports, err := vulnerabilityReports(ctx, workload.client)
	if err != nil {
		return nil, err
	}
	updated, err := r.listDate(ctx, workload, addons.scanner.server != "")
	if err != nil {
		ctrl.LoggerFrom(ctx).V(1).Info("the scanner does not answer", "reason", err.Error())
	}
	return vulnerabilityCondition(reports, updated, addons.scanner.server != "", r.now()), nil
}

func prepareScanning(ctx context.Context, workload client.Client, addons *Addons) error {
	ns := &corev1.Namespace{Name: scanningNamespace}
	if err := workload.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the %s namespace: %w", scanningNamespace, err)
	}
	never := corev1.PreemptNever
	priority := &schedulingv1.PriorityClass{
		Name: scanningPriority, Value: scanningPriorityValue, PreemptionPolicy: &never,
		Description: "Vulnerability scanning, which makes no other pod leave.",
	}
	if err := workload.Create(ctx, priority); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the scanner's priority class: %w", err)
	}
	trust := &corev1.ConfigMap{Namespace: scanningNamespace, Name: scanningTrust}
	if _, err := controllerutil.CreateOrUpdate(ctx, workload, trust, func() error {
		trust.Data = map[string]string{"ca.pem": addons.scanner.trust}
		return nil
	}); err != nil {
		return fmt.Errorf("writing the scanner's certificates: %w", err)
	}
	secret := &corev1.Secret{Namespace: scanningNamespace, Name: scanningSecret}
	if _, err := controllerutil.CreateOrUpdate(ctx, workload, secret, func() error {
		secret.Data = registryEnv(addons.viaProxy, "")
		if addons.scanner.server != "" {
			secret.Data[scanningTokenKey] = addons.scanner.token
		}
		return nil
	}); err != nil {
		return fmt.Errorf("writing the scanner's settings: %w", err)
	}
	return nil
}

type scanFinding struct {
	namespace      string
	critical, high int64
}

func vulnerabilityReports(ctx context.Context, workload client.Client) ([]scanFinding, error) {
	var out []scanFinding
	next := ""
	for {
		list := &unstructured.UnstructuredList{}
		list.SetAPIVersion("aquasecurity.github.io/v1alpha1")
		list.SetKind("VulnerabilityReportList")
		if err := workload.List(ctx, list, client.Limit(reportPage), client.Continue(next)); err != nil {
			return nil, fmt.Errorf("listing the vulnerability reports: %w", err)
		}
		for i := range list.Items {
			critical, _, _ := unstructured.NestedInt64(list.Items[i].Object, "report", "summary", "criticalCount")
			high, _, _ := unstructured.NestedInt64(list.Items[i].Object, "report", "summary", "highCount")
			out = append(out, scanFinding{namespace: list.Items[i].GetNamespace(), critical: critical, high: high})
		}
		if next = list.GetContinue(); next == "" {
			return out, nil
		}
	}
}

// listDate asks the scanner's server, through the API server, when its vulnerability list was made.
func (r *Reconciler) listDate(ctx context.Context, workload remote, shared bool) (time.Time, error) {
	namespace, service := scanningNamespace, scanningService
	if shared {
		record, found, err := ReadServices(ctx, liveOr(r.Reader, r.Client), r.ClassNamespace)
		if err != nil || !found {
			return time.Time{}, err
		}
		holder := &clusterv1.Cluster{}
		if err := r.Client.Get(ctx, record.Cluster, holder); err != nil {
			return time.Time{}, fmt.Errorf("reading the services cluster: %w", err)
		}
		if workload, found, err = r.Remotes.get(ctx, holder); err != nil || !found {
			return time.Time{}, err
		}
		namespace, service = registryNamespace, scannerProxyService
	}
	if workload.config == nil {
		return time.Time{}, nil
	}
	return scannerListDate(ctx, workload.config, namespace, service)
}

func scannerListDate(ctx context.Context, config *rest.Config, namespace, service string) (time.Time, error) {
	cs, err := kubernetes.NewForConfig(config)
	if err != nil {
		return time.Time{}, fmt.Errorf("a client for the scanner: %w", err)
	}
	body, err := cs.CoreV1().RESTClient().Get().Namespace(namespace).Resource("services").Name(service).
		SubResource("proxy").Suffix("version").DoRaw(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("asking the scanner for its list: %w", err)
	}
	return listDateOf(body)
}

func listDateOf(body []byte) (time.Time, error) {
	var version struct {
		VulnerabilityDB *struct{ UpdatedAt time.Time }
	}
	if err := json.Unmarshal(body, &version); err != nil {
		return time.Time{}, fmt.Errorf("reading the scanner's answer: %w", err)
	}
	if version.VulnerabilityDB == nil {
		return time.Time{}, errors.New("the scanner has no vulnerability list yet")
	}
	return version.VulnerabilityDB.UpdatedAt, nil
}

// vulnerabilityCondition is the short line the cluster's page shows. A zero updated means no server answered.
func vulnerabilityCondition(reports []scanFinding, updated time.Time, shared bool, now time.Time) *metav1.Condition {
	from := "the scanner"
	if shared {
		from = "the shared scanner on the services cluster"
	}
	if len(reports) == 0 {
		message := "waiting for the first results"
		if updated.IsZero() {
			message = "waiting for the vulnerability list from " + from
		}
		return &metav1.Condition{Status: metav1.ConditionUnknown, Reason: "WaitingForResults", Message: message}
	}
	cond := &metav1.Condition{Status: metav1.ConditionTrue, Reason: "Scanned", Message: findingsLine(reports)}
	switch {
	case updated.IsZero():
		cond.Reason, cond.Message = "ScannerAway", cond.Message+". Waiting for "+from+", so these are from earlier scans"
	case now.Sub(updated) > listOldAfter:
		cond.Reason, cond.Message = "ListOld", cond.Message+". The vulnerability list is old, from "+updated.UTC().Format(time.DateOnly)
	}
	return cond
}

func findingsLine(reports []scanFinding) string {
	var total scanFinding
	byNamespace := map[string]*scanFinding{}
	for _, f := range reports {
		if f.critical+f.high == 0 {
			continue
		}
		total.critical, total.high = total.critical+f.critical, total.high+f.high
		sum, ok := byNamespace[f.namespace]
		if !ok {
			sum = &scanFinding{namespace: f.namespace}
			byNamespace[f.namespace] = sum
		}
		sum.critical, sum.high = sum.critical+f.critical, sum.high+f.high
	}
	if len(byNamespace) == 0 {
		return "no critical or high vulnerability with a fix"
	}
	worst := make([]*scanFinding, 0, len(byNamespace))
	for _, f := range byNamespace {
		worst = append(worst, f)
	}
	slices.SortFunc(worst, func(a, b *scanFinding) int {
		return cmp.Or(cmp.Compare(b.critical, a.critical), cmp.Compare(b.high, a.high), cmp.Compare(a.namespace, b.namespace))
	})
	var places []string
	for _, f := range worst[:min(len(worst), namespacesInLine)] {
		places = append(places, fmt.Sprintf("%s (%d critical, %d high)", f.namespace, f.critical, f.high))
	}
	if more := len(worst) - len(places); more > 0 {
		places = append(places, fmt.Sprintf("%d more namespaces", more))
	}
	return fmt.Sprintf("%d critical and %d high with a fix, in %s", total.critical, total.high, strings.Join(places, ", "))
}

// removeScanning takes the scanner's reports and volume along, once its chart is gone. A cluster without
// the condition never had this add-on, so a scanner of its owner's stays.
func (r *Reconciler) removeScanning(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	if meta.FindStatusCondition(cluster.Status.Conditions, VulnerabilitiesCondition) == nil {
		return false, nil
	}
	name := cluster.Name + "-" + scanningAddon
	if err := r.removeProxies(ctx, cluster, name); err != nil {
		return false, err
	}
	installed, err := r.anyProxy(ctx, cluster, name)
	if err != nil || installed {
		return installed, err
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return !found, err
	}
	objects := []client.Object{
		&corev1.Namespace{Name: scanningNamespace},
		&schedulingv1.PriorityClass{Name: scanningPriority},
	}
	for _, plural := range trivyCRDs {
		crd := &unstructured.Unstructured{}
		crd.SetAPIVersion("apiextensions.k8s.io/v1")
		crd.SetKind("CustomResourceDefinition")
		crd.SetName(plural + ".aquasecurity.github.io")
		objects = append(objects, crd)
	}
	for _, o := range objects {
		if err := workload.client.Delete(ctx, o); client.IgnoreNotFound(err) != nil {
			return false, fmt.Errorf("removing the scanner's %s: %w", o.GetName(), err)
		}
	}
	_, err = markCluster(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(cluster), VulnerabilitiesCondition, nil)
	return false, err
}
