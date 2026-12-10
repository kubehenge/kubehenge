package ui

import (
	"net/http"
	"sync"
	"testing"
	"time"
)

// fleetPoolReads is how many reads of pool members the fleet's requests cost, as each of them is
// made at the same time or one after another.
func fleetPoolReads(t *testing.T, requests int, between func(*harness, *browser)) int {
	t.Helper()
	two := cluster("default", "two")
	two.UID = "uid-two"
	h, _ := healthHarness(t, two)
	browsers := make([]*browser, 0, requests)
	for range requests {
		b := h.browser()
		b.signIn("admin@pve")
		browsers = append(browsers, b)
	}
	h.accounts.mu.Lock()
	h.accounts.poolReads = 0
	h.accounts.mu.Unlock()
	var wg sync.WaitGroup
	for _, b := range browsers {
		wg.Go(func() { expect(t, b.do("GET", "/api/fleet/health", ""), http.StatusOK) })
	}
	wg.Wait()
	if between != nil {
		between(h, browsers[0])
	}
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	return h.accounts.poolReads
}

func TestFleetHealthSharesOneRoundOfProxmoxVECallsPerUser(t *testing.T) {
	t.Parallel()
	one := fleetPoolReads(t, 1, nil)
	if one == 0 {
		t.Fatal("a fleet request read no pool members, so the test counts nothing")
	}
	if got := fleetPoolReads(t, 2, nil); got != one {
		t.Errorf("two requests at once made %d pool reads, want the %d of one", got, one)
	}
}

func TestFleetHealthSharedRoundEndsWithTheUsersOwnWrite(t *testing.T) {
	t.Parallel()
	two := cluster("default", "two")
	two.UID = "uid-two"
	h, _ := healthHarness(t, two)
	b := h.browser()
	b.signIn("admin@pve")
	reads := func() int {
		h.accounts.mu.Lock()
		defer h.accounts.mu.Unlock()
		return h.accounts.poolReads
	}
	expect(t, b.do("GET", "/api/fleet/health", ""), http.StatusOK)
	first := reads()
	expect(t, b.do("GET", "/api/fleet/health", ""), http.StatusOK)
	if reads() != first {
		t.Fatalf("a second request within %v read again", fleetHealthShared)
	}
	// Any write of the user's own, even one refused.
	expect(t, b.do("DELETE", "/api/tokens/has%20space", ""), http.StatusUnprocessableEntity)
	expect(t, b.do("GET", "/api/fleet/health", ""), http.StatusOK)
	if reads() == first {
		t.Error("the request after the user's own write took the shared round")
	}
	h.clock = h.clock.Add(fleetHealthShared + time.Second)
	before := reads()
	expect(t, b.do("GET", "/api/fleet/health", ""), http.StatusOK)
	if reads() == before {
		t.Errorf("a request %v on took the shared round", fleetHealthShared)
	}
}
