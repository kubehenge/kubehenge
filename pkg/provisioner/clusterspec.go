package provisioner

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

const ClusterSpecFile = "cluster.yaml"

const clusterSpecKind = "Cluster"

const ClusterSpecClusterLabel = "kubehenge.dev/cluster-name"

func ClusterSpecKey(prefix, namespace, name string) string {
	return path.Join(prefix, "clusters", namespace+"."+name, ClusterSpecFile)
}

func EarlierClusterSpecKey(key string) string {
	return path.Join(path.Dir(key), "earlier", ClusterSpecFile)
}

const SealedSecretAnnotation = "kubehenge.dev/sealed-data" //nolint:gosec // an annotation's name

const ClusterUIDAnnotation = "kubehenge.dev/cluster-uid"

const ClusterMadeAnnotation = "kubehenge.dev/cluster-made"

type SecretSealer func(plain []byte) (string, error)

const specSecretsPrefix = "# Secrets: "

const specLeftOutPrefix = "# Left out: "

const RemovedCredentialsAnnotation = "kubehenge.dev/removed-credentials" //nolint:gosec // an annotation's name

const (
	SpecSecretsNone    = "none"
	SpecSecretsSealed  = "sealed"
	SpecSecretsOmitted = "omitted"
)

func stamped(annotations map[string]string, key, value string) map[string]string {
	delete(annotations, key)
	if value == "" {
		return annotations
	}
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[key] = value
	return annotations
}

