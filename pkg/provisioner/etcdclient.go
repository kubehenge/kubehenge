package provisioner

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/podforward"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	etcdPort        = 2379
	etcdServerName  = "localhost"
	etcdClientName  = "kubehenge-etcd-snapshot"
	etcdClientLife  = time.Hour
	etcdClockSkew   = 5 * time.Minute
	etcdDialTimeout = 10 * time.Second
	serialBits      = 128
)

type EtcdStream struct {
	io.ReadCloser

	Revision int64
	Version  string
}

type EtcdSource interface {
	Snapshot(ctx context.Context, cluster *clusterv1.Cluster) (*EtcdStream, error)
}

type EtcdDialer struct {
	Reader  client.Reader
	Remotes *Remotes
	Now     func() time.Time
	Talos   TalosDialer
}

var _ EtcdSource = &EtcdDialer{}

func (d *EtcdDialer) Snapshot(ctx context.Context, cluster *clusterv1.Cluster) (*EtcdStream, error) {
	if isTalos(cluster) {
		return d.talosSnapshot(ctx, cluster)
	}
	access, err := d.podAccess(ctx, cluster)
	if err != nil {
		return nil, err
	}
	var errs []error
	for i := range access.pods {
		namespace, name := access.pods[i].Namespace, access.pods[i].Name
		dial := func(context.Context) (net.Conn, error) {
			return portForward(access.config, namespace, name, etcdPort)
		}
		s, err := snapshotThrough(ctx, dial, access.tls)
		if err == nil {
			return s, nil
		}
		errs = append(errs, fmt.Errorf("through pod %s: %w", name, err))
	}
	return nil, errors.Join(errs...)
}

type etcdCAPair struct {
	cert *x509.Certificate
	key  crypto.Signer
	pem  []byte
}

func etcdCASecret(cluster string) string { return cluster + "-etcd" }

func etcdCA(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster) (*etcdCAPair, error) {
	s := &corev1.Secret{}
	err := c.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: etcdCASecret(cluster.Name)}, s)
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("the cluster's etcd CA (Secret %s) is not there yet", etcdCASecret(cluster.Name))
	}
	if err != nil {
		return nil, fmt.Errorf("reading the cluster's etcd CA: %w", err)
	}
	return parseCA(s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey])
}

func parseCA(certPEM, keyPEM []byte) (*etcdCAPair, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("the etcd CA's certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("the etcd CA's certificate: %w", err)
	}
	if !cert.IsCA {
		return nil, errors.New("the etcd CA's certificate is not a CA's")
	}
	kb, _ := pem.Decode(keyPEM)
	if kb == nil {
		return nil, errors.New("the etcd CA's key is not PEM")
	}
	var key any
	switch kb.Type {
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(kb.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(kb.Bytes)
	default:
		key, err = x509.ParsePKCS8PrivateKey(kb.Bytes)
	}
	if err != nil {
		return nil, fmt.Errorf("the etcd CA's key: %w", err)
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, errors.New("the etcd CA's key cannot sign")
	}
	return &etcdCAPair{cert: cert, key: signer, pem: certPEM}, nil
}

func etcdClientTLS(ca *etcdCAPair, now time.Time) (*tls.Config, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("making a key for etcd: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), serialBits))
	if err != nil {
		return nil, fmt.Errorf("making a serial number: %w", err)
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: etcdClientName},
		NotBefore:    now.Add(-etcdClockSkew),
		NotAfter:     now.Add(etcdClientLife),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, fmt.Errorf("signing a client certificate for etcd: %w", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      roots,
		ServerName:   etcdServerName,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}, nil
}

const componentLabel = "component"

func etcdPodLabels(d templates.Distribution) client.MatchingLabels {
	if d == templates.K3s {
		return client.MatchingLabels{"app": "etcd-proxy"}
	}
	return client.MatchingLabels{componentLabel: etcdKey}
}

func etcdPods(ctx context.Context, workload client.Client, d templates.Distribution) ([]corev1.Pod, error) {
	labels := etcdPodLabels(d)
	pods := &corev1.PodList{}
	if err := workload.List(ctx, pods, client.InNamespace(metav1.NamespaceSystem), labels); err != nil {
		return nil, fmt.Errorf("listing the etcd pods: %w", err)
	}
	ready := slices.DeleteFunc(pods.Items, func(p corev1.Pod) bool { return !podReady(&p) })
	slices.SortFunc(ready, func(a, b corev1.Pod) int { return strings.Compare(a.Name, b.Name) })
	return ready, nil
}

func podReady(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodRunning || !p.DeletionTimestamp.IsZero() {
		return false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func snapshotThrough(ctx context.Context, dial func(context.Context) (net.Conn, error), tlsConfig *tls.Config) (*EtcdStream, error) {
	cli, err := newEtcdClient(dial, tlsConfig)
	if err != nil {
		return nil, err
	}
	// etcd sends no response header with a snapshot, so the revision is read first from the same member.
	read, err := cli.Get(ctx, etcdClientName, clientv3.WithSerializable(), clientv3.WithCountOnly())
	if err != nil {
		_ = cli.Close()
		return nil, fmt.Errorf("reading the member's revision: %w", err)
	}
	resp, err := cli.SnapshotWithVersion(ctx)
	if err != nil {
		_ = cli.Close()
		return nil, fmt.Errorf("starting a snapshot: %w", err)
	}
	return &EtcdStream{
		ReadCloser: &closing{ReadCloser: resp.Snapshot, then: cli.Close},
		Version:    resp.Version,
		Revision:   read.Header.GetRevision(),
	}, nil
}

var etcdEndpoint = net.JoinHostPort(etcdServerName, strconv.Itoa(etcdPort))

func newEtcdClient(dial func(context.Context) (net.Conn, error), tlsConfig *tls.Config) (*clientv3.Client, error) {
	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   []string{etcdEndpoint},
		TLS:         tlsConfig,
		DialTimeout: etcdDialTimeout,
		DialOptions: []grpc.DialOption{grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return dial(ctx) })},
		Logger:      zap.NewNop(),
	})
	if err != nil {
		return nil, fmt.Errorf("reaching etcd: %w", err)
	}
	return cli, nil
}

type closing struct {
	io.ReadCloser

	then func() error
}

func (c *closing) Close() error {
	return errors.Join(c.ReadCloser.Close(), c.then())
}

func portForward(config *rest.Config, namespace, pod string, port int) (net.Conn, error) {
	conn, err := podforward.Dial(config, namespace, pod)
	if err != nil {
		return nil, err //nolint:wrapcheck // Dial names the pod
	}
	return podforward.Port(conn, pod, port, 0) //nolint:wrapcheck // Port names the pod
}
