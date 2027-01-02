package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	ServicesHostVariable = "servicesHost"
	ServicesName         = "kubehenge-services"
	ServicesCondition    = "ServicesReady"
	RegistryPort         = 32380
	DefaultRegistryGiB   = 50

	ServicesSettingUp = "settingUp"
	ServicesReady     = "ready"
	ServicesFull      = "full"
	ServicesOff       = "off"
	ServicesLost      = "lost"

	servicesClusterKey   = "cluster"
	servicesAddressesKey = "addresses"
	servicesSegmentKey   = "segment"
	servicesPortKey      = "registryPort"
	servicesStorePortKey = "storePort"
	servicesStoreKey     = "storeState"
	servicesStoreSaidKey = "storeMessage"
	servicesStateKey     = "state"
	servicesMessageKey   = "message"
)

type ServicesHost struct {
	Registry RegistryService `json:"registry"`
	Backups  StoreService    `json:"backups"`
	Hostname string          `json:"hostname,omitempty"`
}

type RegistryService struct {
	Enabled bool `json:"enabled"`
	SizeGiB int  `json:"sizeGiB,omitempty"`
}

func (s RegistryService) GiB() int {
	if s.SizeGiB == 0 {
		return DefaultRegistryGiB
	}
	return s.SizeGiB
}

func ServicesOf(c *clusterv1.Cluster) (ServicesHost, bool, error) {
	return optionalVariable[ServicesHost](c, ServicesHostVariable)
}

func HostsServices(c *clusterv1.Cluster) bool {
	_, set, err := ServicesOf(c)
	return set && err == nil
}

func ServicesHolder(clusters []clusterv1.Cluster, classNamespace string) *clusterv1.Cluster {
	var holder *clusterv1.Cluster
	for i := range clusters {
		c := &clusters[i]
		if !ownedAndLive(c, classNamespace) || !HostsServices(c) {
			continue
		}
		if holder == nil || olderCluster(c, holder) {
			holder = c
		}
	}
	return holder
}

func olderCluster(a, b *clusterv1.Cluster) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return client.ObjectKeyFromObject(a).String() < client.ObjectKeyFromObject(b).String()
}

type ServicesRecord struct {
	Cluster      client.ObjectKey
	Address      string
	Hostname     string
	Segment      string
	CA           string
	State        string
	Message      string
	StoreState   string
	StoreMessage string
	RegistryOn   bool
}

func (s *ServicesRecord) Registry() string {
	host := s.Hostname
	if host == "" {
		host = s.Address
	}
	return net.JoinHostPort(host, strconv.Itoa(RegistryPort))
}

func (s *ServicesRecord) data() map[string]string {
	addresses := s.Address
	if s.Hostname != "" {
		addresses += "," + s.Hostname
	}
	return map[string]string{
		servicesClusterKey: s.Cluster.Namespace + "/" + s.Cluster.Name, servicesAddressesKey: addresses,
		servicesSegmentKey: s.Segment, servicesPortKey: strconv.Itoa(RegistryPort), meshCAKey: s.CA,
		servicesStateKey: s.State, servicesMessageKey: s.Message,
		servicesStorePortKey: strconv.Itoa(StorePort), servicesStoreKey: s.StoreState, servicesStoreSaidKey: s.StoreMessage,
	}
}

func ReadServices(ctx context.Context, reader client.Reader, namespace string) (ServicesRecord, bool, error) {
	var record ServicesRecord
	cm := &corev1.ConfigMap{}
	err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ServicesName}, cm)
	if apierrors.IsNotFound(err) {
		return record, false, nil
	}
	if err != nil {
		return record, false, fmt.Errorf("reading the services record: %w", err)
	}
	record.Cluster.Namespace, record.Cluster.Name, _ = strings.Cut(cm.Data[servicesClusterKey], "/")
	record.Address, record.Hostname, _ = strings.Cut(cm.Data[servicesAddressesKey], ",")
	record.Segment, record.CA = cm.Data[servicesSegmentKey], cm.Data[meshCAKey]
	record.State, record.Message = cm.Data[servicesStateKey], cm.Data[servicesMessageKey]
	record.StoreState, record.StoreMessage = cm.Data[servicesStoreKey], cm.Data[servicesStoreSaidKey]
	return record, true, nil
}

