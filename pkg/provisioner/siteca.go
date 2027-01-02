package provisioner

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/annotations"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	SiteCAsVariable = "siteCAs"
	SiteRollLimit   = concurrentReconciles
)

var siteTimeZone = func() *atomic.Pointer[string] {
	p := &atomic.Pointer[string]{}
	zone := DefaultTimeZone
	p.Store(&zone)
	return p
}()

func siteZone() string { return *siteTimeZone.Load() }

func CheckTimeZone(zone string) error {
	if _, err := time.LoadLocation(zone); err != nil || zone == "Local" || zone == "" {
		return fmt.Errorf("time zone %q is not an IANA time zone", zone)
	}
	return nil
}

func SetDefaultTimeZone(zone string) error {
	if err := CheckTimeZone(zone); err != nil {
		return err
	}
	siteTimeZone.Store(&zone)
	return nil
}

func CheckCertificateBundle(bundle string, now time.Time) error {
	return checkCertificates(bundle, now)
}

func siteCALapse(bundle string, now time.Time) string {
	rest := []byte(bundle)
	for n := 1; ; n++ {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return ""
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		switch {
		case err != nil:
		case now.After(cert.NotAfter):
			return fmt.Sprintf("has certificate %d (%s) expired on %s", n, cert.Subject.CommonName, cert.NotAfter.UTC().Format(time.DateOnly))
		case now.Before(cert.NotBefore):
			return fmt.Sprintf("has certificate %d (%s) valid only from %s", n, cert.Subject.CommonName, cert.NotBefore.UTC().Format(time.DateOnly))
		}
	}
}

const controllerAccount = "kubehenge-controller"

func (d *ClusterDefaulter) holdSiteCAs(ctx context.Context, c *clusterv1.Cluster) error {
	req, err := admission.RequestFromContext(ctx)
	if err == nil && req.UserInfo.Username == "system:serviceaccount:"+d.Hooks.ClassNamespace+":"+controllerAccount {
		return nil
	}
	if err != nil || req.Operation != admissionv1.Update {
		ca := ""
		if d.Hooks.SiteCA != nil && siteCALapse(d.Hooks.SiteCA(), d.Hooks.now()) == "" {
			ca = d.Hooks.SiteCA()
		}
		delete(c.Annotations, SiteRollAnnotation)
		return putSiteCAs(c, ca)
	}
	var old clusterv1.Cluster
	if err = json.Unmarshal(req.OldObject.Raw, &old); err != nil {
		return fmt.Errorf("reading the stored cluster: %w", err)
	}
	keepVariable(&old, c, SiteCAsVariable)
	if note, ok := old.Annotations[SiteRollAnnotation]; ok {
		if c.Annotations == nil {
			c.Annotations = map[string]string{}
		}
		c.Annotations[SiteRollAnnotation] = note
	} else {
		delete(c.Annotations, SiteRollAnnotation)
	}
	return nil
}

func keepVariable(old, c *clusterv1.Cluster, name string) {
	stored, now := slices.IndexFunc(old.Spec.Topology.Variables, isVariable(name)), slices.IndexFunc(c.Spec.Topology.Variables, isVariable(name))
	switch {
	case stored < 0:
		c.Spec.Topology.Variables = slices.DeleteFunc(c.Spec.Topology.Variables, isVariable(name))
	case now < 0:
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, old.Spec.Topology.Variables[stored])
	default:
		c.Spec.Topology.Variables[now] = old.Spec.Topology.Variables[stored]
	}
}

func putSiteCAs(c *clusterv1.Cluster, ca string) error {
	c.Spec.Topology.Variables = slices.DeleteFunc(c.Spec.Topology.Variables, func(v clusterv1.ClusterVariable) bool {
		return v.Name == SiteCAsVariable
	})
	if ca == "" {
		return nil
	}
	raw, err := json.Marshal([]string{ca})
	if err != nil {
		return fmt.Errorf("encoding the site CA: %w", err)
	}
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: SiteCAsVariable, Value: apiextensionsv1.JSON{Raw: raw}})
	return nil
}

func validateUpgradeWindow(old, c *clusterv1.Cluster) field.ErrorList {
	if old != nil && !variableChanged(old, c, upgradesVariable) {
		return nil
	}
	policy, set, err := optionalVariable[UpgradePolicy](c, upgradesVariable)
	if err != nil || !set {
		return nil
	}
	path := field.NewPath("spec", "topology", "variables").Key(upgradesVariable).Child("window")
	if CheckTimeZone(cmp.Or(policy.Window.TimeZone, "UTC")) != nil {
		return field.ErrorList{field.Invalid(path.Child("timeZone"), policy.Window.TimeZone, "not an IANA time zone")}
	}
	if _, _, err = policy.Window.zoneAndStart(); err != nil {
		return field.ErrorList{field.Invalid(path.Child("start"), policy.Window.Start, err.Error())}
	}
	return nil
}

