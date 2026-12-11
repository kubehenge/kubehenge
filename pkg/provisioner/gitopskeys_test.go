package provisioner

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// Rotating replaces the deploy key's two halves and keeps the rest of the Secret. A cluster with
// no key has none to replace.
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
	if err = RotateDeployKey(t.Context(), c, "team-a", "web"); err != nil {
		t.Fatal(err)
	}
	got := &corev1.Secret{}
	if err = c.Get(t.Context(), client.ObjectKeyFromObject(secret), got); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got.Data[identityKey], old) || bytes.Equal(got.Data[identityPubKey], oldPublic) || string(got.Data[urlKey]) != "ssh://git@git.example.org/a/b.git" {
		t.Fatalf("the Secret after rotating: %v", got.Data)
	}
	public, comment, _, _, err := ssh.ParseAuthorizedKey(got.Data[identityPubKey])
	signer, signerErr := ssh.ParsePrivateKey(got.Data[identityKey])
	if err != nil || signerErr != nil || !bytes.Equal(public.Marshal(), signer.PublicKey().Marshal()) || comment != "kubehenge team-a/web" {
		t.Fatalf("the new halves: %v, %v, %q", err, signerErr, comment)
	}

	empty := fake.NewClientBuilder().Build()
	if err := RotateDeployKey(t.Context(), empty, "team-a", "web"); !errors.Is(err, ErrNoDeployKey) {
		t.Fatalf("rotating where there is no Secret: %v", err)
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
