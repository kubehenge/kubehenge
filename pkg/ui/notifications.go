package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	// notifyEvery is how often the appliance looks for what to tell.
	notifyEvery = time.Minute
	// notifyHold is how long a problem stands before it is told, so that what a cluster passes
	// through (a node joining, a controller rolling, a pod restarting once) is not.
	notifyHold = 5 * time.Minute
	// notifyRunsKept is how long a failed run told is remembered, a day past the runs page keeping
	// it.
	notifyRunsKept = runsFailedShown + 24*time.Hour
	// notifyBatch is the most notices one pass sends one by one. More, as when the management
	// cluster stops answering and every cluster with it, go as one.
	notifyBatch = 5
	// notifyOutOfSupportEvery is how often a cluster on a Kubernetes minor past support is told
	// again while it stays there.
	notifyOutOfSupportEvery = 30 * 24 * time.Hour

	// certificateRenewEvery is how often the interface's certificate is looked at for renewal.
	certificateRenewEvery = 24 * time.Hour

	notifyStateFile             = "notifications.json"
	notifyStateMode fs.FileMode = 0o600
)

// notifyState is what has been told, kept in the appliance's folder so that a restart tells
// nothing twice.
type notifyState struct {
	// Since is when the appliance first looked with a target to tell. A run that failed before
	// is not told.
	Since    time.Time                 `json:"since"`
	Problems map[string]*notifyProblem `json:"problems"`
	// Runs are the failed runs told, by key, with when they were.
	Runs map[string]time.Time `json:"runs"`
	// Sent is each target's last sending.
	Sent map[string]notifySent `json:"sent"`
	// Queue holds the notices some target has not yet taken, oldest first.
	Queue []*notifyPending `json:"queue,omitempty"`
	// Backoff is how long each target that failed is left alone.
	Backoff map[string]notifyBackoff `json:"backoff,omitempty"`
}

// notifyPending is a notice with the targets that still owe it.
type notifyPending struct {
	notify.Notice

	Queued time.Time `json:"queued"`
	Left   []string  `json:"left"`
	// Keys are the problems and runs the notice told, so that they are raised again if it expires.
	Keys []string `json:"keys,omitempty"`
}

type notifyBackoff struct {
	Fails int       `json:"fails"`
	Next  time.Time `json:"next"`
}

type notifyProblem struct {
	notify.Notice

	// Seen is when the problem began, or was first seen.
	Seen time.Time `json:"seen"`
	Told bool      `json:"told"`
	// ToldAt is when it was last told, for a notice that repeats.
	ToldAt time.Time `json:"toldAt,omitzero"`
}

const (
	// notifyRetryCap is the longest a failing target is left alone. Its wait starts at notifyEvery and
	// doubles with each failure.
	notifyRetryCap = time.Hour
	// notifyQueueKept is how long a notice that some target did not take is tried for.
	notifyQueueKept = 24 * time.Hour
)

// notifyRepeatEvery is how often a missing management backup or export is told again while it
// stands: nobody else will notice it before it is too late.
const notifyRepeatEvery = 7 * 24 * time.Hour

// notifyEtcdBackupsKey is the problem that the management cluster's etcd is not backed up.
const notifyEtcdBackupsKey = "management/etcd-backups"

// notifyUpgradeWaitKey is the problem that the automatic management-cluster upgrade waits for busy clusters.
const notifyUpgradeWaitKey = "management/upgrade-waiting"

// notifyUpgradeRebuildsKey is the problem that a release waits for a click as it rebuilds machines.
const notifyUpgradeRebuildsKey = "management/upgrade-rebuilds"

// notifyCertificateKey is the problem that the interface gave up getting its certificate from ACME.
const notifyCertificateKey = "management/certificate"

// notifyCredentialsKey and notifyInterfaceCertificateKey are the problems that the management
// cluster's admin credentials, or the certificate the installer made for the interface, run out
// soon. Nothing renews either by itself. notifyEtcdCredentialsKey is the problem that the etcd
// backups' talosconfig, which the appliance renews daily, is about to run out all the same.
const (
	notifyCredentialsKey          = "management/credentials-expire"
	notifyInterfaceCertificateKey = "management/interface-certificate-expires"
	notifyEtcdCredentialsKey      = "management/etcd-credentials"
	credentialsWarnBefore         = certificateWarningDays * 24 * time.Hour
	// etcdCredentialsWarnBefore leaves the daily renewal, which starts at 30 days, two weeks of tries.
	etcdCredentialsWarnBefore = 14 * 24 * time.Hour
)

