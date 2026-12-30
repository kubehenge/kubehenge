package provisioner

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // OpenSSH hashes known_hosts names with HMAC-SHA1; no other hash matches them
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The keys of a cluster's GitOps Secret beside it, which Flux's pull Secret shares: the deploy key's
// two halves and the URL it was made for, and of Flux's pull Secret, the repository host's SSH keys.
const (
	identityKey    = "identity"
	identityPubKey = "identity.pub"
	// A rotation's new key waits beside the one in use until the forge takes it.
	pendingIdentityKey    = "pending-identity"
	pendingIdentityPubKey = "pending-identity.pub"
	knownHostsKey         = "known_hosts"
	// What the host presents instead of the held keys, for the user to take.
	newKnownHostsKey = "new_known_hosts"
	urlKey           = "url"
	usernameKey      = "username"
	passwordKey      = "password"
	gitOpsPurpose    = "gitops"
	clientPurpose    = "oidc-client"
	deployKeyComment = "kubehenge"
)

// GitOpsSecretName is the Secret beside a cluster that holds its deploy key and the repository
// host's SSH keys read on first use. The interface shows their public halves.
func GitOpsSecretName(cluster string) string { return cluster + "-gitops" }

// gitOpsState reads what the cluster's GitOps needs before its chart's values are written, and
// makes what is missing of it: a deploy key for the repository and, where the cluster gives none,
// its host's keys.
func (r *Reconciler) gitOpsState(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps) (gitOpsState, error) {
	var state gitOpsState
	if !g.Enabled {
		return state, nil
	}
	var err error
	if state.provider, err = signInProvider(cluster); err != nil {
		return state, err
	}
	switch g.clientSecret() {
	case clientSecretStored:
		_, state.clientSecret, err = r.credential(ctx, cluster, clientPurpose)
		if err != nil {
			return state, err
		}
	case clientSecretExisting:
		state.clientSecret = true
	}
	keys, err := r.ensureGitOpsKeys(ctx, cluster, g)
	if err != nil {
		return state, err
	}
	state.keys, state.knownHosts = keys, cmp.Or(g.KnownHosts, string(keys[knownHostsKey]))
	state.keyPending = len(keys[pendingIdentityKey]) > 0
	state.hostKeysMissing = g.knownHostsNeeded() && state.knownHosts == ""
	return state, nil
}

// ensureGitOpsKeys keeps the cluster's GitOps Secret: a deploy key while the cluster reads its
// repository with one, made again for a new repository, since a forge takes a deploy key for one
// repository only. It stays when GitOps is switched off, so that switching it on again needs no
// new deploy key.
func (r *Reconciler) ensureGitOpsKeys(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps) (map[string][]byte, error) {
	s := &corev1.Secret{Namespace: cluster.Namespace, Name: GitOpsSecretName(cluster.Name)}
	err := r.Client.Get(ctx, client.ObjectKeyFromObject(s), s)
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("reading the cluster's GitOps keys: %w", err)
	}
	if err == nil && g.auth() == gitAuthKey {
		if err = r.switchToAcceptedKey(ctx, cluster, g, s); err != nil {
			return nil, err
		}
	}
	data := maps.Clone(s.Data)
	if data == nil {
		data = map[string][]byte{}
	}
	if g.auth() == gitAuthKey && (len(data[identityKey]) == 0 || string(data[urlKey]) != g.Repository.URL) {
		private, public, err := newDeployKey(deployKeyName(cluster.Namespace, cluster.Name))
		if err != nil {
			return nil, err
		}
		data[identityKey], data[identityPubKey], data[urlKey] = private, public, []byte(g.Repository.URL)
		delete(data, pendingIdentityKey)
		delete(data, pendingIdentityPubKey)
	}
	r.keepHostKeys(ctx, cluster, g, data)
	if maps.EqualFunc(data, s.Data, bytes.Equal) {
		return data, nil
	}
	desired := maps.Clone(data)
	return data, applyOwned(ctx, r.Client, cluster, s, func(got *corev1.Secret) {
		got.Type, got.Data = corev1.SecretTypeOpaque, desired
	})
}

func deployKeyName(namespace, cluster string) string {
	return deployKeyComment + " " + namespace + "/" + cluster
}

// ErrNoDeployKey is a cluster that has no deploy key to replace.
var ErrNoDeployKey = errors.New("the cluster has no deploy key")

