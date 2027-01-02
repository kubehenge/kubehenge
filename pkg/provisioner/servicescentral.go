package provisioner

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	MetricsPort = 32382
	LogsPort    = 32383

	metricsReceiverPort = 9091
	prometheusPort      = 9090
	logsReceiverPort    = 3101
	centralDiskGiB      = 20

	sendersTLS     = "kubehenge-senders-tls"
	sendersVolume  = "senders-tls"
	sendersProxy   = "kube-rbac-proxy-senders"
	sendersRole    = "kubehenge-senders"
	sendersGroup   = "kubehenge:senders"
	metricsReceive = "/api/v1/write"
	logsReceive    = "/loki/api/v1/push"

	prometheusAccount = monitoringRelease + "-prometheus"
	prometheusClaim   = "prometheus-" + monitoringRelease + "-prometheus"
)

func senderProxy(image Image, listen, upstream int, path string) corev1.Container {
	c := lokiProxyContainer(image)
	c.Name = sendersProxy
	c.Args = []string{
		"--secure-listen-address=$(POD_IP):" + strconv.Itoa(listen),
		"--upstream=http://127.0.0.1:" + strconv.Itoa(upstream) + "/",
		"--allow-paths=" + path,
		"--client-ca-file=/etc/kube-rbac-proxy/ca.crt",
		"--tls-cert-file=/etc/kube-rbac-proxy/tls.crt",
		"--tls-private-key-file=/etc/kube-rbac-proxy/tls.key",
		"--tls-min-version=VersionTLS13",
	}
	c.VolumeMounts = []corev1.VolumeMount{{Name: sendersVolume, MountPath: "/etc/kube-rbac-proxy", ReadOnly: true}}
	return c
}

func sendersCertVolume() corev1.Volume {
	return corev1.Volume{Name: sendersVolume, Secret: &corev1.SecretVolumeSource{SecretName: sendersTLS}}
}

func senderAccess(name, path string) []any {
	role := sendersRole + "-" + name
	return []any{
		&rbacv1.ClusterRole{
			APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRole", Name: role,
			Rules: []rbacv1.PolicyRule{{NonResourceURLs: []string{path}, Verbs: []string{"create"}}},
		},
		&rbacv1.ClusterRoleBinding{
			APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRoleBinding", Name: role,
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
			Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.GroupKind, Name: sendersGroup}},
		},
	}
}

func senderService(namespace, name string, selector map[string]string, port, nodePort int32) *corev1.Service {
	return &corev1.Service{
		APIVersion: "v1", Kind: "Service", Name: name, Namespace: namespace,
		Spec: corev1.ServiceSpec{
			Type: corev1.ServiceTypeNodePort, Selector: selector,
			Ports: []corev1.ServicePort{{Port: port, TargetPort: intstr.FromInt32(port), NodePort: nodePort, Protocol: corev1.ProtocolTCP}},
		},
	}
}

func metricsReceiver(values, spec map[string]any, proxy Image) {
	spec["enableRemoteWriteReceiver"] = true
	spec["containers"] = []any{senderProxy(proxy, metricsReceiverPort, prometheusPort, metricsReceive)}
	spec["volumes"] = []any{sendersCertVolume()}
	manifests, _ := values["extraManifests"].([]any)
	manifests = append(manifests,
		senderService(MonitoringNamespace, sendersRole, map[string]string{appName: prometheus}, metricsReceiverPort, MetricsPort),
		&rbacv1.ClusterRoleBinding{
			APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRoleBinding", Name: sendersRole + "-prometheus",
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "system:auth-delegator"},
			Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: prometheusAccount, Namespace: MonitoringNamespace}},
		},
	)
	values["extraManifests"] = append(manifests, senderAccess("metrics", metricsReceive)...)
}

func logsReceiverManifests() []any {
	selector := map[string]string{appName: lokiRelease, appComponent: "single-binary"}
	return append(senderAccess("logs", logsReceive), senderService(logsNamespace, sendersRole, selector, logsReceiverPort, LogsPort))
}

func logsReceiverIngress() networkingv1.NetworkPolicyIngressRule {
	tcp := corev1.ProtocolTCP
	return networkingv1.NetworkPolicyIngressRule{
		Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: new(intstr.FromInt32(logsReceiverPort))}},
	}
}

type centralStore struct {
	namespace, app, claim string
}

var (
	centralMetrics = centralStore{namespace: MonitoringNamespace, app: prometheus, claim: prometheusClaim}
	centralLogs    = centralStore{namespace: logsNamespace, app: lokiRelease, claim: lokiStorage}
)

func (s centralStore) offer(ctx context.Context, workload remote, ca *meshCA, record *ServicesRecord) (string, error) {
	ns := &corev1.Namespace{Name: s.namespace}
	if err := workload.client.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", fmt.Errorf("creating the %s namespace: %w", s.namespace, err)
	}
	cert := registryCert(record)
	cert.secret, cert.commonName = sendersTLS, sendersRole
	secret := &corev1.Secret{Namespace: s.namespace, Name: sendersTLS}
	_, err := controllerutil.CreateOrUpdate(ctx, workload.client, secret, func() error {
		return ca.keep(secret, &cert, time.Now())
	})
	if err != nil {
		return "", fmt.Errorf("writing Secret %s/%s: %w", s.namespace, sendersTLS, err)
	}
	return s.state(ctx, workload)
}

func (s centralStore) state(ctx context.Context, workload remote) (string, error) {
	pods := &corev1.PodList{}
	if err := workload.client.List(ctx, pods, client.InNamespace(s.namespace), client.MatchingLabels{appName: s.app}); err != nil {
		return "", fmt.Errorf("listing the pods of %s: %w", s.app, err)
	}
	receives := func(p corev1.Pod) bool {
		return slices.ContainsFunc(p.Spec.Containers, func(c corev1.Container) bool { return c.Name == sendersProxy }) &&
			slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
				return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
			})
	}
	i := slices.IndexFunc(pods.Items, receives)
	if i < 0 {
		return ServicesSettingUp, nil
	}
	full, err := podDiskFull(ctx, workload.config, &pods.Items[i], s.claimOf(&pods.Items[i]))
	if err != nil || !full {
		return ServicesReady, err
	}
	return ServicesFull, nil
}

func (s centralStore) claimOf(p *corev1.Pod) string {
	for _, v := range p.Spec.Volumes {
		if c := v.PersistentVolumeClaim; c != nil && strings.HasPrefix(c.ClaimName, s.claim) {
			return c.ClaimName
		}
	}
	return s.claim
}

func (ca *meshCA) keep(s *corev1.Secret, c *meshCert, now time.Time) error {
	if ca.current(s, c, now) {
		return nil
	}
	certPEM, keyPEM, err := ca.issue(c, now)
	if err != nil {
		return err
	}
	s.Data = map[string][]byte{meshCAKey: ca.certPEM, corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM}
	return nil
}
