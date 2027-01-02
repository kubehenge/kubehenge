package ui

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

func TestAStricterPodSecurityLevelNeedsTheRefusedPodsAccepted(t *testing.T) {
	t.Parallel()
	h, _ := healthHarness(t)
	b := h.browser()
	b.signIn("dev@pve")
	const path, stricter = "/api/clusters/default/one", `"variables":{"podSecurity":{"admission":"restricted"}}`

	rec := b.do("PATCH", path, `{`+stricter+`}`)
	expect(t, rec, http.StatusUnprocessableEntity)
	if body := rec.Body.String(); !strings.Contains(body, "would be refused: ") || !strings.Contains(body, assist.ArgumentRefusedPods) {
		t.Errorf("refusal %s", body)
	}
	expect(t, b.do("PATCH", path, `{"acceptRefusedPods":true,`+stricter+`}`), http.StatusOK)
}

func TestAnAssistantAsksBeforeItRefusesPods(t *testing.T) {
	t.Parallel()
	var q *assist.Question
	if err := askRefusedPods(&assist.Args{Body: []byte(`{}`)}, "Pods: 1 would be refused: a/b"); !errors.As(err, &q) || q.Argument != assist.ArgumentRefusedPods {
		t.Errorf("unanswered: %v", err)
	}
	if err := askRefusedPods(&assist.Args{Body: []byte(`{"acceptRefusedPods":true}`)}, ""); err != nil {
		t.Errorf("accepted: %v", err)
	}
	if err := askRefusedPods(&assist.Args{Body: []byte(`{"acceptRefusedPods":false}`)}, ""); !errors.Is(err, errStopped) {
		t.Errorf("declined: %v", err)
	}
}
