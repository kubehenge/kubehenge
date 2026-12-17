package appliance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	leaseConfigMap = "kubehenge-appliance-lease"
	leaseRelease   = "release"
	leaseTimeout   = 30 * time.Second
)

type StaleStateError struct {
	Local          int    `json:"local"`
	Cluster        int    `json:"cluster"`
	LocalRelease   string `json:"localRelease,omitempty"`
	ClusterRelease string `json:"clusterRelease,omitempty"`
}

type ReleaseTooOldError struct {
	This    string
	Cluster string
}

func (e *ReleaseTooOldError) Error() string {
	return fmt.Sprintf("the management cluster was last applied by Kubehenge %s, and this appliance runs %s, which would lower the chart, the ClusterClasses and the provider versions. "+
		"Upgrade the appliance first with install.sh --upgrade", e.Cluster, e.This)
}

func (a *Appliance) refuseOlderRelease(cm *corev1.ConfigMap) error {
	if cm == nil {
		return nil
	}
	theirs, err := release.ParseVersion(cm.Data[leaseRelease])
	if err != nil {
		return nil //nolint:nilerr // no release in the lease, or a development one, is not a reason to refuse
	}
	mine, err := release.ParseVersion(a.Release)
	if err != nil || !mine.Less(theirs) {
		return nil //nolint:nilerr // a development build never refuses
	}
	return &ReleaseTooOldError{This: mine.String(), Cluster: theirs.String()}
}

func (a *Appliance) staleState(local, cluster int, cm *corev1.ConfigMap) *StaleStateError {
	e := &StaleStateError{Local: local, Cluster: cluster}
	if cm != nil && a.Release != "" && cm.Data[leaseRelease] != "" && cm.Data[leaseRelease] != a.Release {
		e.LocalRelease, e.ClusterRelease = a.Release, cm.Data[leaseRelease]
	}
	return e
}

func (e *StaleStateError) Error() string {
	return fmt.Sprintf("this appliance's state is from apply %d, and the management cluster is at apply %d, as after a snapshot rollback, an older backup or a second appliance. "+
		"Take it over on the Administration page to go ahead with this state", e.Local, e.Cluster)
}

var ErrLeaseTaken = errors.New("another appliance started applying the management cluster at the same time")

type leaseFile struct {
	Generation int `json:"generation"`
}

func (a *Appliance) leasePath() string { return filepath.Join(a.workdir(), "lease.json") }

func (a *Appliance) localGeneration() int {
	raw, err := os.ReadFile(a.leasePath())
	if err != nil {
		return 0
	}
	var l leaseFile
	if json.Unmarshal(raw, &l) != nil {
		return 0
	}
	return l.Generation
}

func (a *Appliance) setLocalGeneration(g int) error {
	raw, err := json.Marshal(leaseFile{Generation: g})
	if err == nil {
		err = os.MkdirAll(a.workdir(), privateDir)
	}
	if err == nil {
		err = WriteFileAtomic(a.leasePath(), raw)
	}
	if err != nil {
		return fmt.Errorf("recording the apply on the appliance: %w", err)
	}
	return nil
}

func (a *Appliance) managementClient(admin []byte) (kubernetes.Interface, error) { //nolint:ireturn // a fake stands in for it in tests
	if a.ManagementClient != nil {
		return a.ManagementClient(admin)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(admin)
	if err != nil {
		return nil, fmt.Errorf("the admin kubeconfig: %w", err)
	}
	cfg.Timeout = leaseTimeout
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("a client for the management cluster: %w", err)
	}
	return kube, nil
}

func clusterLease(ctx context.Context, kube kubernetes.Interface) (int, *corev1.ConfigMap, error) {
	cm, err := kube.CoreV1().ConfigMaps(interfaceNamespace).Get(ctx, leaseConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return 0, nil, nil
	}
	if err != nil {
		return 0, nil, fmt.Errorf("reading the management cluster's lease: %w", err)
	}
	g, err := strconv.Atoi(cm.Data["generation"])
	if err != nil {
		return 0, nil, fmt.Errorf("the management cluster's lease holds no generation: %w", err)
	}
	return g, cm, nil
}

