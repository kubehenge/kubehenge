package provisioner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/streaming/pkg/httpstream"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var remoteScheme = newRemoteScheme()

func newRemoteScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme, storagev1.AddToScheme, certificatesv1.AddToScheme, networkingv1.AddToScheme,
		rbacv1.AddToScheme, authenticationv1.AddToScheme, appsv1.AddToScheme,
		apiextensionsv1.AddToScheme, admissionregistrationv1.AddToScheme,
	} {
		if err := add(s); err != nil {
			panic(err)
		}
	}
	return s
}

const remoteTTL = 10 * time.Minute

type Remotes struct {
	Reader client.Reader

	mu        sync.Mutex
	byCluster map[string]remote
}

func remoteKey(c *clusterv1.Cluster) string {
	return string(c.UID) + "/" + c.Namespace + "/" + c.Name
}

type remote struct {
	config *rest.Config
	client client.Client
	until  time.Time
}

type ClusterAPIs interface {
	Ready(ctx context.Context, cluster *clusterv1.Cluster) error
}

func (rs *Remotes) Ready(ctx context.Context, cluster *clusterv1.Cluster) error {
	r, found, err := rs.get(ctx, cluster)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("cluster %s/%s has no kubeconfig yet", cluster.Namespace, cluster.Name)
	}
	cs, err := kubernetes.NewForConfig(r.config)
	if err != nil {
		return fmt.Errorf("reaching cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	if _, err := cs.CoreV1().RESTClient().Get().AbsPath("/readyz").DoRaw(ctx); err != nil {
		return fmt.Errorf("the API server of cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	return nil
}

func (rs *Remotes) Workload(ctx context.Context, cluster *clusterv1.Cluster) (client.Reader, bool, error) { //nolint:ireturn // a CertificateWatch's Workload, which tests stand in for with fake clients
	r, found, err := rs.get(ctx, cluster)
	if err != nil || !found {
		return nil, found, err
	}
	return r.client, true, nil
}

func (rs *Remotes) Client(ctx context.Context, cluster *clusterv1.Cluster) (client.Client, bool, error) {
	r, found, err := rs.get(ctx, cluster)
	if err != nil || !found {
		return nil, found, err
	}
	return r.client, true, nil
}

func (rs *Remotes) Attach(ctx context.Context, cluster *clusterv1.Cluster, namespace, pod, container string, stdin io.Reader) error {
	r, found, err := rs.get(ctx, cluster)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("the cluster has no kubeconfig yet")
	}
	cs, err := kubernetes.NewForConfig(r.config)
	if err != nil {
		return fmt.Errorf("a client for the cluster: %w", err)
	}
	u := cs.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("attach").
		VersionedParams(&corev1.PodAttachOptions{Container: container, Stdin: true}, scheme.ParameterCodec).URL()
	ws, err := remotecommand.NewWebSocketExecutor(r.config, http.MethodGet, u.String())
	if err != nil {
		return fmt.Errorf("attaching to pod %s: %w", pod, err)
	}
	spdyExec, err := remotecommand.NewSPDYExecutor(r.config, http.MethodPost, u)
	if err != nil {
		return fmt.Errorf("attaching to pod %s: %w", pod, err)
	}
	exec, err := remotecommand.NewFallbackExecutor(ws, spdyExec, httpstream.IsUpgradeFailure)
	if err != nil {
		return fmt.Errorf("attaching to pod %s: %w", pod, err)
	}
	if err := exec.StreamWithContext(ctx, remotecommand.StreamOptions{Stdin: stdin}); err != nil {
		return fmt.Errorf("streaming to pod %s: %w", pod, err)
	}
	return nil
}

func (rs *Remotes) get(ctx context.Context, cluster *clusterv1.Cluster) (remote, bool, error) {
	if rs == nil {
		return remote{}, false, nil
	}
	now := time.Now()
	rs.mu.Lock()
	r, ok := rs.byCluster[remoteKey(cluster)]
	rs.mu.Unlock()
	if ok && now.Before(r.until) {
		return r, true, nil
	}
	if !controlPlaneInitialised(cluster) {
		return remote{}, false, nil
	}
	config, found, err := remoteConfig(ctx, rs.Reader, client.ObjectKeyFromObject(cluster))
	if err != nil || !found {
		return remote{}, false, err
	}
	c, err := client.New(config, client.Options{Scheme: remoteScheme})
	if err != nil {
		return remote{}, false, fmt.Errorf("reaching cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.byCluster == nil {
		rs.byCluster = map[string]remote{}
	}
	for key, kept := range rs.byCluster {
		if now.After(kept.until) {
			delete(rs.byCluster, key)
		}
	}
	r = remote{config: config, client: c, until: now.Add(remoteTTL)}
	rs.byCluster[remoteKey(cluster)] = r
	return r, true, nil
}

func (rs *Remotes) forget(cluster *clusterv1.Cluster) {
	if rs == nil || cluster == nil {
		return
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	delete(rs.byCluster, remoteKey(cluster))
}

func controlPlaneInitialised(c *clusterv1.Cluster) bool {
	if initialised := c.Status.Initialization.ControlPlaneInitialized; initialised != nil && *initialised {
		return true
	}
	return meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition)
}

func apiDown(c *clusterv1.Cluster, err error) (string, bool) {
	op, ok := errors.AsType[*net.OpError](err)
	endpoint := c.Spec.ControlPlaneEndpoint
	if !ok || op.Op != "dial" || op.Addr == nil || endpoint.Host == "" {
		return "", false
	}
	address := net.JoinHostPort(endpoint.Host, strconv.Itoa(int(endpoint.Port)))
	if op.Addr.String() != address {
		return "", false
	}
	return fmt.Sprintf("the cluster's API at %s does not answer", address), true
}