func ClusterSpecYAML(c *clusterv1.Cluster, referenced []client.Object, seal SecretSealer, lost ...SpecSecret) ([]byte, error) {
	keep := &clusterv1.Cluster{
		Name: c.Name, Namespace: c.Namespace, Labels: c.Labels, Annotations: withoutKubectl(c.Annotations), Spec: c.Spec,
	}
	keep.APIVersion, keep.Kind = clusterv1.GroupVersion.String(), clusterSpecKind
	made := ""
	if !c.CreationTimestamp.IsZero() {
		made = c.CreationTimestamp.UTC().Format(time.RFC3339)
	}
	keep.Annotations = stamped(keep.Annotations, ClusterUIDAnnotation, string(c.UID))
	keep.Annotations = stamped(keep.Annotations, ClusterMadeAnnotation, made)
	docs := [][]byte{}
	doc, err := cleanYAML(keep)
	if err != nil {
		return nil, err
	}
	docs = append(docs, doc)
	secrets := 0
	for _, o := range referenced {
		if s, ok := o.(*corev1.Secret); ok {
			secrets++
			if o, err = sealedCopy(s, c.Name, seal); err != nil {
				return nil, err
			}
		}
		doc, err := cleanYAML(o)
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	for i := range lost {
		doc, err := cleanYAML(lost[i].sealedSecret())
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
		secrets++
	}
	state := SpecSecretsNone
	switch {
	case secrets > 0 && seal != nil:
		state = SpecSecretsSealed
	case secrets > 0:
		state = SpecSecretsOmitted
	}
	head := specSecretsPrefix + state + "\n"
	if secrets > 0 {
		head = fmt.Sprintf("%s%s, %d\n", specSecretsPrefix, state, secrets)
	}
	return append([]byte(head), bytes.Join(docs, []byte("---\n"))...), nil
}

func SpecSecretsState(raw []byte) (string, int) {
	line, _, _ := bytes.Cut(raw, []byte("\n"))
	rest, ok := strings.CutPrefix(string(line), specSecretsPrefix)
	if !ok {
		return SpecSecretsOmitted, 0
	}
	state, n, _ := strings.Cut(rest, ", ")
	count, _ := strconv.Atoi(n)
	return state, count
}

type SpecSecret struct {
	Name, Namespace string
	Labels          map[string]string
	Annotations     map[string]string
	Type            corev1.SecretType
	Sealed          string
}

type sealedValues struct {
	For     string            `json:"for"`
	Cluster string            `json:"cluster"`
	Data    map[string][]byte `json:"data"`
}

func (s *SpecSecret) OpenedData(cluster string, plain []byte) (map[string][]byte, string, error) {
	var in sealedValues
	if err := json.Unmarshal(plain, &in); err != nil || in.For == "" {
		var bare map[string][]byte
		if json.Unmarshal(plain, &bare) != nil {
			return nil, "", errors.New("the sealed values are damaged. Download the spec again")
		}
		return bare, "", nil
	}
	if in.For != s.Namespace+"/"+s.Name || in.Cluster != s.Namespace+"/"+cluster {
		return in.Data, cmp.Or(in.Cluster, in.For), nil
	}
	return in.Data, "", nil
}

func sealedCopy(s *corev1.Secret, cluster string, seal SecretSealer) (*corev1.Secret, error) {
	out := s.DeepCopy()
	out.APIVersion, out.Kind = "v1", "Secret"
	plain := map[string][]byte{}
	for k, v := range s.Data {
		plain[k] = v
		out.Data[k] = []byte{}
	}
	out.StringData = nil
	if seal == nil {
		return out, nil
	}
	raw, err := json.Marshal(sealedValues{For: s.Namespace + "/" + s.Name, Cluster: s.Namespace + "/" + cluster, Data: plain})
	if err != nil {
		return nil, fmt.Errorf("encoding Secret %s: %w", s.Name, err)
	}
	sealed, err := seal(raw)
	if err != nil {
		return nil, fmt.Errorf("sealing Secret %s: %w", s.Name, err)
	}
	if out.Annotations == nil {
		out.Annotations = map[string]string{}
	}
	out.Annotations[SealedSecretAnnotation] = sealed
	return out, nil
}

func (s *SpecSecret) sealedSecret() *corev1.Secret {
	annotations := map[string]string{SealedSecretAnnotation: s.Sealed}
	maps.Copy(annotations, s.Annotations)
	out := &corev1.Secret{Name: s.Name, Namespace: s.Namespace, Labels: s.Labels, Annotations: annotations, Type: s.Type}
	out.APIVersion, out.Kind = "v1", secretKind
	return out
}

func LostSpecSecrets(c *clusterv1.Cluster, objects []client.Object, stored []byte, storedAt time.Time) []SpecSecret {
	of, err := ParseClusterSpec(stored)
	if err != nil || c.UID == "" {
		return nil
	}
	if !SpecIsOf(of, string(c.UID), c.CreationTimestamp.Time, storedAt) {
		return nil
	}
	secrets, err := ParseSpecSecrets(stored)
	if err != nil {
		return nil
	}
	removed := strings.Fields(c.Annotations[RemovedCredentialsAnnotation])
	names := ClusterSpecSecretNames(c)
	return slices.DeleteFunc(secrets, func(s SpecSecret) bool {
		return s.Sealed == "" || s.Namespace != c.Namespace || slices.Contains(removed, s.Name) ||
			!slices.Contains(names, s.Name) && s.Labels[ClusterSpecClusterLabel] != c.Name ||
			slices.ContainsFunc(objects, func(o client.Object) bool {
				_, isSecret := o.(*corev1.Secret)
				return isSecret && o.GetName() == s.Name
			})
	})
}

func SpecIsOf(spec *clusterv1.Cluster, uid string, made, storedAt time.Time) bool {
	of := spec.Annotations[ClusterUIDAnnotation]
	return of == uid || of == "" && storedAt.After(made)
}

func ParseSpecSecrets(raw []byte) ([]SpecSecret, error) {
	var out []SpecSecret
	for doc := range bytes.SplitSeq(raw, []byte("\n---")) {
		var head struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal(doc, &head); err != nil || head.Kind != secretKind {
			continue
		}
		var s corev1.Secret
		if err := yaml.Unmarshal(doc, &s); err != nil {
			return nil, fmt.Errorf("a Secret in the exported spec: %w", err)
		}
		sealed := s.Annotations[SealedSecretAnnotation]
		delete(s.Annotations, SealedSecretAnnotation)
		out = append(out, SpecSecret{Name: s.Name, Namespace: s.Namespace, Labels: s.Labels, Annotations: s.Annotations, Type: s.Type, Sealed: sealed})
	}
	return out, nil
}

func withoutKubectl(in map[string]string) map[string]string {
	var out map[string]string
	for k, v := range in {
		if strings.HasPrefix(k, "kubectl.kubernetes.io/") {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out
}

func cleanYAML(o any) ([]byte, error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, fmt.Errorf("encoding a cluster's object: %w", err)
	}
	var m map[string]any
	if err = json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("encoding a cluster's object: %w", err)
	}
	delete(m, "status")
	if meta, ok := m["metadata"].(map[string]any); ok {
		for _, k := range []string{"creationTimestamp", "resourceVersion", "uid", "generation", "managedFields", "ownerReferences", "finalizers", "deletionTimestamp"} {
			delete(meta, k)
		}
	}
	out, err := yaml.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("encoding a cluster's object: %w", err)
	}
	return out, nil
}

var providerSecretSuffixes = []string{"ca", "cca", etcdCASuffix, "peer-etcd", frontProxyCASuffix, "sa", joinTokenSuffix, "talos"}

