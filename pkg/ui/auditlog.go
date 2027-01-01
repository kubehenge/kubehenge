package ui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	apiAuditLogKey   = "apiAuditLog"
	auditFollowEvery = 15 * time.Second
	// A followed log stream does not move on from a file the kubelet rotated, so a quiet one is reopened.
	auditQuiet     = 30 * time.Second
	auditCallBound = 10 * time.Second
	auditFirstLook = 24 * time.Hour
	auditVia       = "via"
	auditViaAPI    = "kubectl or the API"
	auditIDKey     = "auditId"
	auditLineMax   = 1 << 20
	auditRefused   = 400
)

type auditEvent struct {
	Kind           string       `json:"kind"`
	AuditID        string       `json:"auditID"`
	Stage          string       `json:"stage"`
	Verb           string       `json:"verb"`
	User           auditUser    `json:"user"`
	Impersonated   *auditUser   `json:"impersonatedUser,omitempty"`
	SourceIPs      []string     `json:"sourceIPs"`
	UserAgent      string       `json:"userAgent"`
	ObjectRef      *auditObject `json:"objectRef"`
	ResponseStatus *auditStatus `json:"responseStatus"`
	StageTimestamp time.Time    `json:"stageTimestamp"`
}

type auditUser struct {
	Username string `json:"username"`
}