// pendingKeyLook is how often the controller asks the forge about a pending key, which no one may
// ever add, and a host whose keys it has not read.
const pendingKeyLook = time.Minute

// switchToAcceptedKey makes the pending deploy key the one in use once the repository's host takes
// it. Until then the cluster keeps reading with the old key. s is read again after a switch.
func (r *Reconciler) switchToAcceptedKey(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps, s *corev1.Secret) error {
	pending, pendingPublic := s.Data[pendingIdentityKey], s.Data[pendingIdentityPubKey]
	if len(pending) == 0 || len(s.Data[identityKey]) == 0 || string(s.Data[urlKey]) != g.Repository.URL {
		return nil
	}
	key := cluster.Namespace + "/" + cluster.Name
	if accepted, err := r.DeployKeyProbes.Accepted(ctx, key, g.WithHostKeys(s.Data), pending, r.ProbeDeployKey); err != nil || !accepted {
		return nil //nolint:nilerr // a host that cannot be asked leaves the pending key for the next look.
	}
	// The pending key may have been replaced since it was read, and then it is not the one the forge took.
	err := applyOwned(ctx, r.Client, cluster, &corev1.Secret{Namespace: s.Namespace, Name: s.Name}, func(got *corev1.Secret) {
		if !bytes.Equal(got.Data[pendingIdentityKey], pending) {
			return
		}
		got.Data[identityKey], got.Data[identityPubKey] = pending, pendingPublic
		delete(got.Data, pendingIdentityKey)
		delete(got.Data, pendingIdentityPubKey)
	})
	if err != nil {
		return err
	}
	if err = r.Client.Get(ctx, client.ObjectKeyFromObject(s), s); err != nil {
		return fmt.Errorf("reading the cluster's GitOps keys: %w", err)
	}
	return nil
}

// RotateDeployKey makes a new deploy key and keeps it beside the one in use, as the pending key, for
// the controller to switch to once the repository's host takes it, so that the cluster is never cut
// off from its repository. A second rotation replaces only the pending key. The rest of the Secret stays.
func RotateDeployKey(ctx context.Context, c client.Client, namespace, cluster string) error {
	s := &corev1.Secret{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: GitOpsSecretName(cluster)}, s); err != nil {
		if apierrors.IsNotFound(err) {
			return ErrNoDeployKey
		}
		return fmt.Errorf("reading the cluster's GitOps keys: %w", err)
	}
	if len(s.Data[identityKey]) == 0 {
		return ErrNoDeployKey
	}
	private, public, err := newDeployKey(deployKeyName(namespace, cluster))
	if err != nil {
		return err
	}
	s.Data[pendingIdentityKey], s.Data[pendingIdentityPubKey] = private, public
	if err := c.Update(ctx, s); err != nil {
		return fmt.Errorf("keeping the cluster's new deploy key: %w", err)
	}
	return nil
}

// UsesDeployKey tells whether the repository is read with a deploy key Kubehenge made.
func (g *GitOps) UsesDeployKey() bool { return g.Enabled && g.auth() == gitAuthKey }

// probeLife is how long a probe's answer serves later callers, so that many viewers of a cluster and
// the controller make one SSH login to the forge between them.
const probeLife = 20 * time.Second

// DeployKeyProbes remembers what DeployKeyAccepted answered per cluster and key for probeLife, in
// memory. The zero value is ready to use.
type DeployKeyProbes struct {
	// Now is the clock. Nil is time.Now.
	Now   func() time.Time
	mu    sync.Mutex
	seen  map[string]probeAnswer
	group singleflight.Group
}

type probeAnswer struct {
	at       time.Time
	accepted bool
	err      error
}

// Accepted is probe's answer for identity, from memory when the same cluster, repository and key
// were asked in the last probeLife. A nil probe is DeployKeyAccepted.
func (p *DeployKeyProbes) Accepted(ctx context.Context, cluster string, g *GitOps, identity []byte, probe func(context.Context, *GitOps, []byte) (bool, error)) (bool, error) {
	if probe == nil {
		probe = DeployKeyAccepted
	}
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	sum := sha256.Sum256(identity)
	key := cluster + "|" + g.Repository.URL + "|" + hex.EncodeToString(sum[:])
	p.mu.Lock()
	for k, a := range p.seen {
		if now().Sub(a.at) >= probeLife {
			delete(p.seen, k)
		}
	}
	a, ok := p.seen[key]
	p.mu.Unlock()
	if ok {
		return a.accepted, a.err
	}
	v, _, _ := p.group.Do(key, func() (any, error) {
		accepted, err := probe(ctx, g, identity)
		fresh := probeAnswer{at: now(), accepted: accepted, err: err}
		if ctx.Err() == nil {
			p.mu.Lock()
			if p.seen == nil {
				p.seen = map[string]probeAnswer{}
			}
			p.seen[key] = fresh
			p.mu.Unlock()
		}
		return fresh, nil
	})
	a, ok = v.(probeAnswer)
	if !ok {
		return false, errors.New("the probe of the repository gave no answer")
	}
	return a.accepted, a.err
}