const (
	etcdCASuffix       = etcdKey
	joinTokenSuffix    = dns01TokenKey
	frontProxyCASuffix = "proxy"
)

func ClusterSpecSecretNames(c *clusterv1.Cluster) []string {
	names := append(keySecretNames(c), GitOpsSecretName(c.Name))
	for _, p := range credentialPurposes {
		if !p.ApplianceOnly {
			names = append(names, CredentialName(c.Name, p.Name))
		}
	}
	if addons, err := addonsOf(c); err == nil {
		for i := range addons.Logs.Outputs {
			names = append(names, CredentialName(c.Name, addons.Logs.Outputs[i].CredentialPurpose()))
		}
	}
	return names
}

func keySecretNames(c *clusterv1.Cluster) []string {
	names := slices.Grow([]string{BackupKeysSecretName(c.Name), encryptionSecretName(c), IngressCAName(c.Name)}, len(providerSecretSuffixes))
	for _, suffix := range providerSecretSuffixes {
		names = append(names, c.Name+"-"+suffix)
	}
	return names
}

func madeSecretNames(c *clusterv1.Cluster) []string {
	ids := []Identity{
		IdentityHealth, IdentityLogs, IdentityAlerts, IdentityBackups, IdentityRestores, IdentityNodes,
		IdentityAutoscaler, IdentityHeadlampIssuer, IdentityDashboard,
	}
	names := slices.Grow([]string{
		credentialsSecretName(c), KubeVipSecretName(c.Name), auditPolicySecretName(c),
		c.Name + "-kubeconfig", c.Name + "-talosconfig", c.Name + "-credentials", c.Name + "-proxmox",
	}, len(ids))
	for _, id := range ids {
		names = append(names, IdentitySecretName(c.Name, id))
	}
	return names
}

func notTheClusters(c *clusterv1.Cluster, clusters []clusterv1.Cluster, name string) bool {
	return slices.Contains(madeSecretNames(c), name) ||
		slices.ContainsFunc(clusters, func(o clusterv1.Cluster) bool {
			owner, purpose, dotted := strings.CutLast(name, ".")
			_, credential := CredentialPurposeNamed(purpose)
			return o.Namespace == c.Namespace && o.Name != c.Name && (dotted && credential && owner == o.Name ||
				slices.Contains(ClusterSpecSecretNames(&o), name) || slices.Contains(madeSecretNames(&o), name))
		})
}

const RestoredForLabel = "kubehenge.dev/restored-for"

func MarkRestored(s *corev1.Secret, cluster string) {
	if s.Labels == nil {
		s.Labels = map[string]string{}
	}
	s.Labels[RestoredForLabel] = cluster
}

func SpecSecretBelongs(c *clusterv1.Cluster, clusters []clusterv1.Cluster, s *SpecSecret) bool {
	if s.Namespace != c.Namespace {
		return false
	}
	return slices.Contains(ClusterSpecSecretNames(c), s.Name) ||
		s.Labels[ClusterSpecClusterLabel] == c.Name && !notTheClusters(c, clusters, s.Name)
}

func labelledSecretNames(ctx context.Context, kube client.Reader, c *clusterv1.Cluster) ([]string, []string, error) {
	names, err := SpecSecretNames(ctx, kube, c)
	if err != nil || len(names) == 0 {
		return nil, nil, err
	}
	var clusters clusterv1.ClusterList
	if err := kube.List(ctx, &clusters, client.InNamespace(c.Namespace)); err != nil {
		return nil, nil, fmt.Errorf("listing the clusters: %w", err)
	}
	var kept, left []string
	for _, name := range names {
		switch {
		case slices.Contains(ClusterSpecSecretNames(c), name):
		case notTheClusters(c, clusters.Items, name):
			left = append(left, name)
		default:
			kept = append(kept, name)
		}
	}
	return kept, left, nil
}

func NoteLeftOut(ctx context.Context, kube client.Reader, c *clusterv1.Cluster, spec []byte) ([]byte, error) {
	_, left, err := labelledSecretNames(ctx, kube, c)
	if err != nil || len(left) == 0 {
		return spec, err
	}
	head, rest, _ := bytes.Cut(spec, []byte("\n"))
	return slices.Concat(head, []byte("\n"+specLeftOutPrefix+strings.Join(left, ", ")+"\n"), rest), nil
}

