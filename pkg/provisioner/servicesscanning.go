package provisioner

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	ScanningPort = 32384

	scannerApp           = "trivy"
	scannerEnvSecret     = "trivy-env"
	scannerCacheDir      = "/var/lib/trivy"
	scannerPort          = 4954
	scannerProxyPort     = 4955
	scannerCacheGiB      = 5
	scannerProxyService  = "https:trivy:4955"
	servicesScanTokenKey = "scanning.token"
)

// offerScanner runs the scanner's server other clusters share. Like the other services, it stays offered
// while the cluster does not answer.
func (r *Reconciler) offerScanner(ctx context.Context, cluster *clusterv1.Cluster, record *ServicesRecord, host *ServicesHost,
	ca *meshCA, kept *corev1.Secret, addons *Addons,
) error {
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil {
		return err
	}
	if !host.Scanning {
		if record.Scanning == "" || !found {
			return nil
		}
		if err := removeScanner(ctx, workload.client); err != nil {
			return err
		}
		record.Scanning = ""
		return nil
	}
	if !found {
		return nil
	}
	token, err := r.scannerToken(ctx, kept)
	if err != nil {
		return err
	}
	if err := r.applyScanner(ctx, cluster, workload.client, record, ca, token, addons); err != nil {
		return err
	}
	deployment := &appsv1.Deployment{}
	if err := workload.client.Get(ctx, client.ObjectKey{Namespace: registryNamespace, Name: scannerApp}, deployment); err != nil {
		return fmt.Errorf("reading %s: %w", scannerApp, err)
	}
	record.Scanning = ServicesReady
	if deployment.Status.AvailableReplicas == 0 {
		record.Scanning = ServicesSettingUp
	}
	return nil
}

func (r *Reconciler) scannerToken(ctx context.Context, kept *corev1.Secret) ([]byte, error) {
	if token := kept.Data[servicesScanTokenKey]; len(token) > 0 {
		return token, nil
	}
	kept.Data[servicesScanTokenKey] = []byte(rand.Text())
	if err := r.Client.Update(ctx, kept); err != nil {
		return nil, fmt.Errorf("keeping the scanner's token: %w", err)
	}
	return kept.Data[servicesScanTokenKey], nil
}

func (r *Reconciler) applyScanner(ctx context.Context, cluster *clusterv1.Cluster, workload client.Client, record *ServicesRecord,
	ca *meshCA, token []byte, addons *Addons,
) error {
	mirrors, _, err := optionalVariable[[]RegistryMirror](cluster, registryMirrorsVariable)
	if err != nil {
		return err
	}
	bundle, err := registryTrust(cluster, mirrors)
	if err != nil {
		return err
	}
	ns := &corev1.Namespace{Name: registryNamespace}
	if _, err := controllerutil.CreateOrUpdate(ctx, workload, ns, func() error { return nil }); err != nil {
		return fmt.Errorf("creating the %s namespace: %w", registryNamespace, err)
	}
	secret := &corev1.Secret{Namespace: registryNamespace, Name: scannerApp}
	if _, err := controllerutil.CreateOrUpdate(ctx, workload, secret, func() error {
		cert := serviceCert(record, scannerApp)
		if !ca.current(secret, &cert, time.Now()) {
			certPEM, keyPEM, issueErr := ca.issue(&cert, time.Now())
			if issueErr != nil {
				return issueErr
			}
			secret.Data = map[string][]byte{meshCAKey: ca.certPEM, corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM}
		}
		secret.Data["bundle.crt"] = []byte(bundle)
		return nil
	}); err != nil {
		return fmt.Errorf("writing the scanner's certificate: %w", err)
	}
	env := registryEnv(addons.viaProxy, "")
	env["TRIVY_TOKEN"] = token
	envSecret := &corev1.Secret{Namespace: registryNamespace, Name: scannerEnvSecret}
	if _, err := controllerutil.CreateOrUpdate(ctx, workload, envSecret, func() error { envSecret.Data = env; return nil }); err != nil {
		return fmt.Errorf("writing the scanner's environment: %w", err)
	}
	if err := applyServiceVolume(ctx, workload, scannerApp, scannerCacheGiB); err != nil {
		return err
	}
	pod := scannerPod(r.Charts.TrivyImage, r.Charts.KubeRBACProxy, mirrors)
	if err := applyServiceDeployment(ctx, workload, scannerApp, registryHash(secret.Data, env), &pod); err != nil {
		return err
	}
	return applyServicePort(ctx, workload, scannerApp, scannerProxyPort, ScanningPort)
}

func scannerPod(image, proxy Image, mirrors []RegistryMirror) corev1.PodSpec {
	pod := servicePod(scannerApp, scannerProxyPort)
	// The proxy reads its cluster's address from the service account, and grants nothing with it.
	pod.AutomountServiceAccountToken = new(true)
	server := &pod.Containers[0]
	server.Image = image.String()
	server.Args = []string{
		"server", "--listen", "127.0.0.1:" + strconv.Itoa(scannerPort), "--cache-dir", scannerCacheDir,
	}
	repository := vulnerabilityDB
	registry, path, _ := strings.Cut(vulnerabilityDB, "/")
	if prefix, plain, ok := mirrorServing(mirrors, registry); ok {
		repository = prefix + "/" + path
		if plain {
			server.Args = append(server.Args, "--insecure")
		}
	}
	server.Args = append(server.Args, "--db-repository", repository)
	server.Ports = nil
	server.EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{Name: scannerEnvSecret}}}
	server.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("512Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1536Mi")},
	}
	server.ReadinessProbe = &corev1.Probe{HTTPGet: &corev1.HTTPGetAction{
		Scheme: corev1.URISchemeHTTPS, Path: "/healthz", Port: intstr.FromInt32(scannerProxyPort),
	}}
	server.VolumeMounts = append(server.VolumeMounts,
		corev1.VolumeMount{Name: "config", MountPath: scanningTrustFile, SubPath: "bundle.crt", ReadOnly: true},
		corev1.VolumeMount{Name: registryStoreVolume, MountPath: scannerCacheDir})
	front := lokiProxyContainer(proxy)
	front.Args = proxyArgs("--secure-listen-address=$(POD_IP):"+strconv.Itoa(scannerProxyPort), plainUpstream(strconv.Itoa(scannerPort)),
		"--ignore-paths=/twirp/*/*,/version,/healthz")
	front.VolumeMounts = []corev1.VolumeMount{{Name: "config", MountPath: proxyCertDir, ReadOnly: true}}
	pod.Containers = append(pod.Containers, front)
	return pod
}

func removeScanner(ctx context.Context, workload client.Client) error {
	if err := removeService(ctx, workload, scannerApp, &appsv1.Deployment{}, &corev1.Service{}, &corev1.Secret{}, &corev1.PersistentVolumeClaim{}); err != nil {
		return err
	}
	return removeService(ctx, workload, scannerEnvSecret, &corev1.Secret{})
}