func ForgetServices(ctx context.Context, c client.Client, reader client.Reader, namespace, classNamespace string) error {
	clusters := &clusterv1.ClusterList{}
	if err := c.List(ctx, clusters); err != nil {
		return fmt.Errorf("listing the clusters: %w", err)
	}
	if holder := ServicesHolder(clusters.Items, classNamespace); holder != nil {
		return ServicesInUseError{Cluster: client.ObjectKeyFromObject(holder)}
	}
	secret := &corev1.Secret{Namespace: namespace, Name: ServicesName}
	if err := c.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("removing the services CA: %w", err)
	}
	cm := &corev1.ConfigMap{}
	err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: ServicesName}, cm)
	if err == nil {
		err = c.Delete(ctx, cm)
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("removing the services record: %w", err)
	}
	return nil
}

type ServicesInUseError struct{ Cluster client.ObjectKey }

func (e ServicesInUseError) Error() string {
	return "delete the services cluster " + e.Cluster.String() + " first"
}

const (
	registryDeletionLoss = "its registry's images are deleted with it. Push them again to get them back"
	storeDeletionLoss    = "its backup store is deleted with it. Backups without a second copy are gone"
)

func ServicesDeletionLoss(c *clusterv1.Cluster) string {
	host, set, err := ServicesOf(c)
	if err != nil || !set {
		return ""
	}
	var losses []string
	if host.Registry.Enabled {
		losses = append(losses, registryDeletionLoss)
	}
	if host.Backups.Enabled {
		losses = append(losses, storeDeletionLoss)
	}
	return strings.Join(losses, ". Also, ")
}

func (h *Hooks) checkServices(ctx context.Context, old, c *clusterv1.Cluster) (string, error) {
	if old != nil && HostsServices(old) != HostsServices(c) {
		return "", errors.New("the services cluster is chosen when a cluster is created, and cannot change")
	}
	if old != nil && (HostsServices(c) || !addressesChanged(old, c)) {
		return "", nil
	}
	if h.Reader == nil {
		return "", nil
	}
	if HostsServices(c) {
		return h.checkNewServices(ctx, c)
	}
	return "", h.checkReservedAddress(ctx, c)
}

func (h *Hooks) checkNewServices(ctx context.Context, c *clusterv1.Cluster) (string, error) {
	clusters := &clusterv1.ClusterList{}
	if err := h.Reader.List(ctx, clusters); err != nil {
		return "", fmt.Errorf("listing the clusters: %w", err)
	}
	others := slices.DeleteFunc(clusters.Items, func(o clusterv1.Cluster) bool {
		return client.ObjectKeyFromObject(&o) == client.ObjectKeyFromObject(c)
	})
	if holder := ServicesHolder(others, h.ClassNamespace); holder != nil {
		return "", fmt.Errorf("cluster %s is the services cluster already, and there is only one", client.ObjectKeyFromObject(holder))
	}
	record, found, err := ReadServices(ctx, h.Reader, h.ClassNamespace)
	if err != nil || !found {
		return "", err
	}
	endpoint, err := variable[string](c, controlPlaneEndpointVariable)
	if err != nil || endpoint == record.Address {
		return "", nil //nolint:nilerr // without an address there is nothing to compare
	}
	return "the services cluster had the address " + record.Address + ". What used it will not reach " + endpoint, nil
}

func (h *Hooks) checkReservedAddress(ctx context.Context, c *clusterv1.Cluster) error {
	record, found, err := ReadServices(ctx, h.Reader, h.ClassNamespace)
	if err != nil || !found {
		return err
	}
	own, err := addressesOf(c)
	reserved, reservedErr := parseSpan(record.Address)
	if err != nil || reservedErr != nil || own.segment != record.Segment {
		return nil //nolint:nilerr // the address check reports what does not read
	}
	if !slices.ContainsFunc(slices.Concat([]addressSpan{own.endpoint}, own.machines, own.services), reserved.overlaps) {
		return nil
	}
	return fmt.Errorf("address %s is reserved for the services cluster. Choose another, or run kubehenge services forget", record.Address)
}