// certificateWarningDays is how many days ahead the interface warns of a certificate or
// credentials running out. It matches certificateWarningDays in web/src/certificate-expiry.ts.
const certificateWarningDays = 30

// notifyExportKey is the problem that the appliance's state was not exported since its backup
// settings last changed.
const notifyExportKey = "management/export"

// notifyBackupsFailingKey is the problem that the management cluster's etcd backups fail. It
// stands for the whole streak, so a retry tells nothing.
const notifyBackupsFailingKey = "management/etcd-backups/failing"

type notifySent struct {
	At    time.Time `json:"at"`
	Title string    `json:"title,omitempty"`
	Error string    `json:"error,omitempty"`
}

// notifyFound is what one look found.
type notifyFound struct {
	problems []notify.Notice
	runs     []notify.Notice
	// read tells, for each cluster and for the management cluster (""), whether all of it was
	// read. A problem of a cluster read only in part stays as it was, as does one whose own key
	// is false.
	read map[string]bool
	// listed tells that the clusters were listed, so that a problem of one not among them, since
	// deleted, goes without a word.
	listed bool
}

// notifier holds the state between looks. Its zero value is ready to use.
type notifier struct {
	mu      sync.Mutex
	state   notifyState
	loaded  bool
	targets []notify.Target
	looked  bool
	held    []notify.Notice
}

// notifyTargetsAt reads the targets' credentials in the interface's first namespace.
func notifyTargetsAt(ctx context.Context, kube client.Client, namespace string, hc *http.Client) ([]notify.Target, []error) {
	return notify.Targets(func(purpose string) (map[string][]byte, bool, error) {
		var secret corev1.Secret
		err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: provisioner.CredentialName("", purpose)}, &secret)
		switch {
		case apierrors.IsNotFound(err):
			return nil, false, nil
		case err != nil:
			return nil, false, fmt.Errorf("reading its credential: %w", err)
		}
		return secret.Data, true, nil
	}, hc)
}

// notifyLoop looks every notifyEvery until ctx ends.
func (s *Server) notifyLoop(ctx context.Context) {
	for {
		s.notifyOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(notifyEvery):
		}
	}
}

// renewCertificateLoop gives the appliance CA's certificate its renewal once a day while running.
func (s *Server) renewCertificateLoop(ctx context.Context) {
	if s.Certificate == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(certificateRenewEvery):
			s.Certificate.renew(s.now(), s.Log)
		}
	}
}

// notifyOnce looks once and tells what it found. The notifier's lock is held only to change its
// state, never while the cluster is read or a target is sent to.
func (s *Server) notifyOnce(ctx context.Context) {
	n := &s.notifier
	n.mu.Lock()
	if !n.loaded {
		n.state = s.loadNotifyState()
		n.loaded = true
	}
	targets, looked := n.targets, n.looked
	n.mu.Unlock()
	kube := s.currentKube()
	found := notifyFound{read: map[string]bool{}}
	var namespaces managedNamespaces
	if kube != nil {
		var err error
		if namespaces, err = s.namespaces(ctx, kube); err == nil && len(namespaces) > 0 {
			// The targets last read stay while the management cluster does not answer, which is
			// when they are needed most.
			read, errs := notifyTargetsAt(ctx, kube, namespaces[0], s.NotifyClient)
			for _, err := range errs {
				s.Log.Warn("a notification target is not usable", "error", err)
			}
			if len(errs) == 0 || len(read) > 0 {
				targets, looked = read, true
			}
		}
	}
	n.mu.Lock()
	n.targets, n.looked = targets, looked
	if len(targets) == 0 {
		if looked {
			n.held = nil
		}
		n.state.Since = time.Time{}
		n.mu.Unlock()
		return
	}
	n.mu.Unlock()
	s.findManagement(ctx, kube, namespaces, &found)
	s.findBackupGaps(&found)
	s.findExpiries(&found)
	s.findEtcdCredentials(&found)
	s.findCertificate(&found)
	s.findUpgradeWait(&found)
	s.findHeldRelease(ctx, &found)
	if kube != nil && namespaces != nil {
		s.findClusters(ctx, kube, namespaces, &found)
	}
	found.runs = append(found.runs, s.failedRuns(s.applianceRuns(), "")...)
	n.mu.Lock()
	tell := n.state.step(s.now(), &found)
	n.mu.Unlock()
	s.send(ctx, n, tell)
}

