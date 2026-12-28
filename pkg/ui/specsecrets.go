package ui

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

var errNoManagementCluster = errors.New("the management cluster does not answer")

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
// finds the keys the cluster was made with instead of making new ones. One that cannot be opened or
// may not be made is left out, and the answer names it. A dry run answers with those that cannot
// be opened and what follows, and writes nothing.
func (s *Server) createFromSpec(w http.ResponseWriter, r *http.Request, u user) {
	if s.refuseCreate(w, r, u) {
		return
	}
	var in specUpload
	if !readObjectJSON(w, r, &in) {
		return
	}
	plan, ok := s.planSpec(w, r, u, &in)
	if !ok {
		return
	}
	spec, restore, skipped := plan.spec, plan.restore, plan.skipped
	for i := range plan.lost {
		skipped = append(skipped, plan.leftOut(i))
	}
	// request is the create the spec stands for, with the access key of its backup target where one
	// was typed.
	request := func() createRequest {
		req := createRequestOf(spec)
		req.BackupKey = in.BackupKey
		return req
	}
	// A dry run applies every check and the user's rights, so that nothing is written for a request
	// the real one refuses.
	check := request()
	for _, sec := range restore {
		check.brought = append(check.brought, sec.Name)
	}
	dry := s.createWith(r, u, &check, url.Values{"dryRun": {metav1.DryRunAll}})
	if dry.status >= http.StatusMultipleChoices {
		dry.relay(w)
		return
	}
	if r.URL.Query().Get("dryRun") == metav1.DryRunAll {
		if len(skipped) > 0 {
			dry.add("skipped", skipped)
		}
		dry.relay(w)
		return
	}
	// A new namespace comes first, as its Secrets may be written only with the role made in it.
	req := request()
	fresh, ok := s.createNamespace(w, r, &req, u)
	if !ok || fresh && !s.makeNamespace(r.Context(), w, &u, req.Namespace) {
		return
	}
	// The mark has the controller give each credential its Cluster as owner, or delete it if none comes.
	mark := rand.Text()
	for _, sec := range restore {
		provisioner.MarkRestored(sec, spec.Name)
		if sec.Type == provisioner.CredentialType {
			sec.Labels[provisioner.CreateRequestKey] = mark
		}
	}
	made, refused, err := s.restoreSecrets(r.Context(), restore)
	if err != nil {
		s.removeSecrets(r.Context(), made)
		writeError(w, http.StatusInternalServerError, "no cluster was created, because its Secrets were not restored: "+err.Error())
		return
	}
	got := s.createWith(r, u, new(request()), nil)
	switch skipped = append(skipped, refused...); {
	case got.status != http.StatusCreated:
		s.removeSecrets(r.Context(), made)
	case len(skipped) > 0:
		got.add("skipped", skipped)
	}
	got.relay(w)
}

// add sets one more field in an answer that is a JSON object.
func (c *capturedResponse) add(field string, values []string) {
	body := map[string]json.RawMessage{}
	if err := json.Unmarshal(c.body.Bytes(), &body); err != nil {
		return
	}
	value, err := json.Marshal(values)
	if err != nil {
		return
	}
	body[field] = value
	raw, err := json.Marshal(body)
	if err != nil {
		return
	}
	c.body.Reset()
	c.body.Write(raw)
}

