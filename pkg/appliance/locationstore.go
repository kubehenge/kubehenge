package appliance

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// LocationProbeLabel marks the Location that only asks whether the management cluster reaches an address.
const LocationProbeLabel = "kubehenge.dev/probe"

const (
	locationCheckPoll = 2 * time.Second
	locationCheckWait = 90 * time.Second
	LocationProbeName = "probe-"
	fieldInsecure     = "insecure"
	fieldURL          = "url"
	fieldEtcdRestore  = "etcdRestore"
)

var locationSecretUses = []string{"", "ha", "restore", "builder"}

// LocationStore is where the management cluster keeps its locations.
type LocationStore struct {
	Client                    client.Client
	Namespace, ClassNamespace string
	Poll, Wait                time.Duration
}

func (s *LocationStore) List(ctx context.Context) ([]*provisioner.Location, error) {
	return provisioner.Locations(ctx, s.Client, s.Namespace) //nolint:wrapcheck // says what it read
}

func (s *LocationStore) Read(ctx context.Context, id string) (*provisioner.Location, error) {
	l, err := provisioner.ReadLocation(ctx, s.Client, s.Namespace, id)
	if apierrors.IsNotFound(err) {
		return nil, nil //nolint:nilnil // a missing location is an answer
	}
	return l, err //nolint:wrapcheck // says what it read
}

func (s *LocationStore) Clusters(ctx context.Context, id string) ([]string, error) {
	return provisioner.ClustersOn(ctx, s.Client, s.ClassNamespace, id) //nolint:wrapcheck // says what it read
}

type locationObjectSpec struct {
	provisioner.LocationSpec `json:",inline"` //nolint:revive // the option the Kubernetes converter reads

	Defaults LocationDefaults `json:"defaults"`
}

// The fields a run sets. What kubectl added besides them stays.
var locationSpecFields = []string{
	"displayName", fieldURL, "clusterURL", "caCertificate", fieldInsecure, "storages", "bootstrapStorage", "bridges",
	"workloadPool", "templatePool", "ha", fieldEtcdRestore, "defaults", "templateBuilder",
}

// Write creates or updates the Location object of a record.
func (s *LocationStore) Write(ctx context.Context, r *LocationRecord) error {
	u, err := s.object(ctx, r.ID)
	if err != nil {
		return err
	}
	written := r.Spec
	if b := r.TemplateBuilder; b.Enabled {
		written.TemplateBuilder = &provisioner.LocationTemplateBuilder{Node: b.Node, Storage: b.Storage, ImportStorage: b.Import, ISOStorage: b.ISO}
	}
	spec, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&locationObjectSpec{written, r.Defaults})
	if err != nil {
		return fmt.Errorf("location %s: %w", r.ID, err)
	}
	have, _, _ := unstructured.NestedMap(u.Object, "spec")
	if have == nil {
		have = map[string]any{}
	}
	for _, field := range locationSpecFields {
		if v, ok := spec[field]; ok {
			have[field] = v
		} else {
			delete(have, field)
		}
	}
	u.Object["spec"] = have
	if r.made || r.Applied != "" {
		notes := u.GetAnnotations()
		if notes == nil {
			notes = map[string]string{}
		}
		notes[provisioner.LocationAccountsAnnotation] = "made"
		u.SetAnnotations(notes)
	}
	if u.GetResourceVersion() == "" {
		u.SetFinalizers([]string{provisioner.LocationFinalizer})
		err = s.Client.Create(ctx, u)
	} else {
		err = s.Client.Update(ctx, u)
	}
	if err != nil {
		return fmt.Errorf("writing location %s: %w", r.ID, err)
	}
	return nil
}

// WriteTokens keeps each token in its own Secret and drops the ones no longer used.
func (s *LocationStore) WriteTokens(ctx context.Context, id string, t *LocationTokens) error {
	for _, use := range locationSecretUses {
		data := map[string]string{}
		switch use {
		case "":
			data[provisioner.LocationTokenKey], data[provisioner.LocationCapmoxTokenKey] = t.Provisioner, t.ClusterAPI
		case "ha":
			data[provisioner.LocationTokenKey] = t.HA
		case "restore":
			data[provisioner.LocationTokenKey] = t.Restore
		case "builder":
			data[provisioner.LocationTokenKey] = t.Builder
		}
		if err := s.writeSecret(ctx, provisioner.SecretOfLocation(id, use), data); err != nil {
			return err
		}
	}
	return nil
}

// Delete removes the Secrets first, so nothing signs in there while the object goes.
func (s *LocationStore) Delete(ctx context.Context, id string) error {
	if err := s.WriteTokens(ctx, id, &LocationTokens{}); err != nil {
		return err
	}
	u := provisioner.NewLocationObject()
	u.SetNamespace(s.Namespace)
	u.SetName(id)
	if err := client.IgnoreNotFound(s.Client.Delete(ctx, u)); err != nil {
		return fmt.Errorf("deleting location %s: %w", id, err)
	}
	return nil
}

