package ui

import "encoding/json"

// webLink is the address of an add-on's web interface.
type webLink struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// addonLinksOf lists the web interfaces of the add-ons the cluster has on and serves at a host name.
func addonLinksOf(vars map[string]json.RawMessage) []webLink {
	type settings struct {
		Enabled  bool   `json:"enabled"`
		Install  bool   `json:"install"`
		Engine   string `json:"engine"`
		UI       bool   `json:"ui"`
		Hostname string `json:"hostname"`
	}
	var links []webLink
	add := func(variable string, name func(settings) string) {
		var s settings
		if json.Unmarshal(vars[variable], &s) != nil || s.Hostname == "" {
			return
		}
		if n := name(s); n != "" {
			links = append(links, webLink{Name: n, URL: "https://" + s.Hostname})
		}
	}
	// The shared Headlamp has the plain name, so this one says where it is.
	add("headlamp", func(s settings) string { return pick(s.Enabled, "Headlamp at "+s.Hostname) })
	add("monitoring", func(s settings) string { return pick(s.Enabled, "Grafana") })
	add("rancher", func(s settings) string { return pick(s.Install, "Rancher") })
	add(gitopsVariable, func(s settings) string {
		switch {
		case !s.Enabled:
			return ""
		case s.Engine == "flux":
			return pick(s.UI, "Flux")
		default:
			return "Argo CD"
		}
	})
	return links
}

func pick(on bool, name string) string {
	if on {
		return name
	}
	return ""
}
