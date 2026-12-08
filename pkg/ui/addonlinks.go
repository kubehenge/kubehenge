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
	add := func(variable, name string, on func(settings) bool) {
		var s settings
		if json.Unmarshal(vars[variable], &s) != nil || s.Hostname == "" || !on(s) {
			return
		}
		links = append(links, webLink{Name: name, URL: "https://" + s.Hostname})
	}
	add("headlamp", "Headlamp", func(s settings) bool { return s.Enabled })
	add("monitoring", "Grafana", func(s settings) bool { return s.Enabled })
	add("rancher", "Rancher", func(s settings) bool { return s.Install })
	add(gitopsVariable, "Flux", func(s settings) bool { return s.Enabled && s.Engine == "flux" && s.UI })
	add(gitopsVariable, "Argo CD", func(s settings) bool { return s.Enabled && s.Engine != "flux" })
	return links
}
