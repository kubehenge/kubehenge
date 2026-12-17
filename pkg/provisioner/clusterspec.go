package provisioner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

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

const SealedSecretAnnotation = "kubehenge.dev/sealed-data" //nolint:gosec // an annotation's name

type SecretSealer func(plain []byte) (string, error)

const specSecretsPrefix = "# Secrets: "

const (
	SpecSecretsNone    = "none"
	SpecSecretsSealed  = "sealed"
	SpecSecretsOmitted = "omitted"
)

func ClusterSpecYAML(c *clusterv1.Cluster, referenced []client.Object, seal SecretSealer) ([]byte, error) {
	keep := &clusterv1.Cluster{
		Name: c.Name, Namespace: c.Namespace, Labels: c.Labels, Annotations: withoutKubectl(c.Annotations), Spec: c.Spec,
	}
	keep.APIVersion, keep.Kind = clusterv1.GroupVersion.String(), clusterSpecKind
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
			if o, err = sealedCopy(s, seal); err != nil {
				return nil, err
			}
		}
		doc, err := cleanYAML(o)
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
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

func sealedCopy(s *corev1.Secret, seal SecretSealer) (*corev1.Secret, error) {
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
	raw, err := json.Marshal(plain)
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

type SpecSecret struct {
	Name, Namespace string
	Labels          map[string]string
	Annotations     map[string]string
	Type            corev1.SecretType
	Sealed          string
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

// providerSecretSuffixes are the Secrets the providers create beside a Cluster, read from their
// pinned sources: Cluster API util/secret, RKE2 and k3s pkg/secret, Talos secrets.go.
var providerSecretSuffixes = []string{"ca", "cca", etcdCASuffix, "peer-etcd", frontProxyCASuffix, "sa", joinTokenSuffix, "talos"}

const (
	etcdCASuffix       = etcdKey
	joinTokenSuffix    = dns01TokenKey
	frontProxyCASuffix = "proxy"
)

func ClusterSpecSecretNames(c *clusterv1.Cluster) []string {
	names := []string{GitOpsSecretName(c.Name), BackupKeysSecretName(c.Name), encryptionSecretName(c), IngressCAName(c.Name)}
	for _, suffix := range providerSecretSuffixes {
		names = append(names, c.Name+"-"+suffix)
	}
	for _, p := range credentialPurposes {
		if !p.ApplianceOnly {
			names = append(names, CredentialName(c.Name, p.Name))
		}
	}
	return names
}

func SpecSecretBelongs(c *clusterv1.Cluster, s *SpecSecret) bool {
	if s.Namespace != c.Namespace {
		return false
	}
	return slices.Contains(ClusterSpecSecretNames(c), s.Name) || s.Labels[ClusterSpecClusterLabel] == c.Name
}

// ClusterSpecObjects finds labelled Secrets by the names in SpecSecretsConfigMap, since the reader
// may get a Secret but not list them.
func ClusterSpecObjects(ctx context.Context, kube client.Reader, c *clusterv1.Cluster) ([]client.Object, error) {
	in := client.InNamespace(c.Namespace)
	label := client.MatchingLabels{ClusterSpecClusterLabel: c.Name}
	var maps corev1.ConfigMapList
	if err := kube.List(ctx, &maps, in, label); err != nil {
		return nil, fmt.Errorf("listing the cluster's ConfigMaps: %w", err)
	}
	labelled, err := SpecSecretNames(ctx, kube, c)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	var out []client.Object
	for i := range maps.Items {
		cm := &maps.Items[i]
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

// ClusterSpecSum is over the values themselves, since sealing is random.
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
