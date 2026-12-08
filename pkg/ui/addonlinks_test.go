package ui

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAddonLinksOf(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		vars map[string]string
		want []webLink
	}{
		"none":               {nil, nil},
		"headlamp no host":   {map[string]string{"headlamp": `{"enabled":true}`}, nil},
		"headlamp off":       {map[string]string{"headlamp": `{"enabled":false,"hostname":"h.example.org"}`}, nil},
		"headlamp":           {map[string]string{"headlamp": `{"enabled":true,"hostname":"h.example.org"}`}, []webLink{{"Headlamp", "https://h.example.org"}}},
		"grafana":            {map[string]string{"monitoring": `{"enabled":true,"hostname":"g.example.org"}`}, []webLink{{"Grafana", "https://g.example.org"}}},
		"grafana no host":    {map[string]string{"monitoring": `{"enabled":true}`}, nil},
		"rancher installed":  {map[string]string{"rancher": `{"install":true,"hostname":"r.example.org"}`}, []webLink{{"Rancher", "https://r.example.org"}}},
		"rancher registered": {map[string]string{"rancher": `{"install":false,"hostname":"r.example.org"}`}, nil},
		"argocd default":     {map[string]string{"gitops": `{"enabled":true,"hostname":"a.example.org"}`}, []webLink{{"Argo CD", "https://a.example.org"}}},
		"argocd no host":     {map[string]string{"gitops": `{"enabled":true,"engine":"argocd"}`}, nil},
		"flux with ui":       {map[string]string{"gitops": `{"enabled":true,"engine":"flux","ui":true,"hostname":"f.example.org"}`}, []webLink{{"Flux", "https://f.example.org"}}},
		"flux without ui":    {map[string]string{"gitops": `{"enabled":true,"engine":"flux","hostname":"f.example.org"}`}, nil},
		"gitops off":         {map[string]string{"gitops": `{"enabled":false,"hostname":"a.example.org"}`}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			vars := map[string]json.RawMessage{}
			for k, v := range tc.vars {
				vars[k] = json.RawMessage(v)
			}
			assert.Equal(t, tc.want, addonLinksOf(vars))
		})
	}
}