// Await waits until the management cluster's check of a location reports the condition true.
func (s *LocationStore) Await(ctx context.Context, id, condition string) error {
	poll, wait := s.Poll, s.Wait
	if poll == 0 {
		poll, wait = locationCheckPoll, locationCheckWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	why := "the management cluster has not checked it yet"
	for {
		u := provisioner.NewLocationObject()
		if err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: id}, u); err != nil && ctx.Err() == nil {
			return fmt.Errorf("reading location %s: %w", id, err)
		}
		l, err := s.Read(ctx, id)
		if err != nil && ctx.Err() == nil {
			return err
		}
		if l != nil {
			c := meta.FindStatusCondition(l.Status.Conditions, condition)
			switch {
			case c == nil || c.ObservedGeneration < u.GetGeneration():
			case c.Status == metav1.ConditionTrue:
				return nil
			default:
				why = c.Message
			}
		}
		select {
		case <-ctx.Done():
			return errors.New(why)
		case <-time.After(poll):
		}
	}
}

// Reaches asks the management cluster to reach an address, through a Location that holds no token.
func (s *LocationStore) Reaches(ctx context.Context, spec *provisioner.LocationSpec) error {
	s.clearChecks(ctx)
	u := provisioner.NewLocationObject()
	u.SetNamespace(s.Namespace)
	u.SetName(LocationProbeName + strings.ToLower(rand.Text()))
	u.SetLabels(map[string]string{LocationProbeLabel: "true"})
	body := map[string]any{fieldURL: spec.URL, fieldInsecure: spec.Insecure}
	if spec.CACertificate != "" {
		body["caCertificate"] = spec.CACertificate
	}
	u.Object["spec"] = body
	if err := s.Client.Create(ctx, u); err != nil {
		return fmt.Errorf("asking the management cluster to reach it: %w", err)
	}
	defer func() { _ = s.Client.Delete(context.WithoutCancel(ctx), u) }()
	if err := s.Await(ctx, u.GetName(), provisioner.LocationReachable); err != nil {
		return fmt.Errorf("the management cluster cannot reach %s: %w", spec.URL, err)
	}
	return nil
}

// TokenHolds says whether the kept token is accepted at an address, which only the same Proxmox VE does.
func (s *LocationStore) TokenHolds(ctx context.Context, spec *provisioner.LocationSpec, id string) error {
	secret := &corev1.Secret{}
	err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: provisioner.SecretOfLocation(id, "")}, secret)
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("reading the Secret of location %s: %w", id, err)
	}
	token := string(secret.Data[provisioner.LocationTokenKey])
	if token == "" {
		return nil
	}
	c, err := pve.Connect(pve.Config{URL: spec.URL, Token: token, Insecure: spec.Insecure, Remote: &pve.Remote{CA: []byte(spec.CACertificate)}})
	if err == nil {
		err = c.Get(ctx, "/version", &struct{}{})
	}
	switch {
	case pve.Unauthenticated(err):
		return fmt.Errorf("%s refuses the kept token, so it is another Proxmox VE", spec.URL)
	case err != nil:
		return fmt.Errorf("trying the kept token at %s: %w", spec.URL, err)
	}
	return nil
}

// clearChecks drops the checks a stopped appliance left, and none that may still be waited for.
func (s *LocationStore) clearChecks(ctx context.Context) {
	list := &unstructured.UnstructuredList{}
	kind := provisioner.NewLocationObject().GroupVersionKind()
	list.SetGroupVersionKind(kind.GroupVersion().WithKind(kind.Kind + "List"))
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace), client.MatchingLabels{LocationProbeLabel: "true"}); err != nil {
		return
	}
	for i := range list.Items {
		if made := list.Items[i].GetCreationTimestamp(); time.Since(made.Time) > 2*locationCheckWait {
			_ = s.Client.Delete(ctx, &list.Items[i])
		}
	}
}

func (s *LocationStore) object(ctx context.Context, id string) (*unstructured.Unstructured, error) {
	u := provisioner.NewLocationObject()
	err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: id}, u)
	if apierrors.IsNotFound(err) {
		u.SetNamespace(s.Namespace)
		u.SetName(id)
		return u, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading location %s: %w", id, err)
	}
	return u, nil
}

func (s *LocationStore) writeSecret(ctx context.Context, name string, data map[string]string) error {
	secret := &corev1.Secret{Namespace: s.Namespace, Name: name}
	if data[provisioner.LocationTokenKey] == "" {
		if err := client.IgnoreNotFound(s.Client.Delete(ctx, secret)); err != nil {
			return fmt.Errorf("deleting the Secret %s: %w", name, err)
		}
		return nil
	}
	err := s.Client.Get(ctx, client.ObjectKeyFromObject(secret), secret)
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("reading the Secret %s: %w", name, err)
	}
	secret.Data = map[string][]byte{}
	for key, value := range data {
		secret.Data[key] = []byte(value)
	}
	if apierrors.IsNotFound(err) {
		err = s.Client.Create(ctx, secret)
	} else {
		err = s.Client.Update(ctx, secret)
	}
	if err != nil {
		return fmt.Errorf("writing the Secret %s: %w", name, err)
	}
	return nil
}
