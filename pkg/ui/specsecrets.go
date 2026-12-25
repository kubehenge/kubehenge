package ui

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// capturedResponse holds a handler's answer, so that work can follow a success before it is sent.
type capturedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *capturedResponse) Header() http.Header { return c.header }

func (c *capturedResponse) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(p) //nolint:wrapcheck // a buffer's write
}

func (c *capturedResponse) WriteHeader(code int) { c.status = code }

func (c *capturedResponse) relay(w http.ResponseWriter) {
	maps.Copy(w.Header(), c.header)
	w.WriteHeader(c.status)
	_, _ = w.Write(c.body.Bytes())
}

// createFromSpec creates a cluster from an exported spec, sent as {"spec": "<YAML>"}. It makes the
// wizard's request out of it, so that every check of a created cluster applies. The spec's Secrets
// are opened with the appliance's recovery key and made before the cluster, so that the controller
// finds the keys the cluster was made with instead of making new ones. Where one cannot be opened
// the request is refused naming it, unless withoutSecrets says to go on without.
func (s *Server) createFromSpec(w http.ResponseWriter, r *http.Request, u user) {
	if s.refuseCreate(w, r, u) {
		return
	}
	var in struct {
		specUpload
		WithoutSecrets bool `json:"withoutSecrets"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	spec, secrets, ok := readSpec(w, in.Spec)
	if !ok {
		return
	}
	restore, lost := s.openSpecSecrets(secrets, in.Opened)
	if len(lost) > 0 && !in.WithoutSecrets {
		writeError(w, http.StatusUnprocessableEntity, "cannot restore "+strings.Join(lost, ", ")+". Send withoutSecrets to create the cluster without them")
		return
	}
	body, err := json.Marshal(createRequestOf(spec))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// A dry run applies every check and the user's rights, so that nothing is written for a request
	// the real one refuses.
	dry := s.createWith(r, u, body, url.Values{"dryRun": {metav1.DryRunAll}})
	if dry.status >= http.StatusMultipleChoices {
		dry.relay(w)
		return
	}
	// The mark has the controller give each credential its Cluster as owner, or delete it if none comes.
	mark := rand.Text()
	for _, sec := range restore {
		if sec.Type == provisioner.CredentialType {
			if sec.Labels == nil {
				sec.Labels = map[string]string{}
			}
			sec.Labels[provisioner.CreateRequestKey] = mark
		}
	}
	made, err := s.restoreSecrets(r.Context(), restore)
	if err != nil {
		s.removeSecrets(r.Context(), made)
		writeError(w, http.StatusInternalServerError, "no cluster was created, because its Secrets were not restored: "+err.Error())
		return
	}
	got := s.createWith(r, u, body, nil)
	if got.status != http.StatusCreated {
		s.removeSecrets(r.Context(), made)
	}
	got.relay(w)
}

// restoreClusterSecrets puts back the Secrets of an existing cluster's spec that are missing, with
// the rights creating the cluster needs. It replaces no Secret and leaves the Cluster as it is.
func (s *Server) restoreClusterSecrets(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	class := &clusterv1.ClusterClass{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}, class); err != nil {
		s.kubeError(w, r, err)
		return
	}
	req := createRequestOf(c)
	if !s.mayCreate(w, r, u, class, &req) {
		return
	}
	var in specUpload
	if !readJSON(w, r, &in) {
		return
	}
	spec, secrets, ok := readSpec(w, in.Spec)
	if !ok {
		return
	}
	if spec.Namespace != c.Namespace || spec.Name != c.Name {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("the file is the spec of cluster %s/%s, not of %s/%s", spec.Namespace, spec.Name, c.Namespace, c.Name))
		return
	}
	if uid, ok := spec.Annotations[provisioner.ClusterUIDAnnotation]; ok && uid != string(c.UID) {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("the file is the spec of another cluster that was named %s/%s", c.Namespace, c.Name))
		return
	}
	var missing []provisioner.SpecSecret
	for i := range secrets {
		err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: secrets[i].Namespace, Name: secrets[i].Name}, &corev1.Secret{})
		switch {
		case apierrors.IsNotFound(err):
			missing = append(missing, secrets[i])
		case err != nil:
			s.kubeError(w, r, err)
			return
		}
	}
	restore, lost := s.openSpecSecrets(missing, in.Opened)
	if len(lost) > 0 {
		writeError(w, http.StatusUnprocessableEntity, "nothing was restored: cannot restore "+strings.Join(lost, ", "))
		return
	}
	for _, sec := range restore {
		if sec.Type == provisioner.CredentialType {
			sec.OwnerReferences = []metav1.OwnerReference{provisioner.CredentialOwner(c)}
		}
	}
	made, err := s.restoreSecrets(r.Context(), restore)
	names := []string{}
	for _, sec := range made {
		names = append(names, sec.Name)
	}
	if len(names) > 0 {
		s.Log.InfoContext(r.Context(), "restored cluster Secrets", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "secrets", names)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "not every Secret was restored: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"restored": names})
}

// specUpload is a spec as a client sends it.
type specUpload struct {
	Spec string `json:"spec"`
	// Opened holds Secrets the client opened with an identity it keeps offline, so that the
	// private key never reaches the appliance.
	Opened []openedSecret `json:"opened"`
}

// readSpec reads the Cluster and the Secrets of a spec, each of which must belong to it.
func readSpec(w http.ResponseWriter, raw string) (*clusterv1.Cluster, []provisioner.SpecSecret, bool) {
	spec, err := provisioner.ParseClusterSpec([]byte(raw))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return nil, nil, false
	}
	secrets, err := provisioner.ParseSpecSecrets([]byte(raw))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return nil, nil, false
	}
	for i := range secrets {
		if !provisioner.SpecSecretBelongs(spec, &secrets[i]) {
			writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("secret %s/%s does not belong to cluster %s/%s", secrets[i].Namespace, secrets[i].Name, spec.Namespace, spec.Name))
			return nil, nil, false
		}
	}
	return spec, secrets, true
}

// createWith runs the create handler on a request body of its own.
func (s *Server) createWith(r *http.Request, u user, body []byte, query url.Values) *capturedResponse {
	req := r.Clone(r.Context())
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if len(query) > 0 {
		q := req.URL.Query()
		maps.Copy(q, query)
		req.URL.RawQuery = q.Encode()
	}
	got := &capturedResponse{header: http.Header{}}
	s.createCluster(got, req, u)
	return got
}

// openedSecret is a spec's Secret that the client opened itself.
type openedSecret struct {
	Namespace string            `json:"namespace"`
	Name      string            `json:"name"`
	Data      map[string][]byte `json:"data"`
}

// openSpecSecrets opens the Secrets of a spec, and names each one it cannot, with the reason. A
// Secret the client opened is taken as it is, and the appliance's key is tried for the rest.
func (s *Server) openSpecSecrets(in []provisioner.SpecSecret, opened []openedSecret) ([]*corev1.Secret, []string) {
	var restore []*corev1.Secret
	var lost []string
	for i := range in {
		sp := &in[i]
		name := fmt.Sprintf("Secret %s/%s", sp.Namespace, sp.Name)
		if j := slices.IndexFunc(opened, func(o openedSecret) bool { return o.Namespace == sp.Namespace && o.Name == sp.Name }); j >= 0 {
			restore = append(restore, &corev1.Secret{
				Name: sp.Name, Namespace: sp.Namespace, Labels: sp.Labels, Annotations: sp.Annotations, Type: sp.Type, Data: opened[j].Data,
			})
			continue
		}
		if sp.Sealed == "" {
			lost = append(lost, name+" (the file holds no values for it)")
			continue
		}
		if s.Appliance == nil {
			lost = append(lost, name+" ("+appliance.ErrNoSpecKey.Error()+")")
			continue
		}
		plain, err := s.Appliance.OpenSpecSecret(sp.Sealed)
		if err != nil {
			lost = append(lost, name+" ("+err.Error()+")")
			continue
		}
		data := map[string][]byte{}
		if err = json.Unmarshal(plain, &data); err != nil {
			lost = append(lost, name+" (the sealed values are damaged)")
			continue
		}
		restore = append(restore, &corev1.Secret{
			Name: sp.Name, Namespace: sp.Namespace, Labels: sp.Labels, Annotations: sp.Annotations, Type: sp.Type, Data: data,
		})
	}
	return restore, lost
}

// restoreSecrets makes the opened Secrets and returns those it made. A Secret that exists is left as
// it is: it is another cluster's, or a leftover that the controller already uses. One that is refused
// does not stop the rest, and the error names each.
func (s *Server) restoreSecrets(ctx context.Context, secrets []*corev1.Secret) ([]*corev1.Secret, error) {
	if len(secrets) == 0 {
		return nil, nil
	}
	kube := s.currentKube()
	if kube == nil {
		return nil, errors.New("the management cluster does not answer")
	}
	var made []*corev1.Secret
	var failed []error
	for _, sec := range secrets {
		err := kube.Create(ctx, sec)
		switch {
		case apierrors.IsAlreadyExists(err):
			continue
		case err != nil:
			failed = append(failed, fmt.Errorf("secret %s/%s: %w", sec.Namespace, sec.Name, err))
			continue
		}
		made = append(made, sec)
	}
	return made, errors.Join(failed...)
}

// removeSecrets deletes Secrets restoreSecrets made for a cluster that was not created.
func (s *Server) removeSecrets(ctx context.Context, made []*corev1.Secret) {
	kube := s.currentKube()
	if kube == nil {
		return
	}
	for _, sec := range made {
		if err := client.IgnoreNotFound(kube.Delete(ctx, sec)); err != nil {
			s.Log.WarnContext(ctx, "removing a restored Secret of a cluster that was not created", "secret", sec.Namespace+"/"+sec.Name, "error", err)
		}
	}
}