type auditObject struct {
	Resource    string `json:"resource"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	APIGroup    string `json:"apiGroup"`
	Subresource string `json:"subresource"`
}

type auditStatus struct {
	Code int `json:"code"`
}

var auditVerbs = map[string]string{
	"create": "created", "update": "changed", "patch": "changed", "delete": "deleted", "deletecollection": "deleted",
}

var auditNotChanges = map[string]bool{
	"authentication.k8s.io/": true, "authorization.k8s.io/": true, "coordination.k8s.io/": true,
	"/events": true, "events.k8s.io/": true,
}

var platformNamespaces = map[string]bool{
	"kube-system": true, "kubehenge-system": true, "cert-manager": true, "capi-operator-system": true,
	"capi-system": true, "proxmox-infrastructure-system": true, "in-cluster-ipam-system": true, "helm-addon-system": true,
	"kubeadm-bootstrap-system": true, "kubeadm-control-plane-system": true, "rke2-bootstrap-system": true,
	"rke2-control-plane-system": true, "k3s-bootstrap-system": true, "k3s-control-plane-system": true,
	"talos-bootstrap-system": true, "talos-control-plane-system": true,
}

func auditByPeople(user string) bool {
	sa, ok := strings.CutPrefix(user, "system:serviceaccount:")
	if !ok {
		return user != "" && !strings.HasPrefix(user, "system:")
	}
	ns, _, _ := strings.Cut(sa, ":")
	return !platformNamespaces[ns]
}

func auditEntry(line []byte) *activityEntry {
	var ev auditEvent
	if len(line) == 0 || line[0] != '{' || json.Unmarshal(line, &ev) != nil || ev.Kind != "Event" || ev.Stage != "ResponseComplete" {
		return nil
	}
	did, ok := auditVerbs[ev.Verb]
	if !ok || ev.ObjectRef == nil || !auditByPeople(ev.User.Username) ||
		auditNotChanges[ev.ObjectRef.APIGroup+"/"] || auditNotChanges[ev.ObjectRef.APIGroup+"/"+ev.ObjectRef.Resource] {
		return nil
	}
	o := ev.ObjectRef
	resource := o.Resource
	if o.Subresource != "" {
		resource += "/" + o.Subresource
	}
	e := &activityEntry{
		At:      ev.StageTimestamp.UTC(),
		User:    ev.User.Username,
		What:    strings.TrimSpace(did + " " + resource + " " + o.Name),
		Details: map[string]string{auditVia: auditViaAPI, auditIDKey: ev.AuditID},
	}
	if ev.Impersonated != nil && ev.Impersonated.Username != "" {
		e.User = ev.Impersonated.Username
		e.Details["by"] = ev.User.Username
	}
	if o.APIGroup == "cluster.x-k8s.io" && o.Resource == "clusters" && o.Namespace != "" && o.Name != "" {
		e.Cluster = o.Namespace + "/" + o.Name
	} else if o.Namespace != "" {
		e.Details["namespace"] = o.Namespace
	}
	if len(ev.SourceIPs) > 0 {
		e.Details["address"] = ev.SourceIPs[0]
	}
	if ev.ResponseStatus != nil && ev.ResponseStatus.Code >= auditRefused {
		e.Details["refused"] = strconv.Itoa(ev.ResponseStatus.Code)
	}
	return e
}

func stampedLine(line []byte) (time.Time, []byte, bool) {
	stamp, message, ok := bytes.Cut(line, []byte{' '})
	if !ok {
		return time.Time{}, nil, false
	}
	at, err := time.Parse(time.RFC3339Nano, string(stamp))
	if err != nil {
		return time.Time{}, nil, false
	}
	return at, message, true
}

type auditOpener func(ctx context.Context, pod string, since time.Time, previous bool) (io.ReadCloser, error)

type auditPod struct {
	uid      string
	restarts int
	previous bool
	from     time.Time
	last     time.Time
	heard    time.Time
	stop     context.CancelFunc
	done     chan struct{}
	finished bool
	fresh    bool
	open     bool
}

func (p *auditPod) streaming() bool {
	if p.done == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *auditPod) end() {
	if p.stop != nil {
		p.stop()
	}
}

type auditFollower struct {
	mu      changeMutex
	start   time.Time
	pods    map[string]*auditPod
	seen    map[string]time.Time
	streams sync.WaitGroup
	rounds  atomic.Int64
}

func newAuditFollower() *auditFollower {
	return &auditFollower{pods: map[string]*auditPod{}, seen: map[string]time.Time{}}
}

func (f *auditFollower) stopAll() {
	f.mu.Lock()
	for _, p := range f.pods {
		p.end()
	}
	f.mu.Unlock()
	f.streams.Wait()
}

func (s *Server) followAuditLog(ctx context.Context, every time.Duration) {
	f := newAuditFollower()
	defer f.stopAll()
	s.auditFollower.Store(f)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.followAuditPods(ctx, f); err != nil {
			s.Log.WarnContext(ctx, "reading the API server's audit log", "error", err)
		}
		f.rounds.Add(1)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.auditWake:
		}
	}
}

func (s *Server) followsAuditLog() bool {
	f := s.auditFollower.Load()
	return f != nil && f.attached()
}

func (f *auditFollower) attached() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pods) == 0 {
		return false
	}
	for _, p := range f.pods {
		if !p.streaming() || !p.open {
			return false
		}
	}
	return true
}

func (s *Server) followAuditPods(ctx context.Context, f *auditFollower) error {
	s.endQuietStreams(ctx, f)
	kube := s.currentKube()
	if kube == nil || s.NewClientset == nil {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, auditCallBound)
	defer cancel()
	on, err := auditLogOn(callCtx, kube, s.ClassNamespace)
	if err != nil {
		return err
	}
	if !on {
		f.stopAll()
		return nil
	}
	cs, err := s.NewClientset()
	if err != nil {
		return fmt.Errorf("reaching the management cluster: %w", err)
	}
	pods, err := cs.CoreV1().Pods(metav1.NamespaceSystem).List(callCtx, metav1.ListOptions{LabelSelector: "k8s-app=kube-apiserver"})
	if err != nil {
		return fmt.Errorf("listing the API servers: %w", err)
	}
	open := podLogOpener(cs)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.start.IsZero() {
		s.startAuditFollower(f)
	}
	listed := map[string]bool{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		listed[pod.Name] = true
		uid, restarts := podRun(pod)
		s.keepStreaming(ctx, f, open, pod.Name, uid, restarts)
	}
	maps.DeleteFunc(f.pods, func(name string, p *auditPod) bool {
		if listed[name] {
			return false
		}
		p.end()
		return true
	})
	f.forgetOld()
	return nil
}

func (s *Server) endQuietStreams(ctx context.Context, f *auditFollower) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, p := range f.pods {
		if p.streaming() && s.now().Sub(p.heard) >= auditQuiet {
			s.Log.WarnContext(ctx, "the API server's log brought no line for a while, so the interface opens it again", "pod", name, "lastRead", p.last)
			p.end()
		}
	}
}

func podRun(pod *corev1.Pod) (string, int) {
	restarts := 0
	for i := range pod.Status.ContainerStatuses {
		restarts += int(pod.Status.ContainerStatuses[i].RestartCount)
	}
	return string(pod.UID), restarts
}

func (s *Server) keepStreaming(ctx context.Context, f *auditFollower, open auditOpener, name, uid string, restarts int) {
	p := f.pods[name]
	switch {
	case p == nil:
		p = &auditPod{uid: uid, restarts: restarts, from: f.start, previous: restarts > 0}
		f.pods[name] = p
	case p.uid != uid:
		if !p.finished {
			s.warnLost(ctx, name, p.last, "a new API server pod replaced it")
		}
		p.end()
		p = &auditPod{uid: uid, restarts: restarts}
		f.pods[name] = p
	case p.restarts != restarts:
		p.end()
		p = s.restarted(ctx, name, p, restarts)
		f.pods[name] = p
	case p.streaming() && s.now().Sub(p.heard) < auditQuiet:
		return
	case p.streaming():
		p.end()
	}
	streamCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	p.stop, p.done, p.heard, p.finished, p.open = stop, done, s.now(), false, false
	f.streams.Go(func() {
		defer f.mu.wake()
		defer close(done)
		defer stop()
		s.streamPod(streamCtx, f, open, name, p)
	})
}

func (s *Server) restarted(ctx context.Context, name string, p *auditPod, restarts int) *auditPod {
	next := &auditPod{uid: p.uid, restarts: restarts, previous: true}
	switch n := restarts - p.restarts; {
	case n == 1 && p.finished:
		next.previous = false
	case n == 1:
		next.from, next.last = p.from, p.last
	case n == 2 && p.finished:
	default:
		s.warnLost(ctx, name, p.last, "the API server restarted more often than the kubelet keeps logs for")
	}
	return next
}

func (s *Server) warnLost(ctx context.Context, name string, last time.Time, why string) {
	s.Log.WarnContext(ctx, "the interface could not read all of an API server's log, so its audit lines after the last read are lost",
		"pod", name, "lastRead", last, "why", why)
}

func (s *Server) streamPod(ctx context.Context, f *auditFollower, open auditOpener, name string, p *auditPod) {
	f.mu.Lock()
	from, previous, last := p.from, p.previous, p.last
	f.mu.Unlock()
	if previous {
		err := s.readPodLog(ctx, f, open, name, p, from, true)
		switch {
		case apierrors.IsBadRequest(err) || apierrors.IsNotFound(err):
			if !last.IsZero() {
				s.warnLost(ctx, name, last, "the previous container's log is gone")
			}
		case err != nil:
			s.warnStream(ctx, name, err)
			return
		}
		f.mu.Lock()
		p.previous, p.from, p.last = false, time.Time{}, time.Time{}
		f.mu.Unlock()
		from = time.Time{}
	}
	err := s.readPodLog(ctx, f, open, name, p, from, false)
	if err != nil {
		s.warnStream(ctx, name, err)
		return
	}
	f.mu.Lock()
	p.finished = true
	f.mu.Unlock()
}

func (s *Server) readPodLog(ctx context.Context, f *auditFollower, open auditOpener, name string, p *auditPod, from time.Time, previous bool) error {
	stream, err := open(ctx, name, from, previous)
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()
	f.mu.Lock()
	p.fresh, p.open = true, !previous
	f.mu.Unlock()
	br := bufio.NewReaderSize(stream, scanStart)
	for {
		line, err := br.ReadBytes('\n')
		at, message, ok := stampedLine(bytes.TrimRight(line, "\r\n"))
		if ok && bytes.HasSuffix(line, []byte{'\n'}) {
			if keepErr := s.auditLine(ctx, f, name, p, at, message); keepErr != nil {
				return keepErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the log: %w", err)
		}
	}
}

func (s *Server) auditLine(ctx context.Context, f *auditFollower, name string, p *auditPod, at time.Time, message []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.fresh && !p.last.IsZero() && at.After(p.last) {
		s.Log.WarnContext(ctx, "the API server's log was rotated while the interface did not follow it, so its audit lines in this time are lost",
			"pod", name, "from", p.last, "to", at)
	}
	p.fresh = false
	p.last = maxTime(p.last, at)
	p.from = p.last.Truncate(time.Second)
	p.heard = s.now()
	if e := auditEntry(message); e != nil && !s.writtenByKubehenge(message) {
		return s.keepAuditEntries(f, []activityEntry{*e})
	}
	return nil
}

func (s *Server) warnStream(ctx context.Context, name string, err error) {
	if ctx.Err() == nil {
		s.Log.WarnContext(ctx, "reading the API server's audit log", "pod", name, "error", err)
	}
}

func podLogOpener(cs kubernetes.Interface) auditOpener {
	return func(ctx context.Context, pod string, since time.Time, previous bool) (io.ReadCloser, error) {
		opts := &corev1.PodLogOptions{Timestamps: true, Follow: !previous, Previous: previous}
		if !since.IsZero() {
			from := metav1.NewTime(since)
			opts.SinceTime = &from
		}
		stream, err := cs.CoreV1().Pods(metav1.NamespaceSystem).GetLogs(pod, opts).Stream(ctx)
		if err != nil {
			return nil, fmt.Errorf("opening the log: %w", err)
		}
		return stream, nil
	}
}

func (s *Server) keepAuditEntries(f *auditFollower, read []activityEntry) error {
	slices.SortFunc(read, func(a, b activityEntry) int { return a.At.Compare(b.At) })
	for i := range read {
		e := &read[i]
		id := e.Details[auditIDKey]
		if _, dup := f.seen[id]; dup {
			continue
		}
		f.seen[id] = e.At
		if err := s.activityLog.add(e); err != nil {
			return fmt.Errorf("keeping the activity log: %w", err)
		}
	}
	return nil
}

const auditSeenMargin = time.Minute

func (f *auditFollower) forgetOld() {
	var oldest time.Time
	for _, st := range f.pods {
		if oldest.IsZero() || st.from.Before(oldest) {
			oldest = st.from
		}
	}
	if oldest.IsZero() {
		return
	}
	maps.DeleteFunc(f.seen, func(_ string, at time.Time) bool { return at.Before(oldest.Add(-auditSeenMargin)) })
}

func (s *Server) startAuditFollower(f *auditFollower) {
	f.start = s.now().Add(-auditFirstLook)
	kept, err := s.activityLog.since(f.start, activityInMemory, func(e *activityEntry) bool { return e.Details[auditVia] == auditViaAPI })
	if err != nil {
		return
	}
	for i := range kept {
		f.seen[kept[i].Details[auditIDKey]] = kept[i].At
		if from := kept[i].At.Add(-time.Second); from.After(f.start) {
			f.start = from
		}
	}
}

func auditLogOn(ctx context.Context, kube client.Client, namespace string) (bool, error) {
	cm := &corev1.ConfigMap{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: interfaceConfigMap}, cm)
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading whether the API server writes its audit log: %w", err)
	}
	return cm.Data[apiAuditLogKey] == "true", nil
}

var runAgents = []string{"Go-http-client/", "terraform-provider-", "kubehenge/"}

func (s *Server) writtenByKubehenge(line []byte) bool {
	var ev auditEvent
	if json.Unmarshal(line, &ev) != nil || ev.User.Username != "admin" || ev.Impersonated != nil || len(ev.SourceIPs) == 0 {
		return false
	}
	// The API server puts what X-Forwarded-For claims first and the connection's own peer last.
	from := net.ParseIP(ev.SourceIPs[len(ev.SourceIPs)-1])
	if strings.HasPrefix(ev.UserAgent, "Talos/") {
		return from.IsLoopback()
	}
	return s.Appliance != nil && s.Appliance.RanAt(ev.StageTimestamp) && thisMachine(from) &&
		slices.ContainsFunc(runAgents, func(agent string) bool { return strings.HasPrefix(ev.UserAgent, agent) })
}

func thisMachine(ip net.IP) bool {
	own, err := net.InterfaceAddrs()
	return err == nil && slices.ContainsFunc(own, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		return ok && n.IP.Equal(ip)
	})
}
