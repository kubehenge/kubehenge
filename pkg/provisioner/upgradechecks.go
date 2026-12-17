package provisioner

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type RemovedAPI struct {
	API       string    `json:"api"`
	RemovedIn string    `json:"removedIn"`
	Requests  int64     `json:"requests"`
	Seen      time.Time `json:"seen,omitzero"`
}

type RiskyWebhook struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Service string `json:"service"`
	Why     string `json:"why"`
}

type UpgradeFindings struct {
	RemovedAPIs []RemovedAPI   `json:"removedAPIs"`
	Webhooks    []RiskyWebhook `json:"webhooks"`
	Unchecked   []string       `json:"unchecked"`
	Basis       string         `json:"basis"`
	History     APIHistory     `json:"-"`
}

func (f *UpgradeFindings) Clean() bool {
	return len(f.RemovedAPIs) == 0 && len(f.Webhooks) == 0 && len(f.Unchecked) == 0
}

func (f *UpgradeFindings) Blocks() bool { return !f.Clean() }

func (f *UpgradeFindings) Lines() []string {
	var out []string
	if len(f.RemovedAPIs) > 0 {
		apis := make([]string, len(f.RemovedAPIs))
		for i, a := range f.RemovedAPIs {
			apis[i] = fmt.Sprintf("%s (removed in %s%s)", a.API, a.RemovedIn, lastRequested(&a))
		}
		line := "Removed APIs still in use: " + strings.Join(apis, ", ") + "."
		if f.Basis == BasisGauge {
			line += " The API server keeps no request counts, so these are every API requested since it started."
		}
		out = append(out, line)
	}
	for _, w := range f.Webhooks {
		out = append(out, fmt.Sprintf("The %s webhook %s fails closed and its Service %s %s.", w.Kind, w.Name, w.Service, w.Why))
	}
	for _, u := range f.Unchecked {
		out = append(out, "Not checked: "+u)
	}
	return out
}

const minReadyEndpoints = 2

const maxMetricsBytes = 256 << 20

const metricsLineMax = 1 << 20

const (
	deprecatedAPIsMetric = "apiserver_requested_deprecated_apis{"
	requestsMetric       = "apiserver_request_total{"
)

var metricLabel = regexp.MustCompile(`(\w+)="((?:[^"\\]|\\.)*)"`)

var ownWebhookNamespaces = []string{
	kyvernoAddon, certManagerAddon, istioNamespace, rancherNamespace, metalLBNamespace, argoCDNamespace,
	fluxNamespace, headlampAddon, monitoringAddon, VeleroNamespace, logsNamespace,
}

type MetricsSource func(ctx context.Context) (io.ReadCloser, error)

func CheckUpgrade(ctx context.Context, kube kubernetes.Interface, metrics MetricsSource, target string) UpgradeFindings {
	f := UpgradeFindings{RemovedAPIs: []RemovedAPI{}, Webhooks: []RiskyWebhook{}, Unchecked: []string{}}
	to, ok := parseKubeVersion(target)
	if !ok {
		f.Unchecked = append(f.Unchecked, fmt.Sprintf("%q is no Kubernetes version", target))
		return f
	}
	apis, counted, err := readRemovedAPIs(ctx, metrics, to.Minor)
	if err != nil {
		f.Unchecked = append(f.Unchecked, "the deprecated APIs in use ("+err.Error()+")")
	}
	f.RemovedAPIs = append(f.RemovedAPIs, apis...)
	f.Basis = BasisGauge
	if counted {
		f.Basis = BasisRequests
	}
	webhooks, err := readRiskyWebhooks(ctx, kube)
	if err != nil {
		f.Unchecked = append(f.Unchecked, "the admission webhooks ("+err.Error()+")")
	}
	f.Webhooks = append(f.Webhooks, webhooks...)
	return f
}

func readRemovedAPIs(ctx context.Context, metrics MetricsSource, targetMinor int) ([]RemovedAPI, bool, error) {
	if metrics == nil {
		return nil, false, errors.New("no way to read the API server's metrics")
	}
	body, err := metrics(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("reading /metrics: %w", err)
	}
	defer func() { _ = body.Close() }()
	return parseDeprecatedUse(io.LimitReader(body, maxMetricsBytes), targetMinor)
}

func ParseRemovedAPIs(r io.Reader, targetMinor int) ([]RemovedAPI, error) {
	apis, _, err := parseDeprecatedUse(r, targetMinor)
	return apis, err
}

