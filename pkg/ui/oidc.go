package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const oidcVariable = "oidc"

const jsonNull = "null"

func parseOIDC(raw json.RawMessage) ([]appliance.OIDCProvider, error) {
	var providers []appliance.OIDCProvider
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&providers); err != nil {
		return nil, fmt.Errorf("oidc: a list of providers: %w", err)
	}
	if err := provisioner.ValidOIDC(providers); err != nil {
		return nil, fmt.Errorf("oidc: %w", err)
	}
	return providers, nil
}

func classDefault(class *clusterv1.ClusterClass, name string) *apiextensionsv1.JSON {
	for i := range class.Spec.Variables {
		if v := &class.Spec.Variables[i]; v.Name == name {
			return v.Schema.OpenAPIV3Schema.Default
		}
	}
	return nil
}

func classChoices(class *clusterv1.ClusterClass, name string, property ...string) []string {
	for i := range class.Spec.Variables {
		v := &class.Spec.Variables[i]
		if v.Name != name {
			continue
		}
		schema := v.Schema.OpenAPIV3Schema
		for _, p := range property {
			schema = schema.Properties[p]
		}
		if len(schema.Enum) == 0 {
			return nil
		}
		choices := []string{}
		for _, e := range schema.Enum {
			var s string
			if json.Unmarshal(e.Raw, &s) == nil {
				choices = append(choices, s)
			}
		}
		return choices
	}
	return nil
}

func sameJSON(a, b []byte) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	xJSON, errX := json.Marshal(x)
	yJSON, errY := json.Marshal(y)
	return errX == nil && errY == nil && bytes.Equal(xJSON, yJSON)
}

func alreadyTrusted(class *clusterv1.ClusterClass, raw, current json.RawMessage) bool {
	if string(raw) == jsonNull {
		return true
	}
	var given, trusted, now []json.RawMessage
	if json.Unmarshal(raw, &given) != nil {
		return false
	}
	if def := classDefault(class, oidcVariable); def != nil && json.Unmarshal(def.Raw, &trusted) != nil {
		return false
	}
	if current != nil && string(current) != jsonNull && json.Unmarshal(current, &now) == nil {
		trusted = append(trusted, now...)
	}
	for _, g := range given {
		if !slices.ContainsFunc(trusted, func(t json.RawMessage) bool { return sameJSON(g, t) }) {
			return false
		}
	}
	return true
}

func checkOIDC(w http.ResponseWriter, u user, class *clusterv1.ClusterClass, path string, held map[string]bool, raw, current json.RawMessage) bool {
	if string(raw) != jsonNull {
		if _, err := parseOIDC(raw); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return false
		}
	}
	if !alreadyTrusted(class, raw, current) && !held[privKubeconfig] {
		writeError(w, http.StatusForbidden, fmt.Sprintf("%s needs %s on %s to add identity providers", u.ticket.Username, privKubeconfig, path))
		return false
	}
	return true
}