func appliedSiteCA(c *clusterv1.Cluster) string {
	applied, _, err := optionalVariable[[]string](c, SiteCAsVariable)
	if err != nil {
		return ""
	}
	return strings.Join(applied, "\n")
}

func InheritsSiteCA(c *clusterv1.Cluster) bool {
	own, _, err := optionalVariable[[]string](c, trustedCAsVariable)
	return err == nil && len(own) == 0
}

func clusterBuilt(c *clusterv1.Cluster) bool {
	return meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition)
}

type SiteRollCluster struct {
	Key      client.ObjectKey
	Inherits bool
	Applied  string
	Rolling  bool
	Settling bool
	Paused   bool
	Built    bool
	Policy   *UpgradePolicy
	NotGiven string
}

func SiteRollClusters(clusters []clusterv1.Cluster, classNamespace string, settling map[client.ObjectKey]bool) []SiteRollCluster {
	out := make([]SiteRollCluster, 0, len(clusters))
	for i := range clusters {
		c := &clusters[i]
		if !Owns(c, classNamespace) || !c.DeletionTimestamp.IsZero() {
			continue
		}
		policy, set, err := optionalVariable[UpgradePolicy](c, upgradesVariable)
		key := client.ObjectKeyFromObject(c)
		sc := SiteRollCluster{
			Key:      key,
			Inherits: InheritsSiteCA(c),
			Applied:  appliedSiteCA(c),
			Rolling:  meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterRollingOutCondition),
			Built:    clusterBuilt(c),
			Settling: settling[key],
			Paused:   annotations.IsPaused(c, c),
		}
		if cond := meta.FindStatusCondition(c.Status.Conditions, SiteRollCondition); cond != nil && cond.Reason == SiteCANotGivenReason {
			sc.NotGiven = cond.Message
		}
		if err == nil && set && (policy.Mode == upgradePatch || policy.Mode == upgradeMinor || policy.RefreshesNodeImages()) {
			sc.Policy = &policy
		}
		out = append(out, sc)
	}
	return out
}

type WindowWait struct {
	Key   client.ObjectKey
	Opens time.Time
}

type SiteRollPlan struct {
	Now      []client.ObjectKey
	Windows  []WindowWait
	Waiting  []client.ObjectKey
	Skipped  map[client.ObjectKey]error
	Rolling  int
	Inherits int
}

func (c *SiteRollCluster) windowOpens(now time.Time) (time.Time, bool, error) {
	if c.Policy == nil {
		return time.Time{}, false, nil
	}
	open, err := c.Policy.Window.Open(now)
	if err != nil || open {
		return time.Time{}, false, wrapCluster(c.Key, err)
	}
	opens, err := c.Policy.Window.Next(now)
	return opens, err == nil, wrapCluster(c.Key, err)
}

func wrapCluster(key client.ObjectKey, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("cluster %s: %w", key, err)
}