// probeTimeout bounds the connection to a repository host that DeployKeyAccepted makes.
const probeTimeout = 10 * time.Second

// DeployKeyAccepted tells whether the repository's host lets identity, a deploy key's private
// half, sign in: false, with no error, when the host refuses the key, as a forge does until the
// key is added. It trusts only the host keys the cluster gives, and runs no command.
func DeployKeyAccepted(ctx context.Context, g *GitOps, identity []byte) (bool, error) {
	address, err := sshAddress(g.Repository.URL)
	if err != nil {
		return false, err
	}
	signer, err := ssh.ParsePrivateKey(identity)
	if err != nil {
		return false, fmt.Errorf("reading the deploy key: %w", err)
	}
	trusted, err := hostKeysFor(g.KnownHosts, address)
	if err != nil {
		return false, err
	}
	user := "git"
	if u, perr := url.Parse(g.Repository.URL); perr == nil && u.User.Username() != "" {
		user = u.User.Username()
	}
	config := &ssh.ClientConfig{
		User: user,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			for _, k := range trusted {
				if bytes.Equal(k.Marshal(), key.Marshal()) {
					return nil
				}
			}
			if len(trusted) == 0 {
				return errors.New("the repository host's keys are not read yet")
			}
			return errors.New(hostKeyChangedMessage(trusted, key))
		},
		Timeout: probeTimeout,
	}
	conn, err := (&net.Dialer{Timeout: probeTimeout}).DialContext(ctx, "tcp", address)
	if err != nil {
		return false, fmt.Errorf("reaching the repository: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if err = conn.SetDeadline(time.Now().Add(probeTimeout)); err != nil {
		return false, fmt.Errorf("bounding the connection to the repository: %w", err)
	}
	session, _, _, err := ssh.NewClientConn(conn, address, config)
	if err != nil {
		if strings.Contains(err.Error(), "unable to authenticate") {
			return false, nil
		}
		return false, fmt.Errorf("signing in to the repository: %w", err)
	}
	_ = session.Close()
	return true, nil
}

// hostKeysFor are the keys of known_hosts lines that name address.
func hostKeysFor(knownHosts, address string) ([]ssh.PublicKey, error) {
	host := knownhosts.Normalize(address)
	var keys []ssh.PublicKey
	rest := []byte(knownHosts)
	for len(bytes.TrimSpace(rest)) > 0 {
		marker, hosts, key, _, next, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			return nil, fmt.Errorf("the host keys are not known_hosts lines: %w", err)
		}
		if marker == "" && knownHostsLineMatches(hosts, host) {
			keys = append(keys, key)
		}
		rest = next
	}
	return keys, nil
}

// newDeployKey makes an Ed25519 key pair: the private half in OpenSSH's format, as Flux and Argo
// CD read it, and the public half as a forge takes it, with comment naming the cluster.
func newDeployKey(comment string) ([]byte, []byte, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("making a deploy key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(private, comment)
	if err != nil {
		return nil, nil, fmt.Errorf("writing the deploy key: %w", err)
	}
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		return nil, nil, fmt.Errorf("writing the deploy key's public half: %w", err)
	}
	authorisedKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic))) + " " + comment + "\n"
	return pem.EncodeToMemory(block), []byte(authorisedKey), nil
}

// keepHostKeys keeps in data the keys of the repository's host, read on first use and held from
// then on. Keys the cluster gives take their place, so that taking them out reads the host again.
func (r *Reconciler) keepHostKeys(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps, data map[string][]byte) {
	address, addressErr := sshAddress(g.Repository.URL)
	needed := g.KnownHosts == "" && g.knownHostsNeeded() && addressErr == nil
	if held, err := hostKeysFor(string(data[knownHostsKey]), address); needed && err == nil && len(held) > 0 {
		return
	}
	// Keys of another host, or none this cluster reads with, go at once, with what was offered.
	delete(data, knownHostsKey)
	delete(data, newKnownHostsKey)
	if !needed {
		return
	}
	lines, err := r.readHostKeys(ctx, address)
	if err != nil {
		r.gitOpsWaits(ctx, cluster, "the repository host's SSH keys: "+err.Error()+". Or set gitops.knownHosts")
		return
	}
	data[knownHostsKey] = lines
}

