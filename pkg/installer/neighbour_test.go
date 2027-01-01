package installer

import (
	"context"
	"testing"
)

const (
	ctNet0     = "net0: name=eth0,bridge=vmbr0,hwaddr=BC:24:11:AA:BB:CC,ip=192.0.2.200/24,gw=192.0.2.1\n"
	ghostEntry = "192.0.2.200 lladdr bc:24:11:aa:bb:cc REACHABLE\n"
)

func cleanupOf(t *testing.T, h *harness, entry string) {
	t.Helper()
	h.exec.on("pct config 100", ctNet0)
	h.exec.on("ip neigh show 192.0.2.200 dev vmbr0", entry)
	s := prepared(t, h, Config{PVEEntry: "no"})
	r := h.runner(s, nil)
	r.created = true
	r.address = "192.0.2.200"
	r.Cleanup(context.Background())
}

func TestCleanupDropsTheContainersNeighbour(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	cleanupOf(t, h, ghostEntry)
	if h.exec.count("ip neigh del 192.0.2.200 dev vmbr0") != 1 || h.exec.count("pct destroy 100") != 1 {
		t.Fatalf("want the container destroyed and its entry deleted: %v", h.exec.calls)
	}
	h.exec.on("ip neigh show 192.0.2.200 dev vmbr0", "")
	if got := h.node.CheckAddress(context.Background(), "192.0.2.200", Link{"vmbr0", "", true}); got.Taken() {
		t.Errorf("the retry found the address held: %+v", got)
	}
}

func TestCleanupKeepsAnotherHostsNeighbour(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.take("192.0.2.200")
	cleanupOf(t, h, "192.0.2.200 lladdr 02:00:00:00:00:09 REACHABLE\n")
	if h.exec.count("ip neigh del") != 0 {
		t.Fatalf("another host's entry was deleted: %v", h.exec.calls)
	}
	if got := h.node.CheckAddress(context.Background(), "192.0.2.200", Link{"vmbr0", "", true}); !got.Taken() {
		t.Errorf("a real host's address was free: %+v", got)
	}
}

func TestFailedNeighbourDeleteDoesNotStopCleanup(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.exec.failWith("ip neigh del", "RTNETLINK answers: No such file or directory\n")
	cleanupOf(t, h, ghostEntry)
	if h.exec.count("ip neigh del") != 1 || h.exec.count("pct destroy 100") != 1 {
		t.Fatalf("want a delete tried and the container destroyed: %v", h.exec.calls)
	}
}
