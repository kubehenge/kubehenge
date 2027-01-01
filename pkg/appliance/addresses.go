package appliance

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	addressesCheckEvery = 15 * time.Second
	refusalGrace        = time.Minute
)

// Refusal tells an API server that does not authorise anyone yet, just after it
// starts, from a right that is missing.
type Refusal struct{ since time.Time }

func (r *Refusal) Passing(err error, now time.Time) bool {
	if !apierrors.IsForbidden(err) {
		r.since = time.Time{}
		return false
	}
	if r.since.IsZero() {
		r.since = now
	}
	return now.Sub(r.since) < refusalGrace
}

func (a *Appliance) KeepAddresses(ctx context.Context) {
	t := time.NewTicker(addressesCheckEvery)
	defer t.Stop()
	failing := ""
	var refused Refusal
	for {
		err := a.recordAddresses(ctx, nil)
		if ctx.Err() != nil {
			return
		}
		failing = a.logAddressesOutcome(failing, &refused, err)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (a *Appliance) logAddressesOutcome(failing string, refused *Refusal, err error) string {
	switch {
	case refused.Passing(err, time.Now()):
		return failing
	case err != nil && err.Error() != failing:
		a.Log.Error("recording the appliance's addresses in the management cluster", "error", err)
		return err.Error()
	case err != nil:
		return failing
	case failing != "":
		a.Log.Info("recording the appliance's addresses in the management cluster works again")
	}
	return ""
}

func (a *Appliance) recordAddresses(ctx context.Context, kube kubernetes.Interface) error {
	if !a.Ready() {
		return nil
	}
	own, holders, err := a.addresses()
	if err != nil {
		return err
	}
	segments, err := a.segments()
	if err != nil {
		return err
	}
	if kube == nil {
		if kube, err = a.interfaceClient(); err != nil {
			return err
		}
	}
	configMaps := kube.CoreV1().ConfigMaps(interfaceNamespace)
	held, err := configMaps.Get(ctx, provisioner.ApplianceAddressesName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading %s/%s: %w", interfaceNamespace, provisioner.ApplianceAddressesName, err)
	}
	want := map[string]string{provisioner.ApplianceAddressesKey: strings.Join(own, ",")}
	var networks []string
	for _, address := range own {
		if segment := segments[holders[address]]; segment != "" {
			networks = append(networks, address+"="+segment)
		}
	}
	if len(networks) > 0 {
		want[provisioner.ApplianceNetworksKey] = strings.Join(networks, ",")
	}
	if holds(held.Data, want) {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"data": want})
	if err != nil {
		return fmt.Errorf("the appliance's addresses: %w", err)
	}
	if _, err := configMaps.Patch(ctx, provisioner.ApplianceAddressesName, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("writing %s/%s: %w", interfaceNamespace, provisioner.ApplianceAddressesName, err)
	}
	a.Log.Info("recorded the appliance's addresses for the clusters' firewalls", "addresses", want[provisioner.ApplianceAddressesKey], "networks", want[provisioner.ApplianceNetworksKey])
	return nil
}

func holds(data, want map[string]string) bool {
	for key, value := range want {
		if got, ok := data[key]; !ok || got != value {
			return false
		}
	}
	return true
}

func (a *Appliance) addresses() ([]string, map[string]string, error) {
	read := a.Addresses
	if read == nil {
		read = interfaceAddresses
	}
	byInterface, err := read()
	if err != nil {
		return nil, nil, err
	}
	v4, v6 := []string{}, []string{}
	holders := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(byInterface)) {
		for _, address := range byInterface[name] {
			ip, err := netip.ParseAddr(address)
			if _, held := holders[address]; held || err != nil {
				continue
			}
			holders[address] = name
			if ip.Is4() {
				v4 = append(v4, address)
			} else {
				v6 = append(v6, address)
			}
		}
	}
	return append(v4, v6...), holders, nil
}

func interfaceAddresses() (map[string][]string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("listing the appliance's network interfaces: %w", err)
	}
	byInterface := map[string][]string{}
	for i := range interfaces {
		if interfaces[i].Flags&net.FlagUp == 0 || interfaces[i].Flags&net.FlagLoopback != 0 {
			continue
		}
		own, err := interfaces[i].Addrs()
		if err != nil {
			return nil, fmt.Errorf("reading the addresses of %s: %w", interfaces[i].Name, err)
		}
		byInterface[interfaces[i].Name] = sourceAddresses(own)
	}
	return byInterface, nil
}

func (a *Appliance) OwnAddresses() []string {
	own, _, err := a.addresses()
	if err != nil {
		return nil
	}
	return own
}

func sourceAddresses(addrs []net.Addr) []string {
	v4, v6 := []string{}, []string{}
	for _, addr := range addrs {
		n, ok := addr.(*net.IPNet)
		if !ok || !n.IP.IsGlobalUnicast() {
			continue
		}
		if ip := n.IP.To4(); ip != nil {
			if !slices.Contains(v4, ip.String()) {
				v4 = append(v4, ip.String())
			}
		} else if !slices.Contains(v6, n.IP.String()) {
			v6 = append(v6, n.IP.String())
		}
	}
	return append(v4, v6...)
}