// restoreClusterSecrets puts back the Secrets of an existing cluster's spec that are missing, and
// the keys that are empty or damaged, with the right to manage the cluster. It leaves every other
// Secret and the Cluster as they are. A spec of an earlier cluster of the name needs earlier.
func (s *Server) restoreClusterSecrets(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	var in struct {
		specUpload

		Earlier bool `json:"earlier"`
	}
	if !readObjectJSON(w, r, &in) {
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
	ids, ok := offlineIdentities(w, in.Identity)
	if !ok {
		return
	}
	secrets, skipped, err := s.belonging(r.Context(), c, secrets)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	wanted, damaged, err := missingSecrets(r.Context(), u.kube, c, secrets)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	if len(wanted) > 0 && !in.Earlier && spec.Annotations[provisioner.ClusterUIDAnnotation] != string(c.UID) {
		writeCertificateError(w, http.StatusPreconditionFailed, "earlierCluster", earlierCluster(c, spec, wanted), specSecretNames(wanted))
		return
	}
	opened, lost := s.openSpecSecrets(r.Context(), u, c.Name, wanted, in.Opened, ids...)
	restore, unfit := restorable(c, opened, damaged)
	for i := range lost {
		skipped = append(skipped, lost[i].String())
	}
	skipped = append(skipped, unfit...)
	made, refused, err := s.restoreSecrets(r.Context(), restore)
	names := []string{}
	for _, sec := range made {
		names = append(names, sec.Name)
	}
	if nerr := noteCredentialStored(r.Context(), u.kube, c, names...); nerr != nil {
		s.Log.WarnContext(r.Context(), "a restored credential is still noted as removed", "cluster", c.Namespace+"/"+c.Name, "error", nerr)
	}
	if len(names) > 0 {
		s.Log.InfoContext(r.Context(), "restored cluster Secrets", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "secrets", names)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "not every Secret was restored: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"restored": names, "skipped": append(skipped, refused...)})
}

func specSecretNames(secrets []provisioner.SpecSecret) []string {
	names := make([]string, len(secrets))
	for i := range secrets {
		names[i] = secrets[i].Name
	}
	return names
}

// earlierCluster is what a restore from the spec of an earlier cluster of the name asks to confirm.
func earlierCluster(c, spec *clusterv1.Cluster, wanted []provisioner.SpecSecret) string {
	made := func(at time.Time, err error) string {
		if err != nil || at.IsZero() {
			return ""
		}
		return ", made " + at.UTC().Format("2006-01-02 15:04 UTC") + ","
	}
	return fmt.Sprintf("the file is the spec of an earlier cluster %s/%s%s not of the one there now%s. Restoring puts back %s. Secrets that are there and whole stay, and so does what their keys encrypted",
		c.Namespace, c.Name, cmp.Or(made(time.Parse(time.RFC3339, spec.Annotations[provisioner.ClusterMadeAnnotation])), ","),
		strings.TrimSuffix(made(c.CreationTimestamp.Time, nil), ","), strings.Join(specSecretNames(wanted), ", "))
}

// missingSecrets are the spec's Secrets the cluster lacks, with those it holds empty or damaged.
func missingSecrets(ctx context.Context, kube client.Reader, c *clusterv1.Cluster, secrets []provisioner.SpecSecret) ([]provisioner.SpecSecret, map[string]*corev1.Secret, error) {
	var wanted []provisioner.SpecSecret
	damaged := map[string]*corev1.Secret{}
	for i := range secrets {
		have := &corev1.Secret{}
		err := kube.Get(ctx, client.ObjectKey{Namespace: secrets[i].Namespace, Name: secrets[i].Name}, have)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return nil, nil, fmt.Errorf("reading Secret %s/%s: %w", secrets[i].Namespace, secrets[i].Name, err)
		case provisioner.KeyIntact(c, have):
			continue
		default:
			damaged[have.Name] = have
		}
		wanted = append(wanted, secrets[i])
	}
	return wanted, damaged, nil
}

// restorable readies the opened Secrets to be written, a damaged one with its value put back.
func restorable(c *clusterv1.Cluster, opened []*corev1.Secret, damaged map[string]*corev1.Secret) ([]*corev1.Secret, []string) {
	var restore []*corev1.Secret
	var skipped []string
	for _, sec := range opened {
		if sec.Type == provisioner.CredentialType {
			sec.OwnerReferences = []metav1.OwnerReference{provisioner.CredentialOwner(c)}
		}
		if have, ok := damaged[sec.Name]; ok {
			if !provisioner.KeyIntact(c, sec) {
				skipped = append(skipped, fmt.Sprintf("Secret %s/%s (the file's copy is damaged too)", sec.Namespace, sec.Name))
				continue
			}
			delete(have.Annotations, provisioner.UnreadableSecretAnnotation)
			have.Data = provisioner.FilledKeys(c, have, sec)
			sec = have
		}
		provisioner.MarkRestored(sec, c.Name)
		restore = append(restore, sec)
	}
	return restore, skipped
}

// belonging splits a spec's Secrets into those that may be restored for the cluster and the names of
// the rest.
func (s *Server) belonging(ctx context.Context, c *clusterv1.Cluster, secrets []provisioner.SpecSecret) ([]provisioner.SpecSecret, []string, error) {
	kube := s.currentKube()
	if kube == nil {
		return nil, nil, errNoManagementCluster
	}
	var clusters clusterv1.ClusterList
	if err := kube.List(ctx, &clusters, client.InNamespace(c.Namespace)); err != nil {
		return nil, nil, fmt.Errorf("listing the clusters: %w", err)
	}
	var keep []provisioner.SpecSecret
	var skipped []string
	for i := range secrets {
		if provisioner.SpecSecretBelongs(c, clusters.Items, &secrets[i]) {
			keep = append(keep, secrets[i])
			continue
		}
		skipped = append(skipped, fmt.Sprintf("Secret %s/%s (does not belong to the cluster)", secrets[i].Namespace, secrets[i].Name))
	}
	return keep, skipped, nil
}

// specUpload is a spec as a client sends it.
type specUpload struct {
	Spec string `json:"spec"`
	// WithoutSecrets is what released command lines send, and changes nothing. An assistant's card
	// asks for no offline key with it.
	WithoutSecrets bool `json:"withoutSecrets"`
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
	lost    []unopenedSecret
	// skipped names the Secrets that do not belong to the cluster.
	skipped []string
}

func (p *specPlan) leftOut(i int) string {
	return p.lost[i].String() + ": " + provisioner.LeftOutEffect(p.spec, p.lost[i].name)
}

func (s *Server) planSpec(w http.ResponseWriter, r *http.Request, u user, in *specUpload) (*specPlan, bool) {
	spec, secrets, ok := readSpec(w, in.Spec)
	if !ok {
		return nil, false
	}
	ids, ok := offlineIdentities(w, in.Identity)
	if !ok {
		return nil, false
	}
	secrets, skipped, err := s.belonging(r.Context(), spec, secrets)
	if err != nil {
		s.kubeError(w, r, err)
		return nil, false
	}
	p := &specPlan{spec: spec, secrets: secrets, skipped: skipped}
	p.restore, p.lost = s.openSpecSecrets(r.Context(), u, spec.Name, secrets, in.Opened, ids...)
	return p, true
}

const notAnIdentity = "the offline key is not an age identity"

func offlineIdentities(w http.ResponseWriter, identity string) ([]age.Identity, bool) {
	if identity == "" {
		return nil, true
	}
	ids, err := appliance.ParseSpecIdentities(strings.NewReader(identity))
	if err != nil {
		// The parser's error may quote the key.
		writeError(w, http.StatusUnprocessableEntity, notAnIdentity)
		return nil, false
	}
	return ids, true
}

var errOpeningTakes = errors.New("opening it takes the recovery key (--identity),")

// readSpec reads the Cluster and the Secrets of a spec.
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
	return spec, secrets, true
}