const (
	// firstReadLife is how long a first read's answer stands, so that a host that answers only
	// later is tried again soon.
	firstReadLife = 30 * time.Second
	// compareLife is how long the answer read for a failing sync stands, since forges ban
	// addresses that keep connecting without signing in.
	compareLife = 10 * time.Minute
)

// hostKeyReads remembers what each host answered. Its lock is never held across a connection, and no
// caller waits for another's, so a slow host holds up only the one reading it.
type hostKeyReads struct {
	mu   sync.Mutex
	seen map[string]*hostKeyRead
}

type hostKeyRead struct {
	at    time.Time
	done  bool
	lines []byte
	err   error
}

var errHostKeysPending = errors.New("the repository host's keys are being read")

// readHostKeys reads the keys the host at address presents, one of each type, as known_hosts lines,
// since an engine may ask for any of them. It signs in as nobody.
func (r *Reconciler) readHostKeys(ctx context.Context, address string) ([]byte, error) {
	return r.hostKeysWithin(ctx, "first "+address, address, firstReadLife)
}

// hostKeysWithin is dialHostKeys' answer, from memory when key was read within life.
func (r *Reconciler) hostKeysWithin(ctx context.Context, key, address string, life time.Duration) ([]byte, error) {
	h := &r.hostKeys
	h.mu.Lock()
	if e := h.seen[key]; e != nil {
		if !e.done {
			h.mu.Unlock()
			return nil, errHostKeysPending
		}
		if r.now().Sub(e.at) < life {
			h.mu.Unlock()
			return e.lines, e.err
		}
	}
	if h.seen == nil {
		h.seen = map[string]*hostKeyRead{}
	}
	e := &hostKeyRead{}
	h.seen[key] = e
	h.mu.Unlock()
	lines, err := dialHostKeys(ctx, address)
	h.mu.Lock()
	defer h.mu.Unlock()
	e.at, e.done, e.lines, e.err = r.now(), true, lines, err
	if ctx.Err() != nil {
		delete(h.seen, key)
	}
	return lines, err
}

// dialHostKeys asks the host for its key of each type. It is an error unless every type is answered
// or refused as not offered, so that no part of the host's keys is ever held.
func dialHostKeys(ctx context.Context, address string) ([]byte, error) {
	var lines []byte
	var refused error
	for _, algorithms := range [][]string{
		{ssh.KeyAlgoED25519},
		{ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521},
		{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
	} {
		line, err := dialHostKey(ctx, address, algorithms)
		var notOffered *ssh.AlgorithmNegotiationError
		switch {
		case errors.As(err, &notOffered):
			refused = err
		case err != nil:
			return nil, err
		default:
			lines = append(lines, line...)
		}
	}
	if len(lines) == 0 {
		return nil, refused
	}
	return lines, nil
}

// dialHostKey is the known_hosts line of the key the host presents for algorithms.
func dialHostKey(ctx context.Context, address string, algorithms []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("reaching the repository: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		if err = conn.SetDeadline(deadline); err != nil {
			return nil, fmt.Errorf("bounding the connection to the repository: %w", err)
		}
	}
	var line []byte
	session, _, _, err := ssh.NewClientConn(conn, address, &ssh.ClientConfig{
		User:              "git",
		HostKeyAlgorithms: algorithms,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			line = []byte(knownhosts.Line([]string{address}, key) + "\n")
			return errHostKeyRead
		},
	})
	if err == nil {
		_ = session.Close()
	}
	if errors.Is(err, errHostKeyRead) {
		return line, nil
	}
	return nil, fmt.Errorf("reading the repository host's keys: %w", err)
}

var errHostKeyRead = errors.New("the host key is read")

// hostKeyChanged reports whether a host that presents served is no longer the one of held: it
// presents another key of a held type, or none that is held. It returns the new key's index in served,
// or -1.
func hostKeyChanged(held, served []ssh.PublicKey) int {
	var shared bool
	for i, s := range served {
		var sameType, same bool
		for _, h := range held {
			if h.Type() == s.Type() {
				sameType = true
				same = same || bytes.Equal(h.Marshal(), s.Marshal())
			}
		}
		if sameType && !same {
			return i
		}
		shared = shared || same
	}
	if shared || len(served) == 0 {
		return -1
	}
	return 0
}

