package provisioner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// Rotating keeps the key in use and makes a new one beside it, the pending key, which a second
// rotation replaces. The rest of the Secret stays. A cluster with no key has none to replace.
func TestRotateDeployKey(t *testing.T) {
	t.Parallel()
	old, oldPublic, err := newDeployKey("old")
	if err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		Namespace: "team-a", Name: "web-gitops",
		Data: map[string][]byte{identityKey: old, identityPubKey: oldPublic, urlKey: []byte("ssh://git@git.example.org/a/b.git")},
	}
	c := fake.NewClientBuilder().WithObjects(secret).Build()
	read := func() map[string][]byte {
		t.Helper()
		got := &corev1.Secret{}
		if getErr := c.Get(t.Context(), client.ObjectKeyFromObject(secret), got); getErr != nil {
			t.Fatal(getErr)
		}
		return got.Data
	}
	if err = RotateDeployKey(t.Context(), c, "team-a", "web"); err != nil {
		t.Fatal(err)
	}
	first := read()
	if !bytes.Equal(first[identityKey], old) || !bytes.Equal(first[identityPubKey], oldPublic) || string(first[urlKey]) != "ssh://git@git.example.org/a/b.git" {
		t.Fatalf("the key in use after rotating: %v", first)
	}
	public, comment, _, _, err := ssh.ParseAuthorizedKey(first[pendingIdentityPubKey])
	signer, signerErr := ssh.ParsePrivateKey(first[pendingIdentityKey])
	if err != nil || signerErr != nil || !bytes.Equal(public.Marshal(), signer.PublicKey().Marshal()) || comment != "kubehenge team-a/web" {
		t.Fatalf("the pending halves: %v, %v, %q", err, signerErr, comment)
	}
	if err = RotateDeployKey(t.Context(), c, "team-a", "web"); err != nil {
		t.Fatal(err)
	}
	second := read()
	if bytes.Equal(second[pendingIdentityKey], first[pendingIdentityKey]) || !bytes.Equal(second[identityKey], old) {
		t.Fatalf("a second rotation: pending kept %v, key in use kept %v", bytes.Equal(second[pendingIdentityKey], first[pendingIdentityKey]), bytes.Equal(second[identityKey], old))
	}

	empty := fake.NewClientBuilder().Build()
	if err := RotateDeployKey(t.Context(), empty, "team-a", "web"); !errors.Is(err, ErrNoDeployKey) {
		t.Fatalf("rotating where there is no Secret: %v", err)
	}
}

// The controller switches to the pending key once the repository's host takes it, and not before.
func TestPendingDeployKeyIsSwitchedToOnceAccepted(t *testing.T) {
	t.Parallel()
	const repo = "ssh://git@git.example.org/a/b.git"
	old, oldPublic, err := newDeployKey("old")
	if err != nil {
		t.Fatal(err)
	}
	pending, pendingPublic, err := newDeployKey("new")
	if err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		Namespace: "team-a", Name: "web-gitops",
		Data: map[string][]byte{identityKey: old, identityPubKey: oldPublic, pendingIdentityKey: pending, pendingIdentityPubKey: pendingPublic, urlKey: []byte(repo)},
	}
	r, c := newReconciler(t, &fakeCloud{}, secret)
	taken := false
	r.ProbeDeployKey = func(_ context.Context, _ *GitOps, identity []byte) (bool, error) {
		return taken && bytes.Equal(identity, pending), nil
	}
	now := time.Now()
	r.DeployKeyProbes.Now = func() time.Time { return now }
	g := &GitOps{Enabled: true, Auth: gitAuthKey, Repository: GitRepository{URL: repo}}
	web := cluster()

	keys, err := r.ensureGitOpsKeys(t.Context(), web, g)
	if err != nil || !bytes.Equal(keys[identityKey], old) || !bytes.Equal(keys[pendingIdentityKey], pending) {
		t.Fatalf("before the forge takes it: %v, %v", keys, err)
	}
	taken, now = true, now.Add(probeLife)
	if keys, err = r.ensureGitOpsKeys(t.Context(), web, g); err != nil {
		t.Fatal(err)
	}
	got := &corev1.Secret{}
	if err = c.Get(t.Context(), client.ObjectKeyFromObject(secret), got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(keys[identityKey], pending) || !bytes.Equal(got.Data[identityKey], pending) || !bytes.Equal(got.Data[identityPubKey], pendingPublic) || len(got.Data[pendingIdentityKey]) != 0 {
		t.Fatalf("once it does: %v", got.Data)
	}
}

// Many callers asking about one key make one login to the forge for a while, and a new key is asked at once.
func TestDeployKeyProbesAnswerOnceForAWhile(t *testing.T) {
	t.Parallel()
	asked := 0
	probe := func(context.Context, *GitOps, []byte) (bool, error) {
		asked++
		return false, nil
	}
	now := time.Now()
	p := &DeployKeyProbes{Now: func() time.Time { return now }}
	g := &GitOps{Repository: GitRepository{URL: "ssh://git@git.example.org/a/b.git"}}
	for range 5 {
		if _, err := p.Accepted(t.Context(), "team-a/web", g, []byte("one"), probe); err != nil {
			t.Fatal(err)
		}
	}
	if asked != 1 {
		t.Fatalf("5 callers made %d logins", asked)
	}
	if _, _ = p.Accepted(t.Context(), "team-a/web", g, []byte("two"), probe); asked != 2 {
		t.Fatalf("a new key was served an answer for the old one: %d logins", asked)
	}
	now = now.Add(probeLife)
	if _, _ = p.Accepted(t.Context(), "team-a/web", g, []byte("one"), probe); asked != 3 {
		t.Fatalf("after the answer expired: %d logins", asked)
	}
}

// The repository host answers with the key once the forge holds it, and refuses it before.
func TestDeployKeyAccepted(t *testing.T) {
	t.Parallel()
	private, _, err := newDeployKey("test")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	authorised := signer.PublicKey()
	hostPublic, hostPrivate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPrivate)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewPublicKey(hostPublic)
	if err != nil {
		t.Fatal(err)
	}
	var allowed ssh.PublicKey
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	config := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if allowed != nil && bytes.Equal(key.Marshal(), allowed.Marshal()) {
			return &ssh.Permissions{}, nil
		}
		return nil, errors.New("unknown key")
	}}
	config.AddHostKey(hostSigner)
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				if sc, _, _, serveErr := ssh.NewServerConn(conn, config); serveErr == nil {
					_ = sc.Close()
				}
			}()
		}
	}()
	address := listener.Addr().String()
	g := &GitOps{Enabled: true, Repository: GitRepository{URL: "ssh://git@" + address + "/a/b.git"}, KnownHosts: knownhosts.Line([]string{address}, hostKey) + "\n"}

	ok, err := DeployKeyAccepted(t.Context(), g, private)
	if err != nil || ok {
		t.Fatalf("before the forge holds the key: %v, %v", ok, err)
	}
	allowed = authorised
	if ok, err = DeployKeyAccepted(t.Context(), g, private); err != nil || !ok {
		t.Fatalf("once it does: %v, %v", ok, err)
	}
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := ssh.NewPublicKey(other)
	if err != nil {
		t.Fatal(err)
	}
	g.KnownHosts = knownhosts.Line([]string{address}, otherKey) + "\n"
	if ok, err = DeployKeyAccepted(t.Context(), g, private); err == nil || ok {
		t.Fatalf("a host whose key the cluster does not give: %v, %v", ok, err)
	}
}
