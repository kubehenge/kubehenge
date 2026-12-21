package provisioner

import (
	"bytes"
	"io"
	"testing"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
)

func generateX25519(t *testing.T) *age.X25519Identity {
	t.Helper()
	x, err := age.GenerateX25519Identity() //nolint:staticcheck // the keys 0.6 made are the ones under test
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestParseAgeKeyReadsBothKinds(t *testing.T) {
	t.Parallel()
	x := generateX25519(t)
	h, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, secret, recipient string
		fail                    bool
	}{
		{"x25519", x.String() + "\n", x.Recipient().String(), false},
		{"hybrid", h.String(), h.Recipient().String(), false},
		{"junk", "AGE-SECRET-KEY-nope", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key, err := ParseAgeKey(tc.secret)
			if tc.fail {
				if err == nil {
					t.Fatal("junk parsed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var sealed bytes.Buffer
			w, err := age.Encrypt(&sealed, key.Recipient())
			if err == nil {
				_, err = io.WriteString(w, "hello")
			}
			if err == nil {
				err = w.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
			plain, err := age.Decrypt(&sealed, key)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(plain)
			if string(got) != "hello" || key.Recipient().String() != tc.recipient || key.String() != tc.secret[:len(key.String())] {
				t.Errorf("round trip gave %q, recipient %s, secret %s", got, key.Recipient(), key)
			}
		})
	}
}

func TestEtcdSnapshotterTakesWithAnX25519Key(t *testing.T) {
	t.Parallel()
	x := generateX25519(t)
	keys := &corev1.Secret{
		Data: map[string][]byte{
			BackupKeysKeyRepository: []byte("repo"), BackupKeysKeySSEC: bytes.Repeat([]byte("k"), sseCKeyBytes),
			BackupKeysKeyEtcd: []byte(x.String()),
		},
	}
	keys.Namespace, keys.Name = "team-a", BackupKeysSecretName("web")
	f := newEtcdFixture(t, withRequest(etcdCluster(`{"enabled":true,"target":"store","keep":2}`)), keys)
	data := etcdData(300 << 10)
	reconcileEtcd(t, f.snapshotter(&fakeEtcd{data: data}, etcdNow))
	o := f.store.objects[snapshotFolder+"/20261021T120000Z-v1.37.1-rke2r1.db.age"]
	if o == nil {
		t.Fatalf("no snapshot taken: %v", f.store.keys())
	}
	var plain bytes.Buffer
	if _, _, err := DecryptEtcdSnapshot(bytes.NewReader(o.data), x.String(), &plain); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(plain.Bytes(), data) {
		t.Error("the snapshot does not decrypt to what etcd sent")
	}
}