// hostKeyChangedMessage names the held key of the new one's type, else the first, and the new one.
func hostKeyChangedMessage(held []ssh.PublicKey, served ssh.PublicKey) string {
	old := held[0]
	for _, h := range held {
		if h.Type() == served.Type() {
			old = h
			break
		}
	}
	return fmt.Sprintf("The repository's host key changed from %s to %s.", ssh.FingerprintSHA256(old), ssh.FingerprintSHA256(served))
}

// checkHostKey reads the keys of the repository's host and says, where they are no longer the held
// ones, what changed. It keeps the new ones for the user to take, unless the cluster gives its own.
func (r *Reconciler) checkHostKey(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps, knownHosts string) (string, error) {
	address, err := sshAddress(g.Repository.URL)
	if err != nil {
		return "", nil //nolint:nilerr // a repository not reached over SSH has no host key.
	}
	held, err := hostKeysFor(knownHosts, address)
	if err != nil || len(held) == 0 {
		return "", nil //nolint:nilerr // nothing is held to compare with.
	}
	lines, err := r.hostKeysWithin(ctx, "compare "+address, address, compareLife)
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("not comparing the repository host's keys", "error", err.Error())
		return "", nil
	}
	served, err := hostKeysFor(string(lines), address)
	if err != nil {
		return "", err
	}
	changed := hostKeyChanged(held, served)
	if changed < 0 {
		return "", r.offerHostKeys(ctx, cluster, nil)
	}
	message := hostKeyChangedMessage(held, served[changed])
	if g.KnownHosts != "" {
		return message + " If expected, update gitops.knownHosts.", nil
	}
	return message + " If expected, choose Trust new key.", r.offerHostKeys(ctx, cluster, lines)
}

// offerHostKeys keeps lines beside the held keys as the ones to take, or none.
func (r *Reconciler) offerHostKeys(ctx context.Context, cluster *clusterv1.Cluster, lines []byte) error {
	s := &corev1.Secret{}
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: GitOpsSecretName(cluster.Name)}, s)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the cluster's GitOps keys: %w", err)
	}
	if bytes.Equal(s.Data[newKnownHostsKey], lines) {
		return nil
	}
	if lines == nil {
		delete(s.Data, newKnownHostsKey)
	} else {
		s.Data[newKnownHostsKey] = lines
	}
	if err = r.Client.Update(ctx, s); err != nil {
		return fmt.Errorf("keeping the repository host's new keys: %w", err)
	}
	return nil
}

// ErrHostKeyOffer is a trust of keys the host no longer offers.
var ErrHostKeyOffer = errors.New("the host's new key changed or is gone. Check it again")

// TrustHostKey takes the offered keys in place of the held ones. shown are the fingerprints the
// user saw, with or without their key type: each must still be offered, and each offered key must
// be one of them or held already.
func TrustHostKey(ctx context.Context, c client.Client, namespace, cluster string, shown []string) error {
	s := &corev1.Secret{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: GitOpsSecretName(cluster)}, s); err != nil {
		return fmt.Errorf("reading the cluster's GitOps keys: %w", err)
	}
	offered, held := HostKeyFingerprints(s.Data[newKnownHostsKey]), HostKeyFingerprints(s.Data[knownHostsKey])
	names := func(shown, key string) bool { return key == shown || strings.HasSuffix(key, " "+shown) }
	gone := slices.ContainsFunc(shown, func(f string) bool {
		return !slices.ContainsFunc(offered, func(key string) bool { return names(f, key) })
	})
	unseen := slices.ContainsFunc(offered, func(key string) bool {
		return !slices.Contains(held, key) && !slices.ContainsFunc(shown, func(f string) bool { return names(f, key) })
	})
	if len(offered) == 0 || gone || unseen {
		return ErrHostKeyOffer
	}
	s.Data[knownHostsKey] = s.Data[newKnownHostsKey]
	delete(s.Data, newKnownHostsKey)
	if err := c.Update(ctx, s); err != nil {
		return fmt.Errorf("keeping the repository host's new keys: %w", err)
	}
	return nil
}

