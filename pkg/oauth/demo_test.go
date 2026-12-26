package oauth

import (
	"testing"
	"time"
)

func TestAHeldRequestDoesNotRunOut(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	s := &Server{config: Config{Now: func() time.Time { return now }, Public: func() string { return "" }}, pending: map[string]*pending{}}
	s.Hold("held", "Notebook", "http://127.0.0.1:33418/callback")
	now = now.AddDate(1, 0, 0)
	got, err := s.Pending("held", "admin@pve")
	if err != nil || got.Name != "Notebook" || got.Host != "127.0.0.1:33418" || !got.Loopback {
		t.Errorf("held request %+v: %v", got, err)
	}
}