// step folds what a look found into the state and returns what to tell.
func (st *notifyState) step(now time.Time, found *notifyFound) []notify.Notice {
	if st.Since.IsZero() {
		st.Since = now
	}
	if st.Problems == nil {
		st.Problems = map[string]*notifyProblem{}
	}
	if st.Runs == nil {
		st.Runs = map[string]time.Time{}
	}
	tell := st.stepProblems(now, found.problems)
	tell = append(tell, st.stepResolved(now, found)...)
	tell = append(tell, st.stepRuns(now, found.runs)...)
	maps.DeleteFunc(st.Runs, func(_ string, at time.Time) bool { return now.Sub(at) > notifyRunsKept })
	return tell
}

// repeatEvery is how long a problem that stands is told again after it was last told. Most are
// told once, so for them it is never.
func repeatEvery(key string) time.Duration {
	switch {
	case strings.HasSuffix(key, "/"+outOfSupportWhat):
		return notifyOutOfSupportEvery
	case key == notifyEtcdBackupsKey || key == notifyExportKey || key == notifyCertificateKey || key == notifyCredentialsKey || key == notifyInterfaceCertificateKey || key == notifyEtcdCredentialsKey:
		return notifyRepeatEvery
	}
	return time.Duration(math.MaxInt64)
}

// stepProblems records the problems found and tells those that have stood notifyHold.
func (st *notifyState) stepProblems(now time.Time, found []notify.Notice) []notify.Notice {
	var tell []notify.Notice
	for i := range found {
		f := &found[i]
		p := st.Problems[f.Key]
		if p == nil {
			p = &notifyProblem{Seen: now}
			if !f.At.IsZero() && f.At.Before(now) {
				p.Seen = f.At
			}
			st.Problems[f.Key] = p
		}
		// A warning that turns into an error is told again.
		if p.Told && f.Severity == notify.Error && p.Severity != notify.Error {
			p.Told = false
		}
		told := p.Told
		p.Notice = *f
		again := told && now.Sub(p.ToldAt) >= repeatEvery(f.Key)
		if (!told && now.Sub(p.Seen) >= notifyHold) || again {
			p.Told, p.ToldAt = true, now
			n := p.Notice
			n.At = now
			tell = append(tell, n)
		}
	}
	return tell
}

// stepResolved drops the problems no longer found where they were looked for, and tells those
// that were told.
func (st *notifyState) stepResolved(now time.Time, found *notifyFound) []notify.Notice {
	present := map[string]bool{}
	for i := range found.problems {
		present[found.problems[i].Key] = true
	}
	var tell []notify.Notice
	for _, key := range slices.Sorted(maps.Keys(st.Problems)) {
		p := st.Problems[key]
		if present[key] {
			continue
		}
		read, known := found.read[p.Cluster]
		if (known && !read) || (!known && !found.listed) {
			continue
		}
		if read, own := found.read[key]; own && !read {
			continue
		}
		delete(st.Problems, key)
		if known && p.Told {
			n := p.Notice
			n.Severity, n.Title, n.At = notify.Resolved, "Resolved: "+p.Title, now
			tell = append(tell, n)
		}
	}
	return tell
}

// stepRuns tells each failed run once, unless it failed before the first look.
func (st *notifyState) stepRuns(now time.Time, found []notify.Notice) []notify.Notice {
	var tell []notify.Notice
	for i := range found {
		r := &found[i]
		if _, told := st.Runs[r.Key]; told {
			continue
		}
		st.Runs[r.Key] = r.At
		// One older than is remembered, such as an upgrade's kept record, was told before.
		if !r.At.Before(st.Since) && now.Sub(r.At) <= notifyRunsKept {
			tell = append(tell, *r)
		}
	}
	return tell
}

