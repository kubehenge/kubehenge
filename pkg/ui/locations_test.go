package ui

import (
	"testing"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestAChangedLocationAddressTakesItsTrustFromTheRequest(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		request  appliance.LocationRequest
		insecure bool
	}{
		"new address":       {request: appliance.LocationRequest{URL: "new.example.org"}},
		"new and unchecked": {request: appliance.LocationRequest{URL: "new.example.org", Insecure: true}, insecure: true},
		"now trusted":       {request: appliance.LocationRequest{Trusted: true}},
		"only another name": {request: appliance.LocationRequest{DisplayName: "Berlin"}, insecure: true},
	} {
		record := &appliance.LocationRecord{ID: "berlin", Spec: provisioner.LocationSpec{URL: "https://old.example.org:8006", Insecure: true}}
		got, err := changedRecord(record, nil, &locationBody{LocationRequest: c.request})
		if err != nil || got.Spec.Insecure != c.insecure {
			t.Errorf("%s: insecure %v, %v", name, got.Spec.Insecure, err)
		}
	}
}

func TestTheSignInOfAFormServesItsPersonOnce(t *testing.T) {
	t.Parallel()
	var held formSignIns
	at := signInAt{person: "ada@pve", address: "https://berlin.example.org:8006"}
	handle := held.keep(&formSignIn{at: at})
	other := at
	other.person = "bob@pve"
	if _, ok := held.take(handle, other); ok {
		t.Error("another person got it")
	}
	if _, ok := held.take(handle, at); !ok {
		t.Error("its person did not get it")
	}
	if _, ok := held.take(handle, at); ok {
		t.Error("it served twice")
	}
}