func KeyIntact(c *clusterv1.Cluster, s *corev1.Secret) bool {
	switch {
	case !slices.Contains(keySecretNames(c), s.Name):
		return true
	case s.Name == BackupKeysSecretName(c.Name):
		return backupKeysIntact(s)
	case s.Name == encryptionSecretName(c):
		return len(s.Data[encryptionConfigKey]) > 0
	case s.Name == IngressCAName(c.Name):
		_, err := tls.X509KeyPair(s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey])
		return err == nil
	case s.Name == c.Name+"-"+joinTokenSuffix:
		return holds(s, "value")
	case s.Name == talosBundleSecret(c.Name):
		return holds(s, "bundle") || holds(s, "certs")
	default:
		return holds(s, corev1.TLSCertKey, corev1.TLSPrivateKeyKey)
	}
}

func FilledKeys(c *clusterv1.Cluster, have, from *corev1.Secret) map[string][]byte {
	data := maps.Clone(from.Data)
	for key, value := range have.Data {
		if len(value) > 0 && (key != BackupKeysKeySSEC || len(value) == sseCKeyBytes) {
			data[key] = value
		}
	}
	if !KeyIntact(c, &corev1.Secret{ObjectMeta: have.ObjectMeta, Data: data}) {
		return from.Data
	}
	return data
}

func LeftOutEffect(c *clusterv1.Cluster, name string) string {
	switch {
	case name == BackupKeysSecretName(c.Name):
		return "Kubehenge makes new backup keys, and older backups stay readable only with the old ones"
	case name == encryptionSecretName(c):
		return "Kubehenge makes a new key, and older etcd snapshots stay readable only with the old one"
	case name == IngressCAName(c.Name):
		return "Kubehenge makes a new CA, which clients have to trust again"
	case name == GitOpsSecretName(c.Name):
		return "Kubehenge makes a new deploy key, to add at the repository"
	case slices.Contains(keySecretNames(c), name):
		return "Kubehenge makes a new one, and whatever trusted the old one stops"
	case slices.Contains(ClusterSpecSecretNames(c), name):
		return "enter it again"
	default:
		return "create it again yourself"
	}
}

func ClusterSpecObjects(ctx context.Context, kube client.Reader, c *clusterv1.Cluster) ([]client.Object, error) {
	in := client.InNamespace(c.Namespace)
	label := client.MatchingLabels{ClusterSpecClusterLabel: c.Name}
	var configMaps corev1.ConfigMapList
	if err := kube.List(ctx, &configMaps, in, label); err != nil {
		return nil, fmt.Errorf("listing the cluster's ConfigMaps: %w", err)
	}
	labelled, _, err := labelledSecretNames(ctx, kube, c)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	var out []client.Object
	for i := range configMaps.Items {
		cm := &configMaps.Items[i]
		cm.APIVersion, cm.Kind = "v1", "ConfigMap"
		cm.Annotations = withoutKubectl(cm.Annotations)
		out = append(out, cm)
	}
	for _, name := range slices.Concat(labelled, ClusterSpecSecretNames(c)) {
		if have[name] {
			continue
		}
		s := &corev1.Secret{}
		switch err := kube.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: name}, s); {
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return nil, fmt.Errorf("reading Secret %s: %w", name, err)
		}
		if !KeyIntact(c, s) {
			continue
		}
		have[name] = true
		out = append(out, s)
	}
	for _, o := range out {
		if s, ok := o.(*corev1.Secret); ok {
			s.APIVersion, s.Kind = "v1", secretKind
			s.Annotations = withoutKubectl(s.Annotations)
		}
	}
	slices.SortFunc(out, func(a, b client.Object) int {
		return strings.Compare(a.GetObjectKind().GroupVersionKind().Kind+a.GetName(), b.GetObjectKind().GroupVersionKind().Kind+b.GetName())
	})
	return out, nil
}

func holds(s *corev1.Secret, keys ...string) bool {
	return !slices.ContainsFunc(keys, func(k string) bool { return len(s.Data[k]) == 0 })
}

func ClusterSpecSum(c *clusterv1.Cluster, referenced []client.Object) (string, error) {
	raw, err := ClusterSpecYAML(c, referenced, func(plain []byte) (string, error) {
		sum := sha256.Sum256(plain)
		return hex.EncodeToString(sum[:]), nil
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func ParseClusterSpec(raw []byte) (*clusterv1.Cluster, error) {
	for doc := range bytes.SplitSeq(raw, []byte("\n---")) {
		var head struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal(doc, &head); err != nil || head.Kind != clusterSpecKind {
			continue
		}
		c := &clusterv1.Cluster{}
		if err := yaml.UnmarshalStrict(doc, c); err != nil {
			return nil, fmt.Errorf("the exported cluster: %w", err)
		}
		if c.Name == "" {
			return nil, errors.New("the exported cluster has no name")
		}
		return c, nil
	}
	return nil, errors.New("the file holds no Cluster")
}
