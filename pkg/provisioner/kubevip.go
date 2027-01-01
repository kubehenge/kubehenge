package provisioner

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	bgpPurpose         = "bgp"
	kubeVipManifestKey = "kube-vip.yaml"
	bgpPeerSecret      = "kubehenge-bgp" //nolint:gosec // a Secret's name, not a credential
	kubeVipAdminConf   = "/etc/kubernetes/admin.conf"
	kubeVipKubeconfig  = "kubeconfig"
	capNetAdmin        = "NET_ADMIN"
)

func KubeVipSecretName(cluster string) string {
	return cluster + "-kube-vip"
}

func kubeVipHostKubeconfig(d templates.Distribution) string {
	switch d {
	case templates.RKE2:
		return "/etc/rancher/rke2/rke2.yaml"
	case templates.K3s:
		return "/etc/rancher/k3s/k3s.yaml"
	case templates.Kubeadm, templates.Talos:
		return kubeVipAdminConf
	}
	return kubeVipAdminConf
}

func KubeVipStaticPod(image, hostKubeconfig, endpoint string, bgp *BGP, families []string, password string) ([]byte, error) {
	peers := make([]string, 0, len(bgp.Peers))
	for _, p := range bgp.Peers {
		address := p.Address
		if strings.Contains(address, ":") {
			address = "[" + address + "]"
		}
		peers = append(peers, address+":"+strconv.FormatUint(uint64(p.ASN), 10)+":"+password+":false")
	}
	env := []corev1.EnvVar{
		{Name: "address", Value: endpoint},
		{Name: "port", Value: "6443"},
		{Name: "vip_arp", Value: falseText},
		{Name: "bgp_enable", Value: trueText},
		kubeVipRouterID(bgp, families),
		{Name: "bgp_as", Value: strconv.FormatUint(uint64(bgp.ASN), 10)},
		{Name: "bgp_peers", Value: strings.Join(peers, ",")},
		{Name: "cp_enable", Value: trueText},
		{Name: "cp_namespace", Value: metav1.NamespaceSystem},
		{Name: "svc_enable", Value: falseText},
		{Name: "prometheus_server", Value: "127.0.0.1:2112"},
		{Name: "vip_leaderelection", Value: trueText},
		{Name: "vip_leaseduration", Value: "30"},
		{Name: "vip_renewdeadline", Value: "25"},
		{Name: "vip_retryperiod", Value: "3"},
		{Name: "vip_nodename", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "spec.nodeName"}}},
	}
	fileType := corev1.HostPathFile
	pod := corev1.Pod{
		APIVersion: "v1", Kind: "Pod", Name: "kube-vip", Namespace: metav1.NamespaceSystem,
		Spec: corev1.PodSpec{
			HostNetwork: true,
			HostAliases: []corev1.HostAlias{{IP: loopback, Hostnames: []string{kubernetesName}}},
			SecurityContext: &corev1.PodSecurityContext{
				SELinuxOptions: &corev1.SELinuxOptions{Type: "spc_t", Level: "s0"},
			},
			Containers: []corev1.Container{{
				Name: "kube-vip", Image: image, ImagePullPolicy: corev1.PullIfNotPresent, Args: []string{"manager"}, Env: env,
				SecurityContext: &corev1.SecurityContext{Capabilities: &corev1.Capabilities{
					Add: []corev1.Capability{capNetAdmin, "NET_RAW"}, Drop: []corev1.Capability{"ALL"},
				}},
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("32Mi"),
				}},
				VolumeMounts: []corev1.VolumeMount{{Name: kubeVipKubeconfig, MountPath: kubeVipAdminConf, ReadOnly: true}},
			}},
			Volumes: []corev1.Volume{{Name: kubeVipKubeconfig, HostPath: &corev1.HostPathVolumeSource{Path: hostKubeconfig, Type: &fileType}}},
		},
	}
	out, err := yaml.Marshal(pod)
	if err != nil {
		return nil, fmt.Errorf("writing kube-vip's manifest: %w", err)
	}
	return out, nil
}

const kubeVipNodeIPv4 = "kubehenge-node-ipv4"

func kubeVipRouterID(bgp *BGP, families []string) corev1.EnvVar {
	const name = "bgp_routerid"
	switch {
	case bgp.RouterID != "":
		return corev1.EnvVar{Name: name, Value: bgp.RouterID}
	case len(families) > 0 && families[0] == familyIPv6:
		return corev1.EnvVar{Name: name, Value: kubeVipNodeIPv4}
	}
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.hostIP"}}}
}

