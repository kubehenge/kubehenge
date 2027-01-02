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
	ServicesDeleting  = "deleting"

	servicesClusterKey   = "cluster"
	servicesAddressesKey = "addresses"
	servicesSegmentKey   = "segment"
	servicesPortKey      = "registryPort"
	servicesStorePortKey = "storePort"
	servicesStoreKey     = "storeState"
	servicesStoreSaidKey = "storeMessage"
	servicesStateKey     = "state"
	servicesRegistryKey  = "registryState"
	servicesMessageKey   = "message"

	servicesMetricsKey      = "metricsState"
	servicesMetricsPortKey  = "metricsPort"
	servicesLogsKey         = "logsState"
	servicesLogsPortKey     = "logsPort"
	servicesScanningKey     = "scanningState"
	servicesScanningPortKey = "scanningPort"
)

type ServicesHost struct {
	Registry RegistryService `json:"registry"`
	Metrics  bool            `json:"metrics,omitempty"`
	Logs     bool            `json:"logs,omitempty"`
	GitOps   bool            `json:"gitops,omitempty"`
	Backups  StoreService    `json:"backups"`
	Scanning bool            `json:"scanning,omitempty"`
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

func ServicesGoing(clusters []clusterv1.Cluster, classNamespace string) *clusterv1.Cluster {
	for i := range clusters {
		c := &clusters[i]
		if Owns(c, classNamespace) && !c.DeletionTimestamp.IsZero() && HostsServices(c) {
			return c
		}
	}
	return nil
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
	// RegistryState is empty in a record written before it was kept.
	RegistryState string
	// Metrics and Logs hold the state of a service the cluster offers, and are empty for one it does not.
	Metrics  string
	Logs     string
	Scanning string
}

func (s *ServicesRecord) RegistryOff() bool {
	return s.State == ServicesOff || s.RegistryState == ServicesOff
}

func (s *ServicesRecord) RegistryUsable() bool {
	return s.Address != "" && !s.RegistryOff()
}

// RegistryServes is RegistryUsable with a services cluster that is still there.
func (s *ServicesRecord) RegistryServes() bool {
	return s.RegistryUsable() && s.State != ServicesLost
}

func (s *ServicesRecord) Registry() string {
	return s.at(RegistryPort)
}

func (s *ServicesRecord) MetricsURL() string {
	return "https://" + s.at(MetricsPort) + metricsReceive
}

func (s *ServicesRecord) LogsURL() string {
	return "https://" + s.at(LogsPort) + logsReceive
}

func (s *ServicesRecord) at(port int) string {
	host := s.Hostname
	if host == "" {
		host = s.Address
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (s *ServicesRecord) data() map[string]string {
	addresses := s.Address
	if s.Hostname != "" {
		addresses += "," + s.Hostname
	}
	data := map[string]string{
		servicesClusterKey: s.Cluster.Namespace + "/" + s.Cluster.Name, servicesAddressesKey: addresses,
		servicesSegmentKey: s.Segment, servicesPortKey: strconv.Itoa(RegistryPort), meshCAKey: s.CA,
		servicesStateKey: s.State, servicesMessageKey: s.Message, servicesRegistryKey: s.RegistryState,
		servicesStorePortKey: strconv.Itoa(StorePort), servicesStoreKey: s.StoreState, servicesStoreSaidKey: s.StoreMessage,
	}
	if s.Metrics != "" {
		data[servicesMetricsPortKey], data[servicesMetricsKey] = strconv.Itoa(MetricsPort), s.Metrics
	}
	if s.Logs != "" {
		data[servicesLogsPortKey], data[servicesLogsKey] = strconv.Itoa(LogsPort), s.Logs
	}
	if s.Scanning != "" {
		data[servicesScanningPortKey], data[servicesScanningKey] = strconv.Itoa(ScanningPort), s.Scanning
	}
	return data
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
	record.RegistryState = cm.Data[servicesRegistryKey]
	record.Metrics, record.Logs = cm.Data[servicesMetricsKey], cm.Data[servicesLogsKey]
	record.Scanning = cm.Data[servicesScanningKey]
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
	if going := ServicesGoing(clusters.Items, classNamespace); going != nil {
		return ServicesInUseError{Cluster: client.ObjectKeyFromObject(going), Deleting: true}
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

type ServicesInUseError struct {
	Cluster  client.ObjectKey
	Deleting bool
}

func (e ServicesInUseError) Error() string {
	if e.Deleting {
		return "the services cluster " + e.Cluster.String() + " is still being deleted"
	}
	return "delete the services cluster " + e.Cluster.String() + " first"
}

const (
	registryDeletionLoss = "its registry's images are deleted with it. Push them again to get them back"
	historyDeletionLoss  = "the metrics and logs of the other clusters it holds are deleted with it"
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
	if host.Metrics || host.Logs {
		losses = append(losses, historyDeletionLoss)
	}
	if host.Backups.Enabled {
		losses = append(losses, storeDeletionLoss)
	}
	return strings.Join(losses, ". Also, ")
}

func checkServiceAddons(c *clusterv1.Cluster) error {
	host, set, err := ServicesOf(c)
	if err != nil || !set {
		return nil //nolint:nilerr // refused by the checks of the variables
	}
	addons, err := addonsOf(c)
	switch {
	case err != nil:
		return nil //nolint:nilerr // the same
	case host.Metrics && !addons.Monitoring.Enabled:
		return errors.New("shared metrics need the monitoring add-on on this cluster")
	case host.Logs && !addons.logsOn():
		return errors.New("shared logs need the logs add-on on this cluster")
	}
	return nil
}

func (h *Hooks) checkServices(ctx context.Context, old, c *clusterv1.Cluster) (string, error) {
	if old != nil && HostsServices(old) != HostsServices(c) {
		return "", errors.New("the services cluster is chosen when a cluster is created, and cannot change")
	}
	if old != nil && registryShrinks(old, c) {
		return "", errors.New("the registry's volume only grows")
	}
	if err := checkServiceAddons(c); err != nil {
		return "", err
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

func registryShrinks(old, c *clusterv1.Cluster) bool {
	was, _, wasErr := ServicesOf(old)
	is, _, isErr := ServicesOf(c)
	return wasErr == nil && isErr == nil && was.Registry.Enabled && is.Registry.Enabled && is.Registry.GiB() < was.Registry.GiB()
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
