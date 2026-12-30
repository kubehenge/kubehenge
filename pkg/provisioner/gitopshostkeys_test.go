package provisioner

import (
	"context"
	"net"
	"testing"
	"time"
)

// A failing sync reads the host's keys only when the engine names the host key, and then once in ten
// minutes.
func TestAFailingSyncReadsTheHostOnlyForAHostKeyError(t *testing.T) {
	t.Parallel()
	host := newSSHHost(t)
	h := newGitOpsHarness(t, `{"enabled":true,"engine":"flux","auth":"deployKey","repository":{"url":"ssh://git@`+host.address+`/a/b.git"}}`)
	now := time.Now().UTC().Truncate(time.Second)
	h.r.Now = func() time.Time { return now }
	h.workload.install()
	h.run()
	reads := func(message string) int32 {
		before := host.conns.Load()
		putSyncObjects(h.workload, flux, "False", message, now.Format(time.RFC3339))
		h.run()
		return host.conns.Load() - before
	}
	if n := reads("authentication required: the key is not added"); n != 0 {
		t.Errorf("another failure connects %d times", n)
	}
	const mismatch = "ssh: handshake failed: knownhosts: key mismatch"
	if n := reads(mismatch); n != 3 {
		t.Errorf("a host key failure connects %d times", n)
	}
	now = now.Add(9 * time.Minute)
	if n := reads(mismatch); n != 0 {
		t.Errorf("within ten minutes it connects %d times", n)
	}
	now = now.Add(2 * time.Minute)
	if n := reads(mismatch); n != 3 {
		t.Errorf("after ten minutes it connects %d times", n)
	}
}

func TestASlowHostHoldsUpNoOtherRead(t *testing.T) {
	t.Parallel()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	reached := make(chan net.Conn, 8)
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			reached <- conn
		}
	}()
	r := &Reconciler{}
	slow := make(chan struct{})
	go func() {
		defer close(slow)
		_, _ = r.readHostKeys(context.Background(), listener.Addr().String())
	}()
	conn := <-reached
	for _, address := range []string{newSSHHost(t).address, listener.Addr().String()} {
		started := time.Now()
		_, _ = r.readHostKeys(t.Context(), address)
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("%s waited %s for a slow host", address, took)
		}
	}
	_ = listener.Close()
	_ = conn.Close()
	<-slow
}

func TestAPartialReadOfHostKeysIsNotKept(t *testing.T) {
	t.Parallel()
	host := newSSHHost(t)
	host.drop.Store(2)
	now := time.Now()
	r := &Reconciler{Now: func() time.Time { return now }}
	if lines, err := r.readHostKeys(t.Context(), host.address); err == nil {
		t.Fatalf("kept %s", lines)
	}
	now = now.Add(time.Minute)
	if lines, err := r.readHostKeys(t.Context(), host.address); err != nil || len(HostKeyFingerprints(lines)) != 1 {
		t.Fatalf("the next try: %s, %v", lines, err)
	}
}

func TestAChangedRepositoryDropsTheHeldHostKeys(t *testing.T) {
	t.Parallel()
	host := newSSHHost(t)
	for name, next := range map[string]string{
		"an unreachable host": `{"enabled":true,"engine":"flux","auth":"deployKey","repository":{"url":"ssh://git@127.0.0.1:1/a/b.git"}}`,
		"existingSecret":      `{"enabled":true,"engine":"flux","auth":"existingSecret","existingSecret":"mine","repository":{"url":"ssh://git@` + host.address + `/a/b.git"}}`,
	} {
		h := newGitOpsHarness(t, `{"enabled":true,"engine":"flux","auth":"deployKey","repository":{"url":"ssh://git@`+host.address+`/a/b.git"}}`)
		h.workload.install()
		h.run()
		keys := h.keys()
		if len(keys.Data[knownHostsKey]) == 0 {
			t.Fatalf("%s: nothing was read", name)
		}
		keys.Data[newKnownHostsKey] = keys.Data[knownHostsKey]
		if err := h.kube.Update(t.Context(), keys); err != nil {
			t.Fatal(err)
		}
		h.setGitOps(next)
		h.run()
		if data := h.keys().Data; len(data[knownHostsKey]) != 0 || len(data[newKnownHostsKey]) != 0 {
			t.Errorf("%s keeps %s %s", name, data[knownHostsKey], data[newKnownHostsKey])
		}
	}
}

func TestAMarkedKnownHostsLineIsNoHostKey(t *testing.T) {
	t.Parallel()
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	keys, err := hostKeysFor("@cert-authority git.example.org "+key+"\n@revoked git.example.org "+key+"\n", "git.example.org:22")
	if err != nil || len(keys) != 0 {
		t.Errorf("%d keys, %v", len(keys), err)
	}
}

func TestAnArgoCDHostThatAnswersLaterIsTriedWithinAMinute(t *testing.T) {
	t.Parallel()
	h := newGitOpsHarness(t, `{"enabled":true,"auth":"deployKey","repository":{"url":"ssh://git@127.0.0.1:1/a/b.git"}}`)
	h.workload.install()
	h.run()
	putSyncObjects(h.workload, argoCD, "True", "", time.Now().UTC().Format(time.RFC3339))
	for range 3 {
		if result := h.run(); result.RequeueAfter > time.Minute {
			t.Fatalf("tried again in %s", result.RequeueAfter)
		}
	}
}
