package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"filippo.io/age"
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
	var in specUpload
	if !readJSON(w, r, &in) {
		return
	}
	plan, no := s.planSpec(&in)
	if no == nil && len(plan.lost) > 0 && !in.WithoutSecrets {
		no = &previewRefusal{Status: http.StatusUnprocessableEntity, Message: plan.cannotRestore()}
	}
	if no != nil {
		writeError(w, no.Status, no.Message)
		return
	}
	spec, restore := plan.spec, plan.restore
	for _, sec := range restore {
		provisioner.MarkRestored(sec, spec.Name)
	}
	req := createRequestOf(spec)
	req.BackupKey = in.BackupKey
	body, err := json.Marshal(req)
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

// specUpload is what creating a cluster from an exported spec takes.
type specUpload struct {
	Spec           string `json:"spec"`
	WithoutSecrets bool   `json:"withoutSecrets"`
	// Opened holds Secrets the client opened with an identity it keeps offline, so that the
	// private key never reaches the appliance.
	Opened []openedSecret `json:"opened"`
	// Identity is an offline age identity for this one request, never kept or logged.
	Identity  string            `json:"identity"`
	BackupKey map[string]string `json:"backupKey"`
}

// specPlan is a spec that was read, with its Secrets opened.
type specPlan struct {
	spec    *clusterv1.Cluster
	secrets []provisioner.SpecSecret
	restore []*corev1.Secret
	lost    []string
	// keyOpens says that an offline key may open every one of the lost Secrets.
	keyOpens bool
}

func (p *specPlan) cannotRestore() string {
	return "cannot restore " + strings.Join(p.lost, ", ") + ". Send withoutSecrets to create the cluster without them"
}

func (s *Server) planSpec(in *specUpload) (*specPlan, *previewRefusal) {
	refused := func(why string) (*specPlan, *previewRefusal) {
		return nil, &previewRefusal{Status: http.StatusUnprocessableEntity, Message: why}
	}
	spec, err := provisioner.ParseClusterSpec([]byte(in.Spec))
	if err != nil {
		return refused(err.Error())
	}
	secrets, err := provisioner.ParseSpecSecrets([]byte(in.Spec))
	if err != nil {
		return refused(err.Error())
	}
	for i := range secrets {
		if !provisioner.SpecSecretBelongs(spec, &secrets[i]) {
			return refused(fmt.Sprintf("secret %s/%s does not belong to cluster %s/%s", secrets[i].Namespace, secrets[i].Name, spec.Namespace, spec.Name))
		}
	}
	var ids []age.Identity
	if in.Identity != "" {
		if ids, err = appliance.ParseSpecIdentities(strings.NewReader(in.Identity)); err != nil {
			// The parser's error may quote the key.
			return refused(notAnIdentity)
		}
	}
	p := &specPlan{spec: spec, secrets: secrets}
	var keyless int
	p.restore, p.lost, keyless = s.openSpecSecrets(secrets, in.Opened, ids...)
	p.keyOpens = keyless == len(p.lost)
	return p, nil
}

const notAnIdentity = "the offline key is not an age identity"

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
// Secret the client opened is taken as it is, and ids and then the appliance's key are tried for
// the rest. keyless counts those that failed only for want of their key.
func (s *Server) openSpecSecrets(in []provisioner.SpecSecret, opened []openedSecret, ids ...age.Identity) (restore []*corev1.Secret, lost []string, keyless int) {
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
		plain, err := s.openSealed(sp.Sealed, ids)
		if err != nil {
			if errors.Is(err, appliance.ErrWrongSpecKey) || errors.Is(err, appliance.ErrNoSpecKey) {
				keyless++
			}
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
	return restore, lost, keyless
}

func (s *Server) openSealed(sealed string, ids []age.Identity) ([]byte, error) {
	if len(ids) > 0 {
		if plain, err := appliance.OpenSealedSecret(sealed, ids...); !errors.Is(err, appliance.ErrWrongSpecKey) {
			return plain, err //nolint:wrapcheck // the reason as the answer names it
		}
	}
	if s.Appliance == nil {
		return nil, appliance.ErrNoSpecKey
	}
	return s.Appliance.OpenSpecSecret(sealed) //nolint:wrapcheck // the reason as the answer names it
}

// restoreSecrets makes the opened Secrets and returns those it made. A Secret that exists is left as
// it is: it is another cluster's, or a leftover that the controller already uses.
func (s *Server) restoreSecrets(ctx context.Context, secrets []*corev1.Secret) ([]*corev1.Secret, error) {
	if len(secrets) == 0 {
		return nil, nil
	}
	kube := s.currentKube()
	if kube == nil {
		return nil, errors.New("the management cluster does not answer")
	}
	var made []*corev1.Secret
	for _, sec := range secrets {
		err := kube.Create(ctx, sec)
		switch {
		case apierrors.IsAlreadyExists(err):
			continue
		case err != nil:
			return made, fmt.Errorf("secret %s/%s: %w", sec.Namespace, sec.Name, err)
		}
		made = append(made, sec)
	}
	return made, nil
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
