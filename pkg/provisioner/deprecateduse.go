package provisioner

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	BasisRequests = "requests"
	BasisGauge    = "gauge"
)

// DeprecatedUseWindow is how long after its last request an API stays in use. The gauge alone never
// lets go, so one old request would hold an upgrade that is the restart that clears it.
const DeprecatedUseWindow = 7 * 24 * time.Hour

const (
	DeprecatedUseAnnotation = "kubehenge.dev/deprecated-api-use"
	AcknowledgedAnnotation  = "kubehenge.dev/acknowledged-upgrade-findings"
)

type APIUse struct {
	Requests int64     `json:"requests"`
	Seen     time.Time `json:"seen"`
}

type APIHistory map[string]APIUse

func HistoryOf(c *clusterv1.Cluster) APIHistory {
	h := APIHistory{}
	if raw := c.Annotations[DeprecatedUseAnnotation]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &h); err != nil {
			return APIHistory{}
		}
	}
	return h
}

func (h APIHistory) Encode() string {
	raw, _ := json.Marshal(h) //nolint:errchkjson // strings, numbers and times always encode
	return string(raw)
}

func (f *UpgradeFindings) Beyond(running string) {
	from, ok := parseKubeVersion(running)
	if !ok {
		return
	}
	f.RemovedAPIs = slices.DeleteFunc(f.RemovedAPIs, func(a RemovedAPI) bool {
		minor, known := removedMinor(a.RemovedIn)
		return known && minor <= from.Minor
	})
}

func (f *UpgradeFindings) ApplyHistory(earlier APIHistory, now time.Time) {
	f.History = earlier
	if f.Basis != BasisRequests {
		return
	}
	next := APIHistory{}
	kept := make([]RemovedAPI, 0, len(f.RemovedAPIs))
	for _, a := range f.RemovedAPIs {
		use := APIUse{Requests: a.Requests, Seen: earlier[a.API].Seen}
		if prev, known := earlier[a.API]; !known || prev.Requests != a.Requests {
			use.Seen = now
		}
		next[a.API] = use
		a.Seen = use.Seen
		if now.Sub(use.Seen) < DeprecatedUseWindow {
			kept = append(kept, a)
		}
	}
	f.RemovedAPIs, f.History = kept, next
}

func lastRequested(a *RemovedAPI) string {
	if a.Seen.IsZero() {
		return ""
	}
	return ", last requested " + a.Seen.UTC().Format(time.DateOnly)
}

func (w *RiskyWebhook) Key() string { return "webhook " + w.Kind + "/" + w.Name }

func (f *UpgradeFindings) findingKeys() []string {
	keys := make([]string, 0, len(f.RemovedAPIs)+len(f.Webhooks))
	for i := range f.RemovedAPIs {
		keys = append(keys, f.RemovedAPIs[i].API)
	}
	for i := range f.Webhooks {
		keys = append(keys, f.Webhooks[i].Key())
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func minorKey(target string) (string, bool) {
	v, ok := parseKubeVersion(target)
	return fmt.Sprintf("1.%d", v.Minor), ok
}

func acknowledgedOf(c *clusterv1.Cluster) map[string][]string {
	acked := map[string][]string{}
	if raw := c.Annotations[AcknowledgedAnnotation]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &acked); err != nil {
			return map[string][]string{}
		}
	}
	return acked
}

func (f *UpgradeFindings) Unacknowledged(c *clusterv1.Cluster, target string) {
	minor, ok := minorKey(target)
	if !ok {
		return
	}
	accepted := acknowledgedOf(c)[minor]
	if len(accepted) == 0 {
		return
	}
	apis := make([]RemovedAPI, 0, len(f.RemovedAPIs))
	for _, a := range f.RemovedAPIs {
		if !slices.Contains(accepted, a.API) {
			apis = append(apis, a)
		}
	}
	hooks := make([]RiskyWebhook, 0, len(f.Webhooks))
	for i := range f.Webhooks {
		if !slices.Contains(accepted, f.Webhooks[i].Key()) {
			hooks = append(hooks, f.Webhooks[i])
		}
	}
	f.RemovedAPIs, f.Webhooks = apis, hooks
}

func Acknowledgement(c *clusterv1.Cluster, target string, f *UpgradeFindings) (string, error) {
	minor, ok := minorKey(target)
	if !ok {
		return "", fmt.Errorf("%q is no Kubernetes version", target)
	}
	acked := maps.Clone(acknowledgedOf(c))
	acked[minor] = f.findingKeys()
	raw, err := json.Marshal(acked)
	if err != nil {
		return "", fmt.Errorf("encoding what was accepted: %w", err)
	}
	return string(raw), nil
}

func SkippedTarget(message string) string {
	rest, ok := strings.CutPrefix(message, skippedPrefix)
	if !ok {
		return ""
	}
	target, _, _ := strings.Cut(rest, " waits.")
	return target
}

const skippedPrefix = "The automatic upgrade to "
