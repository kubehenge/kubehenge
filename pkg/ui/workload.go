package ui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type Workload struct {
	Kube        kubernetes.Interface
	Dynamic     dynamic.Interface
	Readyz      func(ctx context.Context) (string, error)
	Alerts      func(ctx context.Context) ([]byte, error)
	NodeMetrics func(ctx context.Context) ([]byte, error)
	Metrics     provisioner.MetricsSource
	Close       func()
}

func (w *Workload) close() {
	if w.Close != nil {
		w.Close()
	}
}

const workloadTimeout = 10 * time.Second

func connectWorkload(server string, ca []byte, token string) (*Workload, error) {
	cfg := &rest.Config{
		Host: server, BearerToken: token, CAData: ca,
		Timeout: workloadTimeout, UserAgent: "kubehenge-interface",
	}
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("the workload cluster's client: %w", err)
	}
	kube, err := kubernetes.NewForConfigAndClient(cfg, hc)
	if err != nil {
		return nil, fmt.Errorf("the workload cluster's client: %w", err)
	}
	dyn, err := dynamic.NewForConfigAndClient(cfg, hc)
	if err != nil {
		return nil, fmt.Errorf("the workload cluster's client: %w", err)
	}
	return &Workload{
		Kube:    kube,
		Dynamic: dyn,
		Readyz: func(ctx context.Context) (string, error) {
			// A failing check answers 500, with the checks in the body all the same.
			body, err := kube.CoreV1().RESTClient().Get().AbsPath("/readyz").Param("verbose", "true").DoRaw(ctx)
			if err != nil && len(body) == 0 {
				return "", fmt.Errorf("the API server's readiness: %w", err)
			}
			return string(body), nil
		},
		Alerts: func(ctx context.Context) ([]byte, error) {
			body, err := kube.CoreV1().RESTClient().Get().
				AbsPath("/api/v1/namespaces", provisioner.MonitoringNamespace, "services", provisioner.AlertmanagerProxyName, "proxy/api/v2/alerts").
				Param("active", "true").Param("silenced", "true").Param("inhibited", "false").
				DoRaw(ctx)
			if err != nil {
				return nil, fmt.Errorf("asking Alertmanager: %w", err)
			}
			return body, nil
		},
		NodeMetrics: func(ctx context.Context) ([]byte, error) {
			return kube.CoreV1().RESTClient().Get().AbsPath("/apis/metrics.k8s.io/v1beta1/nodes").DoRaw(ctx)
		},
		Metrics: provisioner.KubeMetrics(kube),
		Close:   hc.CloseIdleConnections,
	}, nil
}

func (s *Server) connect(server string, ca []byte, token string) (*Workload, error) {
	if s.ConnectWorkload != nil {
		return s.ConnectWorkload(server, ca, token)
	}
	return connectWorkload(server, ca, token)
}

const workloadIdle = 10 * time.Minute

type workloadConns struct {
	mu    sync.Mutex
	byKey map[string]*workloadConn
}

type workloadConn struct {
	token string
	w     *Workload
	used  time.Time
}

func (s *Server) reach(ctx context.Context, kube client.Client, c *clusterv1.Cluster, id provisioner.Identity) (*Workload, time.Time, error) {
	name := provisioner.IdentitySecretName(c.Name, id)
	secret := &corev1.Secret{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: name}, secret)
	if apierrors.IsNotFound(err) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("reading Secret %s: %w", name, err)
	}
	server, ca := string(secret.Data[provisioner.IdentityServerKey]), secret.Data[provisioner.IdentityCAKey]
	token := string(secret.Data[provisioner.IdentityTokenKey])
	expires, err := time.Parse(time.RFC3339, secret.Annotations[provisioner.IdentityExpiresAnnotation])
	if server == "" || token == "" || err != nil {
		return nil, time.Time{}, nil
	}
	now := s.now()
	if !now.Before(expires) {
		return nil, expires, nil
	}
	endpoint := sha256.Sum256(append([]byte(server+"\x00"), ca...))
	key := c.Namespace + "/" + c.Name + "/" + string(c.UID) + "/" + string(id) + "/" + hex.EncodeToString(endpoint[:])
	wc := &s.workloads
	wc.mu.Lock()
	defer wc.mu.Unlock()
	for k, kept := range wc.byKey {
		if now.Sub(kept.used) > workloadIdle {
			kept.w.close()
			delete(wc.byKey, k)
		}
	}
	if kept, ok := wc.byKey[key]; ok && kept.token == token {
		kept.used = now
		return kept.w, time.Time{}, nil
	}
	w, err := s.connect(server, ca, token)
	if err != nil {
		return nil, time.Time{}, err
	}
	if kept, ok := wc.byKey[key]; ok {
		kept.w.close()
	}
	if wc.byKey == nil {
		wc.byKey = map[string]*workloadConn{}
	}
	wc.byKey[key] = &workloadConn{token: token, w: w, used: now}
	return w, time.Time{}, nil
}