type bgpState int

const (
	bgpPlain bgpState = iota
	bgpWaiting
	bgpSigned
)

type bgpSecret struct {
	password string
	state    bgpState
}

func (r *Reconciler) bgpPassword(ctx context.Context, cluster *clusterv1.Cluster, lb LoadBalancer) (bgpSecret, error) {
	if !lb.bgp() || lb.BGP == nil || !lb.BGP.Authenticated {
		return bgpSecret{}, nil
	}
	name := CredentialName(cluster.Name, bgpPurpose)
	s := &corev1.Secret{}
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: name}, s); err != nil && !apierrors.IsNotFound(err) {
		return bgpSecret{state: bgpWaiting}, fmt.Errorf("reading the BGP credential %s: %w", name, err)
	}
	password := string(s.Data[passwordKey])
	if s.Type != CredentialType || s.Labels[CredentialLabel] != bgpPurpose || password == "" || strings.ContainsAny(password, ":,\n\r\t ") {
		r.eventf(cluster, "NoBGPPassword", "the BGP sessions need a password in the credential %s: set one in the cluster's load balancer, without colons, commas or spaces", name)
		return bgpSecret{state: bgpWaiting}, nil
	}
	return bgpSecret{password: password, state: bgpSigned}, nil
}

func (r *Reconciler) eventf(cluster *clusterv1.Cluster, reason, format string, args ...any) {
	if r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, reason, "ReconcileLoadBalancer", format, args...)
	}
}

func (r *Reconciler) reconcileKubeVip(ctx context.Context, cluster *clusterv1.Cluster, lb LoadBalancer) (bool, error) {
	p, err := r.bgpPassword(ctx, cluster, lb)
	switch {
	case err != nil:
		return false, err
	case p.state == bgpWaiting:
		return true, nil
	case p.state == bgpPlain:
		s := &corev1.Secret{Namespace: cluster.Namespace, Name: KubeVipSecretName(cluster.Name)}
		if err := r.Client.Delete(ctx, s); err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("deleting Secret %s/%s: %w", s.Namespace, s.Name, err)
		}
		return false, nil
	}
	return false, r.writeKubeVipSecret(ctx, cluster, lb, p.password)
}

func (r *Reconciler) writeKubeVipSecret(ctx context.Context, cluster *clusterv1.Cluster, lb LoadBalancer, password string) error {
	s := &corev1.Secret{Namespace: cluster.Namespace, Name: KubeVipSecretName(cluster.Name)}
	endpoint, err := variable[string](cluster, "controlPlaneEndpoint")
	if err != nil {
		return err
	}
	manifest, err := KubeVipStaticPod(kubeVipImage(r.Charts.KubeVipImage), kubeVipHostKubeconfig(distributionOf(cluster)), endpoint, lb.BGP, clusterFamilies(cluster), password)
	if err != nil {
		return err
	}
	_, err = controllerutil.CreateOrUpdate(ctx, r.Client, s, func() error {
		s.Type = corev1.SecretTypeOpaque
		s.Data = map[string][]byte{kubeVipManifestKey: manifest}
		return controllerutil.SetControllerReference(cluster, s, r.Client.Scheme())
	})
	if err != nil {
		return fmt.Errorf("writing Secret %s/%s: %w", s.Namespace, s.Name, err)
	}
	return nil
}

func kubeVipImage(i Image) string {
	return i.Registry + "/" + i.Repository + ":" + i.Tag + "@sha256:" + i.Digest
}

func deleteBGPPeerSecret(ctx context.Context, workload client.Client) error {
	s := &corev1.Secret{Namespace: metalLBNamespace, Name: bgpPeerSecret}
	if err := workload.Delete(ctx, s); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting Secret %s/%s: %w", s.Namespace, s.Name, err)
	}
	return nil
}

func applyBGPPeerSecret(ctx context.Context, workload client.Client, password string) (bool, error) {
	s := &corev1.Secret{Namespace: metalLBNamespace, Name: bgpPeerSecret}
	_, err := controllerutil.CreateOrUpdate(ctx, workload, s, func() error {
		s.Type = corev1.SecretTypeBasicAuth
		s.Data = map[string][]byte{passwordKey: []byte(password)}
		return nil
	})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("writing Secret %s/%s: %w", s.Namespace, s.Name, err)
	}
	return false, nil
}