func parseDeprecatedUse(r io.Reader, targetMinor int) ([]RemovedAPI, bool, error) {
	var out []RemovedAPI
	requests := map[string]int64{}
	counted := false
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), metricsLineMax)
	for scanner.Scan() {
		text := scanner.Text()
		if rest, ok := strings.CutPrefix(text, requestsMetric); ok {
			counted = true
			if set, value, ok := metricLine(rest); ok {
				n, _ := strconv.ParseFloat(strings.TrimSpace(value), 64)
				requests[apiName(set)] += int64(n)
			}
			continue
		}
		if api, ok := gaugedAPI(text, targetMinor); ok && !slices.ContainsFunc(out, func(o RemovedAPI) bool { return o.API == api.API && o.RemovedIn == api.RemovedIn }) {
			out = append(out, api)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, false, fmt.Errorf("reading the metrics: %w", err)
	}
	if counted {
		for i := range out {
			out[i].Requests = requests[out[i].API]
		}
	}
	slices.SortFunc(out, func(a, b RemovedAPI) int {
		ma, _ := removedMinor(a.RemovedIn)
		mb, _ := removedMinor(b.RemovedIn)
		if ma != mb {
			return ma - mb
		}
		return strings.Compare(a.API, b.API)
	})
	return out, counted, nil
}

func gaugedAPI(text string, targetMinor int) (RemovedAPI, bool) {
	line, ok := strings.CutPrefix(text, deprecatedAPIsMetric)
	if !ok {
		return RemovedAPI{}, false
	}
	set, value, ok := metricLine(line)
	if !ok || strings.TrimSpace(value) != "1" {
		return RemovedAPI{}, false
	}
	minor, ok := removedMinor(set["removed_release"])
	if !ok || minor > targetMinor {
		return RemovedAPI{}, false
	}
	return RemovedAPI{API: apiName(set), RemovedIn: set["removed_release"], Requests: -1}, true
}

func metricLine(rest string) (map[string]string, string, bool) {
	labels, value, ok := strings.Cut(rest, "}")
	if !ok {
		return nil, "", false
	}
	set := map[string]string{}
	for _, m := range metricLabel.FindAllStringSubmatch(labels, -1) {
		set[m[1]] = m[2]
	}
	return set, value, true
}

func removedMinor(release string) (int, bool) {
	rest, ok := strings.CutPrefix(release, "1.")
	if !ok {
		return 0, false
	}
	minor, err := strconv.Atoi(rest)
	return minor, err == nil
}

func apiName(labels map[string]string) string {
	version := labels["version"]
	if g := labels["group"]; g != "" {
		version = g + "/" + version
	}
	name := version + " " + labels["resource"]
	if sub := labels["subresource"]; sub != "" {
		name += "/" + sub
	}
	return name
}

type webhookRef struct {
	kind, config string
	service      *admissionregistrationv1.ServiceReference
	failClosed   bool
}

func readRiskyWebhooks(ctx context.Context, kube kubernetes.Interface) ([]RiskyWebhook, error) {
	var refs []webhookRef
	validating, err := kube.AdmissionregistrationV1().ValidatingWebhookConfigurations().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing validating webhooks: %w", err)
	}
	for i := range validating.Items {
		for j := range validating.Items[i].Webhooks {
			w := &validating.Items[i].Webhooks[j]
			refs = append(refs, webhookRef{"validating", validating.Items[i].Name, w.ClientConfig.Service, closed(w.FailurePolicy)})
		}
	}
	mutating, err := kube.AdmissionregistrationV1().MutatingWebhookConfigurations().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing mutating webhooks: %w", err)
	}
	for i := range mutating.Items {
		for j := range mutating.Items[i].Webhooks {
			w := &mutating.Items[i].Webhooks[j]
			refs = append(refs, webhookRef{"mutating", mutating.Items[i].Name, w.ClientConfig.Service, closed(w.FailurePolicy)})
		}
	}
	var out []RiskyWebhook
	var errs []error
	for _, ref := range refs {
		if !ref.failClosed || ref.service == nil || slices.Contains(ownWebhookNamespaces, ref.service.Namespace) {
			continue
		}
		why, err := thinBackend(ctx, kube, ref.service)
		errs = append(errs, err)
		risky := RiskyWebhook{Kind: ref.kind, Name: ref.config, Service: ref.service.Namespace + "/" + ref.service.Name, Why: why}
		if why != "" && !slices.Contains(out, risky) {
			out = append(out, risky)
		}
	}
	return out, errors.Join(errs...)
}

func closed(p *admissionregistrationv1.FailurePolicyType) bool {
	return p == nil || *p == admissionregistrationv1.Fail
}

func thinBackend(ctx context.Context, kube kubernetes.Interface, svc *admissionregistrationv1.ServiceReference) (string, error) {
	parts, err := kube.DiscoveryV1().EndpointSlices(svc.Namespace).List(ctx, metav1.ListOptions{LabelSelector: discoveryv1.LabelServiceName + "=" + svc.Name})
	if err != nil {
		return "", fmt.Errorf("listing the endpoints of %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	ready := 0
	nodes := map[string]bool{}
	for i := range parts.Items {
		for _, e := range parts.Items[i].Endpoints {
			if e.Conditions.Ready != nil && !*e.Conditions.Ready {
				continue
			}
			ready++
			if e.NodeName != nil {
				nodes[*e.NodeName] = true
			}
		}
	}
	switch {
	case ready < minReadyEndpoints:
		return fmt.Sprintf("has %d ready %s", ready, plural(ready, "endpoint", "endpoints")), nil
	case len(nodes) == 1:
		return fmt.Sprintf("has all %d endpoints on one node", ready), nil
	}
	return "", nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
