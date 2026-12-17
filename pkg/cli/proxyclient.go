package cli

import (
	"net/http"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

func savedProxyClient(applianceDir, proxmoxURL string, timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &appliance.SavedTransport{Dir: applianceDir, ProxmoxURL: proxmoxURL}}
}

func (o *serveOptions) savedReleaseMirror() provisioner.ReleaseMirror {
	if o.a.Dir == "" {
		return provisioner.ReleaseMirror{}
	}
	saved := o.a.SavedSettings()
	if saved == nil {
		return provisioner.ReleaseMirror{}
	}
	return saved.EffectiveReleaseMirror()
}

func savedGuestProxy(a *appliance.Appliance) *templates.GuestProxy {
	saved := a.SavedSettings()
	if saved == nil {
		return nil
	}
	guest := &templates.GuestProxy{CABundle: saved.OutboundCA()}
	if saved.Proxy.Enabled() {
		guest.URL, guest.NoProxy = saved.Proxy.FullURL(), strings.Join(saved.NoProxyList(a.Endpoints()...), ",")
	}
	if !guest.Configured() {
		return nil
	}
	return guest
}