// WithHostKeys is g trusting the keys the GitOps Secret's data holds, unless it gives its own.
func (g *GitOps) WithHostKeys(data map[string][]byte) *GitOps {
	with := *g
	with.KnownHosts = cmp.Or(g.KnownHosts, string(data[knownHostsKey]))
	return &with
}

// HostKeys are the fingerprints of the repository host's trusted keys and of new ones it presents.
func (g *GitOps) HostKeys(data map[string][]byte) ([]string, []string) {
	if g.KnownHosts != "" {
		return HostKeyFingerprints([]byte(g.KnownHosts)), nil
	}
	return HostKeyFingerprints(data[knownHostsKey]), HostKeyFingerprints(data[newKnownHostsKey])
}

// checkKnownHosts holds the host keys a cluster gives for its repository to known_hosts lines
// that parse, at least one of them for the repository's host, hashed or not, as the engines look
// it up.
func checkKnownHosts(knownHosts, repositoryURL string) error {
	address, err := sshAddress(repositoryURL)
	if err != nil {
		return err
	}
	host := knownhosts.Normalize(address)
	matched := false
	rest := []byte(knownHosts)
	for len(bytes.TrimSpace(rest)) > 0 {
		marker, hosts, _, _, next, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			return fmt.Errorf("the host keys are not known_hosts lines: %w", err)
		}
		if marker != "revoked" && knownHostsLineMatches(hosts, host) {
			matched = true
		}
		rest = next
	}
	if !matched {
		return fmt.Errorf("no host key is for %s, the repository's host", host)
	}
	return nil
}

// knownHostsLineMatches tells whether a known_hosts line's patterns name host, as OpenSSH reads
// them: one of them does, and none of those negated with ! does.
func knownHostsLineMatches(patterns []string, host string) bool {
	matched := false
	for _, p := range patterns {
		if negated, ok := strings.CutPrefix(p, "!"); ok {
			if knownHostMatches(negated, host) {
				return false
			}
			continue
		}
		matched = matched || knownHostMatches(p, host)
	}
	return matched
}

// knownHostMatches tells whether a known_hosts host pattern names host, which is in the form
// knownhosts.Normalize gives: plainly, with OpenSSH's wildcards, or hashed as its HashKnownHosts
// writes it.
func knownHostMatches(pattern, host string) bool {
	salt, sum, ok := strings.Cut(strings.TrimPrefix(pattern, "|1|"), "|")
	if !ok || !strings.HasPrefix(pattern, "|1|") {
		if !strings.ContainsAny(pattern, "*?") {
			return pattern == host
		}
		wild := strings.NewReplacer(`\*`, ".*", `\?`, ".").Replace(regexp.QuoteMeta(pattern))
		matched, err := regexp.MatchString("^"+wild+"$", host)
		return err == nil && matched
	}
	rawSalt, err := base64.StdEncoding.DecodeString(salt)
	if err != nil {
		return false
	}
	rawSum, err := base64.StdEncoding.DecodeString(sum)
	if err != nil {
		return false
	}
	mac := hmac.New(sha1.New, rawSalt)
	_, _ = mac.Write([]byte(host))
	return hmac.Equal(mac.Sum(nil), rawSum)
}

// HostKeyFingerprints are the SHA256 fingerprints of the keys in known_hosts lines, as ssh-keygen
// shows them, by key type.
func HostKeyFingerprints(knownHosts []byte) []string {
	var prints []string
	rest := knownHosts
	for len(rest) > 0 {
		_, _, key, _, next, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			break
		}
		prints = append(prints, key.Type()+" "+ssh.FingerprintSHA256(key))
		rest = next
	}
	return prints
}

// credential reads the cluster's user credential of purpose, and whether it is there with every
// value the purpose holds.
func (r *Reconciler) credential(ctx context.Context, cluster *clusterv1.Cluster, purpose string) (map[string][]byte, bool, error) {
	p, ok := CredentialPurposeNamed(purpose)
	if !ok {
		return nil, false, fmt.Errorf("no credential purpose %q", purpose)
	}
	s := &corev1.Secret{}
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: CredentialName(cluster.Name, purpose)}, s)
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading the cluster's %s credential: %w", purpose, err)
	}
	// The interface writes only Secrets of this type and label, so that a Secret of another kind
	// under the same name is never taken for a credential.
	if s.Type != CredentialType || s.Labels[CredentialLabel] != purpose {
		return nil, false, nil
	}
	for _, k := range p.Keys {
		if len(s.Data[k]) == 0 {
			return nil, false, nil
		}
	}
	return s.Data, true, nil
}
