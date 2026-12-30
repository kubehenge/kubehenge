package ui

import (
	"strings"
	"testing"
	"time"
)

func TestLargeSettingsAndSpecsAreRead(t *testing.T) {
	t.Parallel()
	_, admin := preflightHarness(t)
	h := newHarness(t, backingUp(time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC))...)
	dev := h.browser()
	dev.signIn("dev@pve")
	for _, route := range []struct {
		b            *browser
		method, path string
	}{
		{dev, "POST", "/api/clusters"},
		{dev, "POST", "/api/cluster-specs"},
		{dev, "POST", "/api/clusters/default/one/secrets"},
		{dev, "PATCH", "/api/clusters/default/one"},
		{dev, "POST", "/api/clusters/default/one/plan"},
		{admin, "POST", "/api/setup"},
		{admin, "POST", "/api/setup/check"},
		{admin, "POST", "/api/setup/site-ca-roll"},
	} {
		for _, c := range []struct {
			size    int
			refused bool
		}{{300 << 10, false}, {maxObjectBody, true}} {
			rec := route.b.do(route.method, route.path, `{"unknown":"`+strings.Repeat("a", c.size)+`"}`)
			if refused := strings.Contains(rec.Body.String(), "the body is larger than"); refused != c.refused {
				t.Errorf("%s %s with %d bytes: %d %.200s", route.method, route.path, c.size, rec.Code, rec.Body)
			}
			if !c.refused && !strings.Contains(rec.Body.String(), "unknown field") {
				t.Errorf("%s %s did not read the body: %d %.200s", route.method, route.path, rec.Code, rec.Body)
			}
		}
	}
}