// send queues what to tell, as one notice when there are more than notifyBatch, and sends the queue
// to the targets. A target that fails is left alone for longer each time, and its notices wait for
// it, while the others have theirs. The lock is held only to read and change the state.
func (s *Server) send(ctx context.Context, n *notifier, tell []notify.Notice) {
	now := s.now()
	n.mu.Lock()
	if n.state.Sent == nil {
		n.state.Sent = map[string]notifySent{}
	}
	kinds := make([]string, len(n.targets))
	byKind := map[string]notify.Target{}
	for i, t := range n.targets {
		kinds[i] = t.Kind()
		byKind[t.Kind()] = t
	}
	for i := range n.held {
		n.state.enqueue(n.held[i:i+1], kinds, now)
	}
	n.held = nil
	n.state.enqueue(tell, kinds, now)
	queue := slices.Clone(n.state.Queue)
	waiting := map[string]bool{}
	for kind, b := range n.state.Backoff {
		waiting[kind] = b.Next.After(now)
	}
	n.mu.Unlock()

	var outcomes []notifyOutcome
	for _, item := range queue {
		if now.Sub(item.Queued) > notifyQueueKept {
			continue
		}
		msg := item.Notice
		for _, kind := range item.Left {
			t := byKind[kind]
			if t == nil || waiting[kind] {
				continue
			}
			err := t.Send(ctx, &msg)
			if err != nil {
				s.Log.Warn("sending a notification failed", "target", kind, "title", msg.Title, "error", err)
				waiting[kind] = true
			}
			outcomes = append(outcomes, notifyOutcome{item, kind, err})
		}
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	for _, o := range outcomes {
		n.state.record(o, now)
	}
	n.state.Queue = slices.DeleteFunc(n.state.Queue, func(p *notifyPending) bool {
		p.Left = slices.DeleteFunc(p.Left, func(k string) bool { return byKind[k] == nil })
		if len(p.Left) > 0 && now.Sub(p.Queued) > notifyQueueKept {
			n.state.raiseAgain(p)
			return true
		}
		return len(p.Left) == 0
	})
	s.saveNotifyState(&n.state)
}

// enqueue queues the notices, as one when there are more than notifyBatch.
func (st *notifyState) enqueue(tell []notify.Notice, kinds []string, now time.Time) {
	keys := make([]string, len(tell))
	for i := range tell {
		keys[i] = tell[i].Key
	}
	if len(tell) > notifyBatch {
		tell = []notify.Notice{oneNotice(tell, now)}
	}
	for i := range tell {
		st.Queue = append(st.Queue, &notifyPending{Notice: tell[i], Queued: now, Left: slices.Clone(kinds), Keys: keys})
	}
}

// raiseAgain marks what an expired notice told as untold, so that the next look raises it again while
// it holds. A Resolved notice has nothing to raise.
func (st *notifyState) raiseAgain(p *notifyPending) {
	if p.Severity == notify.Resolved {
		return
	}
	for _, key := range p.Keys {
		if pr := st.Problems[key]; pr != nil {
			pr.Told = false
		}
		delete(st.Runs, key)
	}
}

type notifyOutcome struct {
	item *notifyPending
	kind string
	err  error
}

// notifyBackoffDoublings caps the doubling before notifyRetryCap would, so the shift cannot overflow.
const notifyBackoffDoublings = 6

// record notes one send: a target that took it no longer owes it, one that did not waits longer.
func (st *notifyState) record(o notifyOutcome, now time.Time) {
	sent := notifySent{At: now, Title: o.item.Title}
	var rejected *notify.RejectedError
	if o.err == nil || errors.As(o.err, &rejected) {
		if o.err != nil {
			sent.Error = o.err.Error()
		}
		o.item.Left = slices.DeleteFunc(o.item.Left, func(k string) bool { return k == o.kind })
		delete(st.Backoff, o.kind)
	} else {
		sent.Error = o.err.Error()
		if st.Backoff == nil {
			st.Backoff = map[string]notifyBackoff{}
		}
		fails := st.Backoff[o.kind].Fails + 1
		st.Backoff[o.kind] = notifyBackoff{Fails: fails, Next: now.Add(min(notifyEvery<<min(fails-1, notifyBackoffDoublings), notifyRetryCap))}
	}
	st.Sent[o.kind] = sent
}

// oneNotice is one notice for many, the worst first.
func oneNotice(tell []notify.Notice, now time.Time) notify.Notice {
	worstFirst := []string{notify.Error, notify.Warning, notify.Info, notify.Resolved}
	rank := func(n notify.Notice) int { return slices.Index(worstFirst, n.Severity) }
	sorted := slices.Clone(tell)
	slices.SortStableFunc(sorted, func(a, b notify.Notice) int { return cmp.Compare(rank(a), rank(b)) })
	lines := make([]string, len(sorted))
	for i, t := range sorted {
		lines[i] = t.Title
	}
	return notify.Notice{
		Key: "batch", Severity: sorted[0].Severity, Title: fmt.Sprintf("%d things need a look", len(sorted)),
		Text: strings.Join(lines, "\n"), At: now,
	}
}

// findBackupGaps adds the problems of the management cluster's recovery: etcd backups that are
// off and not dismissed, and an export of the appliance's state that is out of date.
func (s *Server) findBackupGaps(found *notifyFound) {
	if s.Appliance == nil {
		return
	}
	link := s.notifyLink("/administration")
	st := s.Appliance.EtcdBackups()
	if st.Warning.Shown() {
		found.problems = append(found.problems, notify.Notice{
			Key: notifyEtcdBackupsKey, Severity: notify.Warning, Title: "Management cluster's etcd is not backed up",
			Text: "Every cluster's CAs, kubeconfigs and backup keys live only there. Set up its backups in Administration.", Link: link,
		})
	}
	var failing []string
	if st.Failed != nil && st.Error != "" {
		failing = append(failing, st.Error)
	}
	if v := st.Volume; v != nil && v.Failed != nil && v.Error != "" {
		failing = append(failing, v.Error)
	}
	if len(failing) > 0 {
		found.problems = append(found.problems, notify.Notice{
			Key: notifyBackupsFailingKey, Severity: notify.Error, Title: "Management cluster's etcd backups are failing",
			Text: strings.Join(failing, "; "), Link: link,
		})
	}
	if st.ExportDue {
		found.problems = append(found.problems, notify.Notice{
			Key: notifyExportKey, Severity: notify.Warning, Title: "Export the appliance's state",
			Text: "The appliance's settings changed since the last export. A new appliance cannot restore without it.", Link: link,
		})
	}
}

// findHeldRelease adds the problem that a patch release waits because it rebuilds machines.
func (s *Server) findHeldRelease(ctx context.Context, found *notifyFound) {
	up := s.Upgrades
	if up == nil {
		return
	}
	settings, err := up.settings()
	ix, _ := up.index(ctx, time.Hour)
	if err != nil || ix == nil {
		found.read[notifyUpgradeRebuildsKey] = false
		return
	}
	if v := up.held(ix, settings); v != "" {
		found.problems = append(found.problems, notify.Notice{
			Key: notifyUpgradeRebuildsKey, Severity: notify.Warning, Title: "Kubehenge " + v + " is waiting",
			Text: "Upgrading to " + v + " may rebuild cluster machines, so it waits. Upgrade in Administration when that suits you.", Link: s.notifyLink("/administration"),
		})
	}
}

// findExpiries adds the problems of what only an administrator renews and the banner warns of: the
// management cluster's admin credentials, and a certificate the installer made. ACME and the
// appliance's own CA renew their certificates themselves.
func (s *Server) findExpiries(found *notifyFound) {
	link := s.notifyLink("/administration")
	if s.Appliance != nil {
		if last := s.Appliance.LastApplied(); last != nil && s.runsOutSoon(last.CredentialsExpire) {
			found.problems = append(found.problems, notify.Notice{
				Key: notifyCredentialsKey, Severity: notify.Warning, Title: s.expiryTitle("Management cluster's admin credentials expire", "Management cluster's admin credentials expired", last.CredentialsExpire),
				Text: "Only an apply renews them. Apply the settings in Administration.", Link: link,
			})
		}
	}
	if served := s.servedCertificate(); served != nil && served.source == certificateInstaller && s.runsOutSoon(served.pair.Leaf.NotAfter) {
		found.problems = append(found.problems, notify.Notice{
			Key: notifyInterfaceCertificateKey, Severity: notify.Warning, Title: s.expiryTitle("Interface certificate expires", "Interface certificate expired", served.pair.Leaf.NotAfter),
			Text: "Renew it with sh install.sh --certificate in the node's shell, or change it under Administration, Certificates.", Link: link,
		})
	}
}

// runsOutSoon tells whether an instant is less than certificateWarningDays away, or has passed.
// The zero time, which is not known, does not.
func (s *Server) runsOutSoon(at time.Time) bool {
	return !at.IsZero() && at.Sub(s.now()) < certificateWarningDays*24*time.Hour
}

func (s *Server) expiryTitle(soon, past string, at time.Time) string {
	if at.Before(s.now()) {
		soon = past
	}
	return soon + " on " + at.UTC().Format(time.DateOnly)
}

// findEtcdCredentials warns that the etcd backups' talosconfig ends soon. The daily renewal starts at
// 30 days, so the warning waits for the last two weeks of its tries.
func (s *Server) findEtcdCredentials(found *notifyFound) {
	if s.Appliance == nil {
		return
	}
	expires := s.Appliance.EtcdBackupCredentialExpires()
	before := etcdCredentialsWarnBefore
	text := "The appliance renews it daily and has not managed to. Set up the backups again in Administration."
	if s.Appliance.PassphraseNeeded() {
		before = credentialsWarnBefore
		text = "The appliance cannot renew it without the passphrase. Apply the management cluster again in Administration to renew it."
	}
	if expires.IsZero() || expires.Sub(s.now()) >= before {
		return
	}
	found.problems = append(found.problems, notify.Notice{
		Key: notifyEtcdCredentialsKey, Severity: notify.Warning, Title: s.expiryTitle("Etcd backups' credentials end", "Etcd backups' credentials have ended", expires),
		Text: text, Link: s.notifyLink("/administration"),
	})
}

// findManagement adds the management cluster's problems: not answering, a node not ready, or a
// controller with fewer replicas ready than wanted.
func (s *Server) findManagement(ctx context.Context, kube client.Client, namespaces managedNamespaces, found *notifyFound) {
	link := s.notifyLink("/administration")
	if kube == nil {
		return
	}
	if namespaces == nil {
		found.read[""] = true
		found.problems = append(found.problems, notify.Notice{
			Key: "management/answers", Severity: notify.Error, Title: managementUnanswered, Link: link,
		})
		return
	}
	ctx, cancel := context.WithTimeout(ctx, managementHealthTimeout)
	defer cancel()
	v, err := readManagementHealth(ctx, kube)
	if err != nil {
		found.read[""] = true
		found.problems = append(found.problems, notify.Notice{
			Key: "management/answers", Severity: notify.Error, Title: managementUnanswered, Text: err.Error(), Link: link,
		})
		return
	}
	found.read[""] = true
	for _, node := range v.Nodes {
		if !node.Ready {
			found.problems = append(found.problems, notify.Notice{
				Key: "management/node/" + node.Name, Severity: notify.Error, Title: "Management node " + node.Name + " not ready",
				Text: node.Message, Link: link,
			})
		}
	}
	for _, c := range v.Controllers {
		if c.Ready < c.Wanted {
			found.problems = append(found.problems, notify.Notice{
				Key: "management/controller/" + c.Namespace + "/" + c.Name, Severity: notify.Warning,
				Title: c.Name + " not ready", Text: fmt.Sprintf("%d of %d replicas ready in %s.", c.Ready, c.Wanted, c.Namespace), Link: link,
			})
		}
	}
	found.problems = append(found.problems, s.proxmoxProblems(ctx, kube, link)...)
}

// proxmoxProblems are the controller's view of the Proxmox VE API: not answering, and each token
// that is refused or lacks a privilege.
func (s *Server) proxmoxProblems(ctx context.Context, kube client.Client, link string) []notify.Notice {
	reach := s.proxmoxReach(ctx, kube)
	if reach == nil {
		return nil
	}
	var out []notify.Notice
	if !reach.OK {
		out = append(out, notify.Notice{
			Key: "management/proxmox", Severity: notify.Error, Title: "Proxmox VE not reachable", Text: reach.Error, Link: link,
		})
	}
	for _, t := range reach.Tokens {
		out = append(out, notify.Notice{
			Key: "management/proxmox/token/" + t.Name, Severity: notify.Error,
			Title: t.Name + " token cannot use Proxmox VE", Text: t.Message, Link: link,
		})
	}
	return out
}

// findClusters adds every Kubehenge cluster's problems, as its health page shows them, and its
// failed runs.
func (s *Server) findClusters(ctx context.Context, kube client.Client, namespaces managedNamespaces, found *notifyFound) {
	var list clusterv1.ClusterList
	if err := kube.List(ctx, &list); err != nil {
		return
	}
	found.listed = true
	var clusters []*clusterv1.Cluster
	for i := range list.Items {
		if c := &list.Items[i]; provisioner.Owns(c, s.ClassNamespace) {
			clusters = append(clusters, c)
		}
	}
	var runs []runView
	if state, err := s.refreshState(ctx, kube); err == nil {
		runs = append(runs, refreshRuns(state)...)
	}
	found.runs = append(found.runs, s.failedRuns(runs, "")...)
	type result struct {
		problems []notify.Notice
		runs     []notify.Notice
		read     bool
	}
	results := make([]result, len(clusters))
	inParallel(len(clusters), func(i int) {
		c := clusters[i]
		key := c.Namespace + "/" + c.Name + "/" + string(c.UID)
		v, err := s.health.get(ctx, key, fleetHealthFresh, s.now, func(ctx context.Context) healthView {
			return s.readHealth(ctx, kube, c, namespaces)
		})
		r := &results[i]
		if err == nil {
			r.problems, r.read = s.clusterProblems(c, &v)
		}
		cr := etcdRuns(c)
		if c.Namespace == s.Namespace && backupsOf(c).Enabled {
			u := user{kube: kube, namespaces: namespaces}
			backups, _ := s.veleroRuns.get(ctx, key, runsFresh, s.now, func(ctx context.Context) []runView {
				return s.readVeleroRuns(ctx, u, c)
			})
			cr = append(cr, backups...)
		}
		r.runs = s.failedRuns(cr, s.clusterName(c))
	})
	for i, c := range clusters {
		found.read[clusterKey(c.Namespace, c.Name)] = results[i].read
		found.problems = append(found.problems, results[i].problems...)
		found.runs = append(found.runs, results[i].runs...)
	}
}

// clusterProblems are the errors and warnings of a cluster's health page, and those of
// Kubehenge's controller that the page shows elsewhere. Whether the page read all of the cluster
// comes with them.
func (s *Server) clusterProblems(c *clusterv1.Cluster, v *healthView) ([]notify.Notice, bool) {
	if !c.DeletionTimestamp.IsZero() && trueCondition(c, provisioner.DeletionStalledCondition) == nil {
		return nil, true
	}
	name, key := s.clusterName(c), clusterKey(c.Namespace, c.Name)
	link := s.notifyLink("/clusters/" + key + "/health")
	var out []notify.Notice
	add := func(id, severity, what, text string, since time.Time) {
		out = append(out, notify.Notice{
			Key: key + "/" + string(c.UID) + "/" + id, Severity: severity, Title: name + ": " + what, Text: text,
			Cluster: key, Link: link, At: since,
		})
	}
	for i := range v.Attention {
		a := &v.Attention[i]
		if a.Severity != severityError && a.Severity != severityWarning {
			continue
		}
		id := a.What
		if a.Machine != "" {
			id += "/" + a.Machine
		}
		if a.Pod != nil {
			id += "/" + a.Pod.Namespace + "/" + a.Pod.Name
		}
		add(id, a.Severity, a.What, a.Message, a.Since)
	}
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.KubehengeReadyCondition); cond != nil && cond.Status == metav1.ConditionFalse {
		add("KubehengeReady", notify.Error, "Kubehenge cannot apply it", cond.Message, cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.MachinesStalledCondition); cond != nil {
		add("MachinesStalled", notify.Warning, "Machines stalled", cond.Message, cond.LastTransitionTime.Time)
	}
	unreachable := v.Verdict == verdictUnreachable
	if unreachable {
		add("unreachable", notify.Error, "Unreachable", v.Workload, time.Time{})
	}
	return out, !unreachable
}

// failedRuns are the failed runs among list, each keyed by its run and when it ended.
func (s *Server) failedRuns(list []runView, cluster string) []notify.Notice {
	var out []notify.Notice
	for i := range list {
		r := &list[i]
		if r.State != runFailed {
			continue
		}
		at := s.now()
		if r.Finished != nil {
			at = *r.Finished
		} else if r.Started != nil {
			at = *r.Started
		}
		n := notify.Notice{
			Key: "run/" + r.ID + "/" + at.UTC().Format(time.RFC3339), Severity: notify.Error, Title: r.What + " failed",
			Text: r.Error, Link: s.notifyLink("/runs/" + r.ID), At: at,
		}
		if cluster != "" {
			n.Title, n.Cluster = cluster+": "+n.Title, clusterKey(r.Namespace, r.Cluster)
		}
		out = append(out, n)
	}
	return out
}

// clusterName is how a notice names a cluster: its name, with its namespace where that is not the
// interface's own.
func (s *Server) clusterName(c *clusterv1.Cluster) string {
	if c.Namespace == s.Namespace {
		return c.Name
	}
	return clusterKey(c.Namespace, c.Name)
}

func (s *Server) notifyLink(path string) string {
	public := s.PublicAddress()
	if public == "" {
		return ""
	}
	return strings.TrimSuffix(public, "/") + path
}

func (s *Server) notifyStatePath() string {
	if s.Appliance == nil || s.Appliance.Dir == "" {
		return ""
	}
	return filepath.Join(s.Appliance.Dir, notifyStateFile)
}

func (s *Server) loadNotifyState() notifyState {
	var st notifyState
	path := s.notifyStatePath()
	if path == "" {
		return st
	}
	b, err := os.ReadFile(path) //nolint:gosec // the appliance's own folder
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			s.Log.Warn("reading what was told", "error", err)
		}
		return st
	}
	if err := json.Unmarshal(b, &st); err != nil {
		s.Log.Warn("reading what was told", "error", err)
		return notifyState{}
	}
	return st
}

