package provisioner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	registryNamespace   = "kubehenge-services"
	registryApp         = "registry"
	registryEnvSecret   = "registry-env"
	registryContainer   = 5000
	registryUser        = 65532
	registryHashKey     = "kubehenge.dev/config"
	registryConfigDir   = "/etc/zot/"
	registryStoreDir    = "/var/lib/registry"
	registryFullPercent = 5
	registryGiBShift    = 30
	registryStoreVolume = "store"
	registryReadAction  = "read"
	ghcrRegistry        = "ghcr.io"
	registryUnpulled    = "720h"
	repositoriesKey     = "repositories"
	ownRepositories     = "local/**"

	ServicesPushUser    = "push"
	ServicesPasswordKey = "password"
	servicesCAKeyKey    = "ca.key"
	servicesHTPasswdKey = "htpasswd"
)

var registryUpstreams = map[string]string{
	"docker.io": "https://index.docker.io", "quay.io": "https://quay.io", ghcrRegistry: "https://ghcr.io",
	"registry.k8s.io": "https://registry.k8s.io", "gcr.io": "https://gcr.io", "public.ecr.aws": "https://public.ecr.aws",
}

func (r *Reconciler) reconcileServices(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) (bool, error) {
	host, set, err := ServicesOf(cluster)
	if err != nil || !set {
		return false, err
	}
	clusters := &clusterv1.ClusterList{}
	if err = r.Client.List(ctx, clusters); err != nil {
		return false, fmt.Errorf("listing the clusters: %w", err)
	}
	if holder := ServicesHolder(clusters.Items, r.ClassNamespace); holder != nil && client.ObjectKeyFromObject(holder) != client.ObjectKeyFromObject(cluster) {
		message := "Cluster " + client.ObjectKeyFromObject(holder).String() + " is the services cluster, and there is only one. This one runs no shared services"
		return false, r.markServices(ctx, cluster, metav1.ConditionFalse, "AnotherServicesCluster", message)
	}
	address := cluster.Spec.ControlPlaneEndpoint.Host
	if address == "" {
		return true, nil
	}
	ca, secret, err := r.servicesSecret(ctx)
	if err != nil {
		return false, err
	}
	own, err := addressesOf(cluster)
	if err != nil {
		return false, err
	}
	record := ServicesRecord{
		Cluster: client.ObjectKeyFromObject(cluster), Address: address, Hostname: host.Hostname, Segment: own.segment,
		CA: string(ca.certPEM), State: ServicesSettingUp,
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil {
		return false, err
	}
	if found {
		err = r.settleRegistry(ctx, cluster, workload, &record, &host, ca, secret, addons)
	}
	if err != nil {
		r.Remotes.forget(cluster)
	}
	before, _, rerr := ReadServices(ctx, liveOr(r.Reader, r.Client), r.ClassNamespace)
	if rerr != nil {
		return false, errors.Join(err, rerr)
	}
	// A registry that was up keeps its state through a look that fails, and the other services are settled all the same.
	held := (err != nil || !found) && registryChecked(cluster)
	switch {
	case held:
		record.State, record.Message = before.State, before.Message
	case err != nil:
		record.State, record.Message = ServicesSettingUp, err.Error()
	}
	record.keepOffered(&before)
	if cerr := r.offerCentral(ctx, cluster, &record, &host, ca, addons); cerr != nil && err == nil {
		r.Remotes.forget(cluster)
		err = cerr
	}
	if werr := r.WriteServicesRecord(ctx, &record); werr != nil {
		return false, werr
	}
	if held {
		return !found, err
	}
	if merr := r.markServicesState(ctx, cluster, &record); merr != nil {
		return false, merr
	}
	return slices.Contains([]string{record.State, record.Metrics, record.Logs}, ServicesSettingUp), err
}

func (r *Reconciler) settleRegistry(ctx context.Context, cluster *clusterv1.Cluster, workload remote, record *ServicesRecord,
	host *ServicesHost, ca *meshCA, secret *corev1.Secret, addons *Addons,
) error {
	if !host.Registry.Enabled {
		record.State = ServicesOff
		return removeRegistry(ctx, workload.client)
	}
	err := r.applyRegistry(ctx, cluster, workload.client, record, host, ca, secret, addons)
	if err == nil {
		record.State, record.Message, err = registryState(ctx, workload)
	}
	return err
}

func (s *ServicesRecord) keepOffered(before *ServicesRecord) {
	if before.Cluster == s.Cluster {
		s.Metrics, s.Logs = before.Metrics, before.Logs
	}
}

// A service is offered once its certificate is written, and stays offered while the cluster does not answer.
func (r *Reconciler) offerCentral(ctx context.Context, cluster *clusterv1.Cluster, record *ServicesRecord, host *ServicesHost,
	ca *meshCA, addons *Addons,
) error {
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range []struct {
		store centralStore
		on    bool
		state *string
	}{
		{centralMetrics, host.Metrics && addons.Monitoring.Enabled, &record.Metrics},
		{centralLogs, host.Logs && addons.logsOn(), &record.Logs},
	} {
		switch {
		case !s.on:
			*s.state = ""
		case found:
			state, err := s.store.offer(ctx, workload, ca, record)
			if state != "" {
				*s.state = state
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func registryChecked(cluster *clusterv1.Cluster) bool {
	have := meta.FindStatusCondition(cluster.Status.Conditions, ServicesCondition)
	return have != nil && (have.Reason == "Ready" || have.Reason == "RegistryFull")
}

func (r *Reconciler) markServicesState(ctx context.Context, cluster *clusterv1.Cluster, record *ServicesRecord) error {
	if record.State == ServicesOff && (record.Metrics == ServicesReady || record.Logs == ServicesReady) {
		return r.markServices(ctx, cluster, metav1.ConditionTrue, "Ready", "the shared services answer")
	}
	switch record.State {
	case ServicesReady:
		return r.markServices(ctx, cluster, metav1.ConditionTrue, "Ready", "the registry answers at "+record.Registry())
	case ServicesFull:
		return r.markServices(ctx, cluster, metav1.ConditionFalse, "RegistryFull", record.Message)
	case ServicesOff:
		return r.markServices(ctx, cluster, metav1.ConditionFalse, "RegistryOff", "the registry is switched off. Its volume is kept")
	}
	message := record.Message
	if message == "" {
		message = "the registry is being set up"
	}
	return r.markServices(ctx, cluster, metav1.ConditionFalse, "SettingUp", message)
}

func (r *Reconciler) markServices(ctx context.Context, cluster *clusterv1.Cluster, status metav1.ConditionStatus, reason, message string) error {
	cond := &metav1.Condition{Status: status, Reason: reason, Message: message}
	have := meta.FindStatusCondition(cluster.Status.Conditions, ServicesCondition)
	if have != nil && have.Status == status && have.Reason == reason && have.Message == message {
		return nil
	}
	before, err := markCluster(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(cluster), ServicesCondition, cond)
	if err != nil {
		return fmt.Errorf("marking the shared services: %w", err)
	}
	if r.Events != nil && newlyMarked(before, cond) {
		kind := corev1.EventTypeNormal
		if reason == "RegistryFull" || reason == "AnotherServicesCluster" {
			kind = corev1.EventTypeWarning
		}
		r.Events.Eventf(cluster, nil, kind, reason, "SetUpServices", "%s", message)
	}
	return nil
}

func (r *Reconciler) WriteServicesRecord(ctx context.Context, record *ServicesRecord) error {
	key, data := client.ObjectKey{Namespace: r.ClassNamespace, Name: ServicesName}, record.data()
	cm := &corev1.ConfigMap{}
	err := liveOr(r.Reader, r.Client).Get(ctx, key, cm)
	switch {
	case apierrors.IsNotFound(err):
		err = r.Client.Create(ctx, &corev1.ConfigMap{Namespace: key.Namespace, Name: key.Name, Data: data})
	case err == nil && !maps.Equal(cm.Data, data):
		cm.Data = data
		err = r.Client.Update(ctx, cm)
	}
	if err != nil {
		return fmt.Errorf("writing the services record: %w", err)
	}
	return nil
}

func (r *Reconciler) servicesSecret(ctx context.Context) (*meshCA, *corev1.Secret, error) {
	key := client.ObjectKey{Namespace: r.ClassNamespace, Name: ServicesName}
	s := &corev1.Secret{}
	err := r.Client.Get(ctx, key, s)
	if apierrors.IsNotFound(err) {
		if s, err = newServicesSecret(key, time.Now()); err != nil {
			return nil, nil, err
		}
		if err = r.Client.Create(ctx, s); apierrors.IsAlreadyExists(err) {
			s = &corev1.Secret{}
			err = liveOr(r.Reader, r.Client).Get(ctx, key, s)
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("keeping the services CA: %w", err)
	}
	ca, err := parseNamedCA("shared services' CA", s.Data[meshCAKey], s.Data[servicesCAKeyKey])
	return ca, s, err
}

func newServicesSecret(key client.ObjectKey, now time.Time) (*corev1.Secret, error) {
	certPEM, keyPEM, err := newCA("Kubehenge shared services CA", now)
	if err != nil {
		return nil, err
	}
	password := rand.Text()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, fmt.Errorf("hashing the push password: %w", err)
	}
	return &corev1.Secret{
		Namespace: key.Namespace, Name: key.Name,
		Data: map[string][]byte{
			meshCAKey: certPEM, servicesCAKeyKey: keyPEM, ServicesPasswordKey: []byte(password),
			servicesHTPasswdKey: []byte(ServicesPushUser + ":" + string(hash) + "\n"),
		},
	}, nil
}

func registryCert(record *ServicesRecord) meshCert {
	cert := meshCert{secret: registryApp, commonName: registryApp, usage: x509.ExtKeyUsageServerAuth}
	cert.ips = []net.IP{net.ParseIP(record.Address)}
	if record.Hostname != "" {
		cert.dns = []string{record.Hostname}
	}
	return cert
}

func (r *Reconciler) applyRegistry(ctx context.Context, cluster *clusterv1.Cluster, workload client.Client, record *ServicesRecord,
	host *ServicesHost, ca *meshCA, kept *corev1.Secret, addons *Addons,
) error {
	ns := &corev1.Namespace{Name: registryNamespace}
	if _, err := controllerutil.CreateOrUpdate(ctx, workload, ns, func() error { return nil }); err != nil {
		return fmt.Errorf("creating the namespace %s: %w", registryNamespace, err)
	}
	mirrors, _, err := optionalVariable[[]RegistryMirror](cluster, registryMirrorsVariable)
	if err != nil {
		return err
	}
	bundle, err := registryTrust(cluster, mirrors)
	if err != nil {
		return err
	}
	config, err := registryConfig(mirrors)
	if err != nil {
		return err
	}
	env := registryEnv(addons.viaProxy, bundle)
	secret := &corev1.Secret{Namespace: registryNamespace, Name: registryApp}
	_, err = controllerutil.CreateOrUpdate(ctx, workload, secret, func() error {
		cert := registryCert(record)
		if !ca.current(secret, &cert, time.Now()) {
			certPEM, keyPEM, issueErr := ca.issue(&cert, time.Now())
			if issueErr != nil {
				return issueErr
			}
			secret.Data = map[string][]byte{meshCAKey: ca.certPEM, corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM}
		}
		secret.Data["config.json"] = config
		secret.Data[servicesHTPasswdKey] = kept.Data[servicesHTPasswdKey]
		secret.Data["bundle.crt"] = []byte(bundle)
		return nil
	})
	if err != nil {
		return fmt.Errorf("writing the registry's settings: %w", err)
	}
	envSecret := &corev1.Secret{Namespace: registryNamespace, Name: registryEnvSecret}
	if _, err := controllerutil.CreateOrUpdate(ctx, workload, envSecret, func() error { envSecret.Data = env; return nil }); err != nil {
		return fmt.Errorf("writing the registry's environment: %w", err)
	}
	if err := applyRegistryVolume(ctx, workload, host.Registry.GiB()); err != nil {
		return err
	}
	return applyRegistryPods(ctx, workload, r.Charts.Registry.String(), registryHash(secret.Data, env))
}

func registryHash(data ...map[string][]byte) string {
	h := sha256.New()
	for _, m := range data {
		for _, key := range slices.Sorted(maps.Keys(m)) {
			h.Write([]byte(key))
			h.Write(m[key])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func registryTrust(cluster *clusterv1.Cluster, mirrors []RegistryMirror) (string, error) {
	var bundles []string
	for _, name := range []string{trustedCAsVariable, SiteCAsVariable} {
		cas, _, err := optionalVariable[[]string](cluster, name)
		if err != nil {
			return "", err
		}
		bundles = append(bundles, cas...)
	}
	for _, m := range mirrors {
		if m.CABundle != "" {
			bundles = append(bundles, m.CABundle)
		}
	}
	return strings.Join(bundles, "\n"), nil
}

func registryEnv(proxy egressEnv, bundle string) map[string][]byte {
	env := map[string][]byte{}
	if bundle != "" {
		env["SSL_CERT_FILE"] = []byte(registryConfigDir + "bundle.crt")
	}
	if !proxy.on() {
		return env
	}
	userinfo := ""
	if proxy.auth != nil {
		userinfo = proxy.auth.userinfo
	}
	env[httpProxyVar] = []byte(withUserinfo(proxy.url, userinfo))
	env[httpsProxyVar] = []byte(withUserinfo(proxy.https(), userinfo))
	env[noProxyVar] = []byte(proxy.exceptions())
	return env
}

func registrySync(address, prefix, host string) map[string]any {
	content := map[string]any{prefixKey: "**", "destination": "/" + host}
	if prefix != "" {
		content[prefixKey], content["stripPrefix"] = prefix+"/**", true
	}
	verified := strings.HasPrefix(address, "https:")
	return map[string]any{
		// zot refuses to start with a stream from an upstream it does not verify
		"urls": []string{address}, "onDemand": true, "tlsVerify": verified, "stream": verified,
		"manifestCheckTimeout": "10s", "content": []any{content},
	}
}

// zot's own default deletes every untagged image an hour after it arrives, and nodes pull by digest.
func registryRetention() map[string]any {
	unpulled := map[string]any{"pulledWithin": registryUnpulled}
	return map[string]any{"policies": []any{
		map[string]any{repositoriesKey: []string{ownRepositories}, "deleteUntagged": false},
		map[string]any{
			repositoriesKey: []string{"**"}, "keepUntagged": unpulled,
			"keepTags": []any{map[string]any{"patterns": []string{".*"}, "pulledWithin": registryUnpulled}},
		},
	}}
}

func registryConfig(mirrors []RegistryMirror) ([]byte, error) {
	var upstreams []any
	for _, host := range slices.Sorted(maps.Keys(registryUpstreams)) {
		for _, m := range mirrors {
			if m.Registry != host {
				continue
			}
			for _, endpoint := range m.Endpoints {
				u, err := url.Parse(endpoint)
				if err != nil {
					return nil, fmt.Errorf("reading the mirror of %s: %w", host, err)
				}
				prefix := strings.Trim(strings.TrimPrefix(strings.TrimSuffix(u.Path, "/"), "/v2"), "/")
				upstreams = append(upstreams, registrySync(u.Scheme+"://"+u.Host, prefix, host))
			}
		}
		upstreams = append(upstreams, registrySync(registryUpstreams[host], "", host))
	}
	read, write := []string{registryReadAction}, []string{registryReadAction, "create", "update", "delete"}
	config, err := json.Marshal(map[string]any{
		"distSpecVersion": "1.1.1",
		"storage":         map[string]any{"rootDirectory": registryStoreDir, "retention": registryRetention()},
		schemeHTTP: map[string]any{
			addressKey: "0.0.0.0", "port": strconv.Itoa(registryContainer), "compat": []string{"docker2s2"},
			"tls":  map[string]any{"cert": registryConfigDir + corev1.TLSCertKey, "key": registryConfigDir + corev1.TLSPrivateKeyKey},
			"auth": map[string]any{"htpasswd": map[string]any{"path": registryConfigDir + servicesHTPasswdKey}},
			"accessControl": map[string]any{repositoriesKey: map[string]any{
				"**": map[string]any{"anonymousPolicy": read, "defaultPolicy": read},
				ownRepositories: map[string]any{
					"anonymousPolicy": read, "defaultPolicy": read,
					"policies": []any{map[string]any{"users": []string{ServicesPushUser}, "actions": write}},
				},
			}},
		},
		"log":        map[string]any{"level": "info"},
		"extensions": map[string]any{"sync": map[string]any{"enable": true, "registries": upstreams}},
	})
	if err != nil {
		return nil, fmt.Errorf("writing the registry's settings: %w", err)
	}
	return config, nil
}

func applyRegistryVolume(ctx context.Context, workload client.Client, sizeGiB int) error {
	claim := &corev1.PersistentVolumeClaim{Namespace: registryNamespace, Name: registryApp}
	want := *resource.NewQuantity(int64(sizeGiB)<<registryGiBShift, resource.BinarySI)
	_, err := controllerutil.CreateOrUpdate(ctx, workload, claim, func() error {
		if claim.CreationTimestamp.IsZero() {
			claim.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
		}
		if have := claim.Spec.Resources.Requests[corev1.ResourceStorage]; want.Cmp(have) > 0 {
			claim.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: want}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying the registry's volume: %w", err)
	}
	return nil
}

func applyRegistryPods(ctx context.Context, workload client.Client, image, hash string) error {
	labels := map[string]string{"app.kubernetes.io/name": registryApp}
	deployment := &appsv1.Deployment{Namespace: registryNamespace, Name: registryApp}
	_, err := controllerutil.CreateOrUpdate(ctx, workload, deployment, func() error {
		deployment.Spec.Replicas = new(int32(1))
		deployment.Spec.Selector = &metav1.LabelSelector{MatchLabels: labels}
		deployment.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
		deployment.Spec.Template.ObjectMeta = metav1.ObjectMeta{Labels: labels, Annotations: map[string]string{registryHashKey: hash}}
		deployment.Spec.Template.Spec = registryPod(image)
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying the registry: %w", err)
	}
	service := &corev1.Service{Namespace: registryNamespace, Name: registryApp}
	_, err = controllerutil.CreateOrUpdate(ctx, workload, service, func() error {
		service.Spec.Type, service.Spec.Selector = corev1.ServiceTypeNodePort, labels
		service.Spec.Ports = []corev1.ServicePort{{
			Port: registryContainer, TargetPort: intstr.FromInt32(registryContainer), NodePort: RegistryPort, Protocol: corev1.ProtocolTCP,
		}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying the registry's port: %w", err)
	}
	return nil
}

func registryPod(image string) corev1.PodSpec {
	return corev1.PodSpec{
		AutomountServiceAccountToken: new(false),
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: new(true), RunAsUser: new(int64(registryUser)), FSGroup: new(int64(registryUser)),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Containers: []corev1.Container{{
			Name: registryApp, Image: image, Args: []string{"serve", registryConfigDir + "config.json"},
			EnvFrom:        []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{Name: registryEnvSecret}}},
			Ports:          []corev1.ContainerPort{{ContainerPort: registryContainer}},
			ReadinessProbe: &corev1.Probe{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(registryContainer)}},
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
				Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("768Mi")},
			},
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "config", MountPath: registryConfigDir, ReadOnly: true},
				{Name: registryStoreVolume, MountPath: registryStoreDir},
				{Name: "tmp", MountPath: "/tmp"},
			},
		}},
		Volumes: []corev1.Volume{
			{Name: "config", Secret: &corev1.SecretVolumeSource{SecretName: registryApp}},
			{Name: registryStoreVolume, PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: registryApp}},
			{Name: "tmp", EmptyDir: &corev1.EmptyDirVolumeSource{}},
		},
	}
}

func removeRegistry(ctx context.Context, workload client.Client) error {
	for _, o := range []client.Object{&appsv1.Deployment{}, &corev1.Service{}} {
		o.SetNamespace(registryNamespace)
		o.SetName(registryApp)
		if err := workload.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("removing the registry: %w", err)
		}
	}
	return nil
}

func registryState(ctx context.Context, workload remote) (string, string, error) {
	deployment := &appsv1.Deployment{}
	if err := workload.client.Get(ctx, client.ObjectKey{Namespace: registryNamespace, Name: registryApp}, deployment); err != nil {
		return ServicesSettingUp, "", fmt.Errorf("reading the registry: %w", err)
	}
	full, err := registryFull(ctx, workload.client, workload.config)
	switch {
	case err != nil:
		return ServicesSettingUp, "", err
	case full:
		return ServicesFull, "the registry's disk is full, so pushes fail and nothing new is cached. Give the registry a larger disk", nil
	case deployment.Status.AvailableReplicas == 0:
		return ServicesSettingUp, "", nil
	}
	return ServicesReady, "", nil
}

func registryFull(ctx context.Context, workload client.Client, config *rest.Config) (bool, error) {
	if config == nil {
		return false, nil
	}
	pods := &corev1.PodList{}
	if err := workload.List(ctx, pods, client.InNamespace(registryNamespace)); err != nil {
		return false, fmt.Errorf("listing the registry's pods: %w", err)
	}
	i := slices.IndexFunc(pods.Items, func(p corev1.Pod) bool { return p.Status.Phase == corev1.PodRunning })
	if i < 0 {
		return false, nil
	}
	return podDiskFull(ctx, config, &pods.Items[i], registryApp)
}

func podDiskFull(ctx context.Context, config *rest.Config, pod *corev1.Pod, claim string) (bool, error) {
	if config == nil {
		return false, nil
	}
	cs, err := kubernetes.NewForConfig(config)
	if err != nil {
		return false, fmt.Errorf("reaching the services cluster: %w", err)
	}
	summary, err := cs.CoreV1().RESTClient().Get().Resource("nodes").Name(pod.Spec.NodeName).
		SubResource("proxy").Suffix("stats", "summary").DoRaw(ctx)
	if err != nil {
		return false, fmt.Errorf("reading the disk of %s: %w", claim, err)
	}
	return volumeFull(summary, pod.Namespace, claim)
}

type kubeletSummary struct {
	Pods []kubeletPod `json:"pods"`
}

type kubeletPod struct {
	Volume []kubeletVolume `json:"volume"`
}

type kubeletVolume struct {
	AvailableBytes int64        `json:"availableBytes"`
	CapacityBytes  int64        `json:"capacityBytes"`
	Claim          kubeletClaim `json:"pvcRef"`
}

type kubeletClaim struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

func volumeFull(summary []byte, namespace, claim string) (bool, error) {
	var s kubeletSummary
	if err := json.Unmarshal(summary, &s); err != nil {
		return false, fmt.Errorf("reading the kubelet's summary: %w", err)
	}
	for _, p := range s.Pods {
		for _, v := range p.Volume {
			if v.Claim.Namespace == namespace && v.Claim.Name == claim {
				const whole = 100
				return v.CapacityBytes > 0 && v.AvailableBytes*whole < v.CapacityBytes*registryFullPercent, nil
			}
		}
	}
	return false, nil
}