// createWith runs the create on a request of its own.
func (s *Server) createWith(r *http.Request, u user, create *createRequest, query url.Values) *capturedResponse {
	req := r.Clone(r.Context())
	if len(query) > 0 {
		q := req.URL.Query()
		maps.Copy(q, query)
		req.URL.RawQuery = q.Encode()
	}
	got := &capturedResponse{header: http.Header{}}
	s.create(got, req, u, create)
	return got
}

// openedSecret is a spec's Secret that the client opened itself.
type openedSecret struct {
	Namespace string            `json:"namespace"`
	Name      string            `json:"name"`
	Data      map[string][]byte `json:"data"`
}

// unopenedSecret is a spec's Secret that could not be opened, with the reason.
type unopenedSecret struct {
	namespace, name string
	why             error
}

func (n unopenedSecret) String() string {
	return fmt.Sprintf("Secret %s/%s (%v)", n.namespace, n.name, n.why)
}

// wantsKey says that the Secret failed only for want of its recovery key.
func (n unopenedSecret) wantsKey() bool {
	return errors.Is(n.why, appliance.ErrWrongSpecKey) || errors.Is(n.why, appliance.ErrNoSpecKey)
}

// openSpecSecrets opens the Secrets of the spec of the cluster named, and names each one it cannot.
// A Secret the client opened is taken as it is, and ids and then the appliance's key are tried for
// the rest.
func (s *Server) openSpecSecrets(ctx context.Context, u user, cluster string, in []provisioner.SpecSecret, opened []openedSecret, ids ...age.Identity) ([]*corev1.Secret, []unopenedSecret) {
	var restore []*corev1.Secret
	var lost []unopenedSecret
	for i := range in {
		sp := &in[i]
		data, err := s.openSpecSecret(ctx, u, cluster, sp, opened, ids)
		if err != nil {
			lost = append(lost, unopenedSecret{namespace: sp.Namespace, name: sp.Name, why: err})
			continue
		}
		restore = append(restore, &corev1.Secret{
			Name: sp.Name, Namespace: sp.Namespace, Labels: sp.Labels, Annotations: sp.Annotations, Type: sp.Type, Data: data,
		})
	}
	return restore, lost
}

