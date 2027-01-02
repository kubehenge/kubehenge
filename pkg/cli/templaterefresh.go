package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	coordinationv1client "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	refreshLogLines  = 200
	refreshLeaseWait = 3 * time.Minute
)

type templateRefreshOptions struct {
	flags          builderFlags
	namespace      string
	classNamespace string
	keep           int
	soak           time.Duration
	missing        []string
	missingOnly    bool
	again          []string
	kubeadmPatches bool
	markers        string
	trigger        string
	tokenSecret    string
	location       string
}

func newTemplateRefreshCommand(conn *pve.Config) *cobra.Command {
	o := &templateRefreshOptions{}
	cmd := &cobra.Command{
		Use:   "refresh",
		Short: "Build the templates clusters run again, and delete the builds nothing needs",
		Long: `Build the templates clusters run again, and delete the builds nothing needs.

It runs in the management cluster, as the Job of the template refresh CronJob. It builds again
every node OS template the clusters' machines are cloned from, with the updates its node OS
published since. That is RKE2's and k3s's per node OS and kubeadm's per Kubernetes version and node
OS, plus RKE2's on the default node OS and every RKE2 and k3s template the pool holds. Each build is
a new template, tagged with when it was made. Clusters move to a build inside their maintenance
windows once it is --soak old. Of each template, the --keep newest builds stay, and so does any
older one that a cluster, or a machine being created, still clones from.

--location refreshes a further Proxmox VE's templates, for the clusters on it. A full run that has a
--trigger asks for one of each location.

One run of the first Proxmox VE goes at a time, held by a Lease in --namespace. How the run went is written to the
ConfigMap kubehenge-template-refresh there, which the interface shows.

The API token is read from --token-file or KUBEHENGE_PROXMOX_TOKEN.

Signed in and given no flag, it asks the interface for a refresh now, as its Rebuild all does, and the
controller runs it. With a flag, or when not signed in, it runs the refresh itself, as the CronJob does.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !flagGiven(cmd) {
				c, err := viaLogin(cmd)
				if err != nil {
					return err
				}
				if c != nil {
					return refreshViaInterface(cmd.Context(), c, cmd.OutOrStdout())
				}
			}
			return o.run(cmd, conn)
		},
	}
	o.flags.add(cmd)
	cmd.Flag("node").Annotations = nil
	locationFlag(cmd, &o.location)
	f := cmd.Flags()
	f.StringVar(&o.namespace, "namespace", os.Getenv("POD_NAMESPACE"), "namespace of the refresh's Lease and status (env POD_NAMESPACE)")
	f.StringVar(&o.classNamespace, "class-namespace", os.Getenv("POD_NAMESPACE"), "namespace of Kubehenge's ClusterClasses (env POD_NAMESPACE)")
	f.IntVar(&o.keep, "keep", provisioner.DefaultBuildsKept, "builds of each template kept beside those in use")
	f.DurationVar(&o.soak, "soak", provisioner.DefaultNodeImageSoak, "how old a build must be before clusters move to it, as the controller's --node-image-soak")
	f.StringArrayVar(&o.missing, "missing", nil, "a template to build if it has no build yet, such as rke2-almalinux-10 or kubeadm-v1.37.1-almalinux-10 (repeatable)")
	f.BoolVar(&o.kubeadmPatches, "kubeadm-patches", true, "also build the kubeadm template of the newest patch release of each Kubernetes minor version a kubeadm cluster runs, and of the next minor version")
	f.StringVar(&o.markers, "release-markers", provisioner.KubernetesReleaseMarkers, "where Kubernetes names its newest releases, as stable-1.<minor>.txt")
	f.StringArrayVar(&o.again, "again", nil, "a template to build once more though it has builds, as the controller asks when its newest build has an older kernel than the one before (repeatable)")
	f.BoolVar(&o.missingOnly, "missing-only", false, "build only the --missing and --again templates, and only the --missing ones without a build")
	f.StringVar(&o.trigger, "trigger", "", "what started the run, shown with its status")
	f.StringVar(&o.tokenSecret, "token-secret", "", "the Secret KUBEHENGE_PROXMOX_TOKEN comes from, named in the run's status when it is missing")
	return cmd
}

func (o *templateRefreshOptions) run(cmd *cobra.Command, conn *pve.Config) error {
	if o.namespace == "" || o.classNamespace == "" {
		return errors.New("--namespace and --class-namespace are required outside a pod")
	}
	if o.keep < 1 {
		return errors.New("--keep must be at least 1: the newest build of a template always stays")
	}
	missing, err := requestLines("--missing", o.missing)
	if err != nil {
		return err
	}
	again, err := requestLines("--again", o.again)
	if err != nil {
		return err
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("the management cluster's API: %w", err)
	}
	kube, err := managementKube(cfg)
	if err != nil {
		return err
	}
	status := &refreshStatus{kube: kube, namespace: o.namespace, location: o.location, out: cmd.ErrOrStderr()}
	o.askLocations(cmd.Context(), kube, status)
	if conn, err = o.connection(cmd, kube, conn); err != nil {
		return status.refused(cmd.Context(), o.trigger, err)
	}
	builder, err := o.flags.connect(cmd, conn)
	if err != nil {
		return status.refused(cmd.Context(), o.trigger, err)
	}
	builder.Log = status.logf
	refresh := &provisioner.TemplateRefresh{
		Patches:        o.patches(),
		Kube:           kube,
		Pool:           builder,
		ClassNamespace: o.classNamespace,
		Keep:           o.keep,
		Soak:           o.soak,
		Now:            time.Now,
		Log:            status.logf,
		Missing:        missing,
		Again:          again,
		Location:       o.location,
		MissingOnly:    o.missingOnly,
		Signatures:     releaseSignatures(cmd.Context()),
		Planned: func(lines []templates.Template) {
			names := make([]string, len(lines))
			for i := range lines {
				names[i] = lines[i].LineName
			}
			status.set(cmd.Context(), map[string]string{provisioner.RefreshLines: strings.Join(names, ", ")})
		},
	}
	run := func(ctx context.Context) error {
		status.set(ctx, map[string]string{
			provisioner.RefreshState:    "running",
			provisioner.RefreshStarted:  time.Now().UTC().Format(time.RFC3339),
			provisioner.RefreshFinished: "",
			provisioner.RefreshTrigger:  o.trigger,
			provisioner.RefreshLines:    "",
			provisioner.RefreshError:    "",
			provisioner.RefreshLog:      "",
		})
		runErr := refresh.Run(ctx)
		status.finished(context.WithoutCancel(ctx), o.trigger, runErr)
		if runErr != nil {
			return fmt.Errorf("refreshing the templates: %w", runErr)
		}
		return nil
	}
	return withRefreshLease(cmd.Context(), cfg, o.namespace, refreshLeaseName(o.location), run)
}

// askLocations runs before the first's build, so a first Proxmox VE that does not answer holds back no location.
func (o *templateRefreshOptions) askLocations(ctx context.Context, kube client.Client, status *refreshStatus) {
	if o.location != "" || o.missingOnly || o.trigger == "" {
		return
	}
	if err := provisioner.AskLocationRefreshes(ctx, kube, o.classNamespace, o.trigger, time.Now()); err != nil {
		_, _ = fmt.Fprintln(status.out, err)
	}
}

// connection is the Proxmox VE the run builds on: the first, or the location --location names.
func (o *templateRefreshOptions) connection(cmd *cobra.Command, kube client.Reader, first *pve.Config) (*pve.Config, error) {
	switch {
	case first.Token == "" && o.tokenSecret != "" && o.location != "":
		return nil, fmt.Errorf("no API token: namespace %s has no Secret %s with the key token. Setting up location %s with the template refresh on makes it",
			o.namespace, o.tokenSecret, o.location)
	case first.Token == "" && o.tokenSecret != "":
		return nil, fmt.Errorf(
			"no API token: namespace %s has no Secret %s with the key token. The management-cluster module makes it. Otherwise make it as the install guide describes, or switch the refresh off",
			o.namespace, o.tokenSecret)
	case o.location == "":
		return first, nil
	}
	// The Job holds the token in its environment and may not read Secrets.
	var token string
	if o.tokenSecret != "" || cmd.Flags().Changed("token-file") {
		token = first.Token
	}
	return connectLocation(cmd, kube, o.classNamespace, o.location, token)
}

func requestLines(flag string, keys []string) ([]templates.Request, error) {
	var out []templates.Request
	for _, key := range keys {
		req, err := provisioner.ParseRequestLine(key)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", flag, err)
		}
		out = append(out, req)
	}
	return out, nil
}

const releaseMarkerTimeout = 30 * time.Second

func (o *templateRefreshOptions) patches() func(context.Context, int) (string, bool, error) {
	if !o.kubeadmPatches {
		return nil
	}
	server := &provisioner.ChannelServer{HTTP: &http.Client{Timeout: releaseMarkerTimeout}}
	return func(ctx context.Context, minor int) (string, bool, error) {
		return server.NewestPatch(ctx, o.markers, minor)
	}
}

// refreshLeaseName is one Lease for each Proxmox VE, so that no two of them wait for each other.
func refreshLeaseName(location string) string {
	if location == "" {
		return provisioner.TemplateRefreshName
	}
	return provisioner.TemplateRefreshName + "-" + location
}

func withRefreshLease(ctx context.Context, cfg *rest.Config, namespace, name string, fn func(context.Context) error) error {
	clients, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return fmt.Errorf("the management cluster's API: %w", err)
	}
	identity, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("naming the refresh's Lease holder: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		runErr  error
		started = make(chan struct{})
		done    = make(chan struct{})
	)
	elector, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Lock: &resourcelock.LeaseLock{
			LeaseMeta:  metav1.ObjectMeta{Namespace: namespace, Name: name},
			Client:     clients.CoordinationV1(),
			LockConfig: resourcelock.ResourceLockConfig{Identity: identity},
		},
		LeaseDuration:   leaseDuration,
		RenewDeadline:   renewDeadline,
		RetryPeriod:     retryPeriod,
		ReleaseOnCancel: false,
		Name:            name,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(leading context.Context) {
				close(started)
				defer close(done)
				defer cancel()
				runErr = fn(leading)
			},
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		return fmt.Errorf("the refresh's Lease: %w", err)
	}
	go func() {
		select {
		case <-started:
		case <-time.After(refreshLeaseWait):
			cancel()
		case <-ctx.Done():
		}
	}()
	elector.Run(ctx)
	select {
	case <-started:
	default:
		return fmt.Errorf("another template refresh holds Lease %s/%s", namespace, name)
	}
	<-done
	leases := clients.CoordinationV1().Leases(namespace)
	releasing, stop := context.WithTimeout(context.WithoutCancel(ctx), renewDeadline)
	defer stop()
	if err := releaseRefreshLease(releasing, leases, name, identity); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "releasing the refresh's Lease")
	}
	return runErr
}

func releaseRefreshLease(ctx context.Context, leases coordinationv1client.LeaseInterface, name, identity string) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		lease, err := leases.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err //nolint:wrapcheck // wrapped below
		}
		if lease.Spec.HolderIdentity == nil || *lease.Spec.HolderIdentity != identity {
			return nil
		}
		now := metav1.NewMicroTime(time.Now())
		lease.Spec.HolderIdentity, lease.Spec.LeaseDurationSeconds = new(""), new(int32(1))
		lease.Spec.AcquireTime, lease.Spec.RenewTime = &now, &now
		_, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
		return err //nolint:wrapcheck // wrapped below
	})
	if err != nil {
		return fmt.Errorf("releasing Lease %s: %w", name, err)
	}
	return nil
}

type refreshStatus struct {
	kube      client.Client
	namespace string
	out       io.Writer
	location  string

	mu    sync.Mutex
	lines []string
}

func (s *refreshStatus) logf(format string, args ...any) {
	line := time.Now().UTC().Format(time.TimeOnly) + " " + fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintln(s.out, line)
	s.mu.Lock()
	s.lines = append(s.lines, line)
	if len(s.lines) > refreshLogLines {
		s.lines = s.lines[len(s.lines)-refreshLogLines:]
	}
	log := strings.Join(s.lines, "\n")
	s.mu.Unlock()
	s.set(context.Background(), map[string]string{provisioner.RefreshLog: log})
}

func (s *refreshStatus) set(ctx context.Context, data map[string]string) {
	keyed := map[string]string{}
	for key, value := range data {
		keyed[provisioner.LocationKey(key, s.location)] = value
	}
	patch, err := json.Marshal(map[string]any{"data": keyed})
	if err == nil {
		cm := &corev1.ConfigMap{Namespace: s.namespace, Name: provisioner.TemplateRefreshName}
		err = s.kube.Patch(ctx, cm, client.RawPatch(types.MergePatchType, patch))
	}
	if err != nil {
		_, _ = fmt.Fprintf(s.out, "writing the refresh's status: %v\n", err)
	}
}

func (s *refreshStatus) finished(ctx context.Context, trigger string, runErr error) {
	end := map[string]string{
		provisioner.RefreshState:    "succeeded",
		provisioner.RefreshFinished: time.Now().UTC().Format(time.RFC3339),
	}
	if runErr != nil {
		end[provisioner.RefreshState] = runFailed
		end[provisioner.RefreshError] = runErr.Error()
	}
	s.set(ctx, end)
	if runErr != nil {
		s.failed(ctx, trigger, runErr)
	}
}

const eventNoteMax = 1024

func (s *refreshStatus) failed(ctx context.Context, trigger string, why error) {
	now := metav1.Now()
	note := fmt.Sprintf("template build (%s) failed: %v", trigger, why)
	if len(note) > eventNoteMax {
		note = strings.ToValidUTF8(note[:eventNoteMax-3], "") + "..."
	}
	e := &corev1.Event{
		GenerateName: provisioner.TemplateRefreshName + "-", Namespace: s.namespace,
		InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "ConfigMap", Namespace: s.namespace, Name: provisioner.TemplateRefreshName},
		Type:           corev1.EventTypeWarning, Reason: "TemplateBuildFailed", Message: note,
		Source:         corev1.EventSource{Component: provisioner.TemplateRefreshName},
		FirstTimestamp: now, LastTimestamp: now, Count: 1,
	}
	if err := s.kube.Create(ctx, e); err != nil {
		_, _ = fmt.Fprintf(s.out, "recording the failure as an event: %v\n", err)
	}
}

func (s *refreshStatus) refused(ctx context.Context, trigger string, why error) error {
	now := time.Now().UTC().Format(time.RFC3339)
	s.set(ctx, map[string]string{
		provisioner.RefreshState:    runFailed,
		provisioner.RefreshStarted:  now,
		provisioner.RefreshFinished: now,
		provisioner.RefreshTrigger:  trigger,
		provisioner.RefreshLines:    "",
		provisioner.RefreshError:    why.Error(),
		provisioner.RefreshLog:      "",
	})
	s.failed(ctx, trigger, why)
	return fmt.Errorf("the template refresh cannot start: %w", why)
}