func writeLease(ctx context.Context, kube kubernetes.Interface, cm *corev1.ConfigMap, g int, rel string) error {
	data := map[string]string{"generation": strconv.Itoa(g), leaseRelease: rel}
	var err error
	if cm == nil {
		_, err = kube.CoreV1().ConfigMaps(interfaceNamespace).Create(ctx, &corev1.ConfigMap{
			Name: leaseConfigMap, Namespace: interfaceNamespace,
			Data: data,
		}, metav1.CreateOptions{})
	} else {
		cm = cm.DeepCopy()
		cm.Data = data
		_, err = kube.CoreV1().ConfigMaps(interfaceNamespace).Update(ctx, cm, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("recording the apply in the management cluster: %w", err)
	}
	return nil
}

func (a *Appliance) clusterOf(ctx context.Context, env []string) (kubernetes.Interface, error) { //nolint:ireturn // the client managementClient makes
	if !a.HasState() {
		return nil, nil //nolint:nilnil // no management cluster yet, so nothing to reach and no error
	}
	admin, err := a.output(ctx, env, "kubeconfig")
	if err != nil || admin == "" {
		return nil, nil //nolint:nilnil,nilerr // a state without the cluster's kubeconfig, as after a first run that failed early, has no cluster yet
	}
	return a.managementClient([]byte(admin))
}

func (a *Appliance) claimLease(ctx context.Context, j *Job, env []string) error {
	kube, err := a.clusterOf(ctx, env)
	if err == nil && kube == nil {
		return nil
	}
	local, cluster := a.localGeneration(), 0
	var cm *corev1.ConfigMap
	if err == nil {
		cluster, cm, err = clusterLease(ctx, kube)
	}
	if err == nil {
		if err = a.refuseOlderRelease(cm); err != nil {
			return err
		}
	}
	switch {
	case err != nil && j.Automatic:
		return fmt.Errorf("%w, so it is not known whether a newer state changed it", err)
	case err != nil:
		j.Add("The management cluster's lease could not be read, so this apply goes ahead unchecked: " + err.Error())
		return nil //nolint:nilerr // an administrator's apply may be the repair the cluster needs
	case cluster > local:
		return a.staleState(local, cluster, cm)
	}
	if err = a.setLocalGeneration(local + 1); err != nil {
		return err
	}
	err = writeLease(ctx, kube, cm, local+1, a.Release)
	switch {
	case apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err):
		if undo := a.setLocalGeneration(local); undo != nil {
			return fmt.Errorf("%w, and %w", ErrLeaseTaken, undo)
		}
		return ErrLeaseTaken
	case err != nil:
		j.Add("The management cluster did not record this apply, which the next one does: " + err.Error())
	}
	return nil
}

func (a *Appliance) checkLease(ctx context.Context, env []string) error {
	kube, err := a.clusterOf(ctx, env)
	if err != nil || kube == nil {
		return nil //nolint:nilerr // a cluster out of reach is removed all the same
	}
	cluster, cm, err := clusterLease(ctx, kube)
	if local := a.localGeneration(); err == nil && cluster > local {
		return a.staleState(local, cluster, cm)
	}
	return nil
}

func (a *Appliance) adoptClusterLease(ctx context.Context, kube kubernetes.Interface) (int, error) {
	cluster, _, err := clusterLease(ctx, kube)
	if err != nil {
		return 0, err
	}
	if err = a.setLocalGeneration(max(cluster, a.localGeneration())); err != nil {
		return 0, err
	}
	return cluster, nil
}

func (a *Appliance) TakeOver(ctx context.Context, passphrase string) error {
	key, err := a.statePassphrase(ctx, passphrase)
	if err != nil {
		return err
	}
	admin, err := a.stateOutput(ctx, key, "kubeconfig")
	if err != nil {
		return err
	}
	kube, err := a.managementClient([]byte(admin))
	if err != nil {
		return err
	}
	if _, cm, lerr := clusterLease(ctx, kube); lerr != nil {
		return lerr
	} else if err = a.refuseOlderRelease(cm); err != nil {
		return err
	}
	cluster, err := a.adoptClusterLease(ctx, kube)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if j := a.job; j != nil && !j.running() {
		j.mu.Lock()
		j.Stale = nil
		j.mu.Unlock()
		a.saveLog(&a.job, j.view())
	}
	a.Log.Info("management cluster taken over", "generation", cluster)
	return nil
}