// saveNotifyState writes the state whole or not at all.
func (s *Server) saveNotifyState(st *notifyState) {
	path := s.notifyStatePath()
	if path == "" {
		return
	}
	b, err := json.Marshal(st)
	if err == nil {
		tmp := path + ".new"
		if err = os.WriteFile(tmp, b, notifyStateMode); err == nil {
			err = os.Rename(tmp, path)
		}
	}
	if err != nil {
		s.Log.Warn("keeping what was told", "error", err)
	}
}

// notificationView is a target's last sending, for the Administration page.
type notificationView struct {
	Kind  string     `json:"kind"`
	At    *time.Time `json:"at,omitempty"`
	Title string     `json:"title,omitempty"`
	Error string     `json:"error,omitempty"`
}

// notifications answers with each target's last sending.
func (s *Server) notifications(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	n := &s.notifier
	n.mu.Lock()
	sent := maps.Clone(n.state.Sent)
	n.mu.Unlock()
	out := make([]notificationView, 0, len(notify.Purposes))
	for _, kind := range notify.Purposes {
		v := notificationView{Kind: kind}
		if last, ok := sent[kind]; ok {
			v.At, v.Title, v.Error = &last.At, last.Title, last.Error
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) testTargets(w http.ResponseWriter, r *http.Request, u user) ([]notify.Target, []error, bool) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return nil, nil, false
	}
	targets, errs := notifyTargetsAt(r.Context(), u.kube, u.namespaces[0], s.NotifyClient)
	if len(targets) == 0 && len(errs) == 0 {
		writeError(w, http.StatusConflict, "no notification target is set")
		return nil, nil, false
	}
	return targets, errs, true
}

// testNotifications sends a notice to every target stored, and answers with how each went.
func (s *Server) testNotifications(w http.ResponseWriter, r *http.Request, u user) {
	targets, errs, ok := s.testTargets(w, r, u)
	if !ok {
		return
	}
	out := []notificationView{}
	for _, err := range errs {
		kind, _, _ := strings.Cut(err.Error(), ":")
		out = append(out, notificationView{Kind: kind, Error: err.Error()})
	}
	now := s.now()
	msg := notify.Notice{Key: "test", Severity: notify.Info, Title: "Kubehenge test", Text: "Sent by " + u.ticket.Username + ".", Link: s.notifyLink("/administration/notifications"), At: now}
	for _, t := range targets {
		v := notificationView{Kind: t.Kind(), At: &now, Title: msg.Title}
		if err := t.Send(r.Context(), &msg); err != nil {
			v.Error = err.Error()
		}
		out = append(out, v)
	}
	s.Log.InfoContext(r.Context(), "sent a test notification", "user", u.ticket.Username)
	writeJSON(w, http.StatusOK, out)
}