func PlanSiteRoll(want string, clusters []SiteRollCluster, limit int, now time.Time) SiteRollPlan {
	plan := SiteRollPlan{Skipped: map[client.ObjectKey]error{}}
	free := limit
	for _, c := range clusters {
		if !c.Paused && (c.Rolling || (c.Settling && c.Built)) {
			free--
			plan.Rolling++
		}
	}
	ordered := slices.Clone(clusters)
	slices.SortFunc(ordered, func(a, b SiteRollCluster) int {
		if failedA, failedB := a.NotGiven != "", b.NotGiven != ""; failedA != failedB {
			if failedA {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Key.String(), b.Key.String())
	})
	for _, c := range ordered {
		if !c.Inherits || !c.Built {
			continue
		}
		plan.Inherits++
		if c.Applied == want || plan.holdBack(&c, now) {
			continue
		}
		if free <= 0 {
			plan.Waiting = append(plan.Waiting, c.Key)
			continue
		}
		free--
		plan.Now = append(plan.Now, c.Key)
	}
	return plan
}

func (plan *SiteRollPlan) holdBack(c *SiteRollCluster, now time.Time) bool {
	if c.Paused {
		plan.Waiting = append(plan.Waiting, c.Key)
		return true
	}
	opens, closed, err := c.windowOpens(now)
	switch {
	case err != nil:
		plan.Skipped[c.Key] = err
	case closed:
		plan.Windows = append(plan.Windows, WindowWait{Key: c.Key, Opens: opens})
	default:
		return false
	}
	return true
}

func (r *Reconciler) reportSiteSettings(ctx context.Context, cluster *clusterv1.Cluster) error {
	for _, issue := range []struct{ condType, reason, problem string }{
		{SiteTimeZoneCondition, SiteTimeZoneInvalidReason, r.SiteTimeZoneProblem},
		{SiteCACondition, SiteCAInvalidReason, r.SiteCAProblem},
		{ReleaseMirrorCondition, ReleaseMirrorAuthorityInvalidReason, r.ReleaseMirrorProblem},
	} {
		var err error
		if issue.problem != "" {
			err = r.reportSiteIssue(ctx, cluster, issue.condType, issue.reason, issue.problem)
		} else {
			err = r.clearSiteIssue(ctx, cluster, issue.condType)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Reconciler) giveSiteCANow(ctx context.Context, cluster *clusterv1.Cluster) error {
	if err := r.giveSiteCA(ctx, client.ObjectKeyFromObject(cluster), r.SiteCA); err != nil {
		return errors.Join(err, r.reportSiteIssue(ctx, cluster, SiteRollCondition, SiteCANotGivenReason, err.Error()))
	}
	return r.clearSiteRollBlocked(ctx, cluster)
}

func (r *Reconciler) clearSiteRollWaiting(ctx context.Context, cluster *clusterv1.Cluster) error {
	if cond := meta.FindStatusCondition(cluster.Status.Conditions, SiteRollCondition); cond != nil && cond.Reason == SiteCANotGivenReason {
		return nil
	}
	return r.clearSiteRollBlocked(ctx, cluster)
}

func (r *Reconciler) rollSiteCA(ctx context.Context, cluster *clusterv1.Cluster) (time.Duration, error) {
	key := client.ObjectKeyFromObject(cluster)
	lapse := siteCALapse(r.SiteCA, r.now())
	if lapse != "" && r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "SiteCAInvalid", "RollSiteCA", "the site CA %s", lapse)
	}
	if err := r.reportSiteSettings(ctx, cluster); err != nil {
		return 0, err
	}
	if appliedSiteCA(cluster) == r.SiteCA || lapse != "" || r.SiteCAProblem != "" {
		if err := r.settleSiteRoll(ctx, key); err != nil {
			return 0, err
		}
		one := []clusterv1.Cluster{*cluster}
		now := r.now()
		if len(SiteRollSlow(one, SiteRollSettling(ctx, r.Client, one, now), now)) > 0 {
			return 0, r.reportSiteRollSlow(ctx, cluster)
		}
		return 0, r.clearSiteRollBlocked(ctx, cluster)
	}
	if !InheritsSiteCA(cluster) {
		return 0, r.setSiteCA(ctx, key, r.SiteCA)
	}
	if !clusterBuilt(cluster) {
		return 0, r.setSiteCA(ctx, key, r.SiteCA)
	}
	now := r.now()
	plan, err := r.planSiteRoll(ctx, now)
	if err != nil {
		return 0, err
	}
	if why, skipped := plan.Skipped[key]; skipped {
		return 0, r.reportSiteRollBlocked(ctx, cluster, why)
	}
	if slices.Contains(plan.Now, key) {
		return 0, r.giveSiteCANow(ctx, cluster)
	}
	if err := r.clearSiteRollWaiting(ctx, cluster); err != nil {
		return 0, err
	}
	for _, w := range plan.Windows {
		if w.Key == key {
			return max(w.Opens.Sub(now), 0) + time.Second, nil
		}
	}
	return waitInterval, nil
}

func (r *Reconciler) planSiteRoll(ctx context.Context, now time.Time) (SiteRollPlan, error) {
	var all clusterv1.ClusterList
	if err := r.Client.List(ctx, &all); err != nil {
		return SiteRollPlan{}, fmt.Errorf("listing clusters for the site CA: %w", err)
	}
	clusters := SiteRollClusters(all.Items, r.ClassNamespace, SiteRollSettling(ctx, r.Client, all.Items, now))
	return PlanSiteRoll(r.SiteCA, clusters, SiteRollLimit, now), nil
}

func (r *Reconciler) setSiteCA(ctx context.Context, key client.ObjectKey, ca string) error {
	return r.writeSiteCA(ctx, key, ca, nil)
}

func (r *Reconciler) giveSiteCA(ctx context.Context, key client.ObjectKey, ca string) error {
	return r.writeSiteCA(ctx, key, ca, r.noteSiteRoll)
}

func (r *Reconciler) noteSiteRoll(ctx context.Context, c *clusterv1.Cluster) error {
	note, err := r.siteRollNote(ctx, c)
	if err != nil {
		return err
	}
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[SiteRollAnnotation] = note
	return nil
}

func (r *Reconciler) writeSiteCA(ctx context.Context, key client.ObjectKey, ca string, annotate func(context.Context, *clusterv1.Cluster) error) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var live clusterv1.Cluster
		if err := r.Reader.Get(ctx, key, &live); err != nil {
			return client.IgnoreNotFound(err)
		}
		if appliedSiteCA(&live) == ca {
			return nil
		}
		if err := putSiteCAs(&live, ca); err != nil {
			return err
		}
		if annotate != nil {
			if err := annotate(ctx, &live); err != nil {
				return err
			}
		}
		return r.Client.Update(ctx, &live)
	})
	if err != nil {
		return fmt.Errorf("writing the site CA of %s: %w", key, err)
	}
	return nil
}