func (s *Server) openSpecSecret(ctx context.Context, u user, cluster string, sp *provisioner.SpecSecret, opened []openedSecret, ids []age.Identity) (map[string][]byte, error) {
	if j := slices.IndexFunc(opened, func(o openedSecret) bool { return o.Namespace == sp.Namespace && o.Name == sp.Name }); j >= 0 {
		return opened[j].Data, nil
	}
	if sp.Sealed == "" {
		return nil, errors.New("the file holds no values for it")
	}
	var plain []byte
	err := appliance.ErrWrongSpecKey
	if len(ids) > 0 {
		plain, err = appliance.OpenSealedSecret(sp.Sealed, ids...)
	}
	given := err == nil
	if errors.Is(err, appliance.ErrWrongSpecKey) {
		if s.Appliance == nil {
			return nil, appliance.ErrNoSpecKey
		}
		plain, err = s.Appliance.OpenSpecSecret(sp.Sealed)
	}
	if err != nil {
		return nil, err //nolint:wrapcheck // the reason as the answer names it
	}
	data, other, err := sp.OpenedData(cluster, plain)
	if err == nil && other != "" && !given {
		err = s.mayOpenFor(ctx, u, other)
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// mayOpenFor lets the appliance open, under another name, what was sealed for cluster: for an
// administrator and for who may manage that cluster.
func (s *Server) mayOpenFor(ctx context.Context, u user, cluster string) error {
	held, err := s.Accounts.Privileges(ctx, u.ticket, "/")
	if err != nil {
		return fmt.Errorf("reading your rights: %w", err)
	}
	if held.Has(setupPrivileges...) {
		return nil
	}
	ns, name, _ := strings.Cut(cluster, "/")
	pool, err := s.poolPath(ns, name)
	if err != nil {
		return err
	}
	if held, err = s.Accounts.Privileges(ctx, u.ticket, pool); err != nil {
		return fmt.Errorf("reading your rights: %w", err)
	}
	if held[privChange] {
		return nil
	}
	return fmt.Errorf("sealed for cluster %s: %w %s on %s, or an administrator", cluster, errOpeningTakes, privChange, pool)
}

// restoreSecrets writes the opened Secrets and returns those it wrote: a Secret read from the
// cluster is updated, any other is made. A Secret that exists is left as it is: it is another
// cluster's, or a leftover that the controller already uses. It and one the API server refuses are
// named in skipped, and any other failure is the error, which does not stop the rest.
func (s *Server) restoreSecrets(ctx context.Context, secrets []*corev1.Secret) ([]*corev1.Secret, []string, error) {
	if len(secrets) == 0 {
		return nil, nil, nil
	}
	kube := s.currentKube()
	if kube == nil {
		return nil, nil, errNoManagementCluster
	}
	var made []*corev1.Secret
	var skipped []string
	var failed []error
	for _, sec := range secrets {
		var wrote error
		if sec.ResourceVersion == "" {
			wrote = kube.Create(ctx, sec)
		} else {
			wrote = kube.Update(ctx, sec)
		}
		switch {
		case wrote == nil:
			made = append(made, sec)
		case apierrors.IsAlreadyExists(wrote):
			skipped = append(skipped, fmt.Sprintf("Secret %s/%s (exists and is kept)", sec.Namespace, sec.Name))
		case apierrors.IsForbidden(wrote), apierrors.IsInvalid(wrote):
			skipped = append(skipped, fmt.Sprintf("Secret %s/%s (%v)", sec.Namespace, sec.Name, wrote))
		default:
			failed = append(failed, fmt.Errorf("secret %s/%s: %w", sec.Namespace, sec.Name, wrote))
		}
	}
	return made, skipped, errors.Join(failed...)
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
