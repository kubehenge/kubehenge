package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/ui"
)

func TestServeIgnoresTheTestAssistantWithoutDemo(t *testing.T) {
	t.Setenv(demoAssistantEnv, filepath.Join(t.TempDir(), "missing.json"))
	o, conn := serveOptionsIn(t, t.TempDir())
	printed := &syncBuffer{}
	o.stdout = printed
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := o.run(ctx, conn); err != nil || printed.String() != "" {
		t.Errorf("run gave %v and printed %q", err, printed.String())
	}
}

func TestServeDemoRefusesATestAssistantItCannotRead(t *testing.T) {
	t.Setenv(demoAssistantEnv, filepath.Join(t.TempDir(), "missing.json"))
	o := &serveOptions{demo: true, listen: "127.0.0.1:0", listenChanged: true, stderr: &syncBuffer{}}
	o.logs.level = "info"
	if err := o.runDemo(t.Context()); err == nil || !strings.Contains(err.Error(), demoAssistantEnv) {
		t.Errorf("runDemo gave %v", err)
	}
}

func TestServeDemoPrintsTheTestAssistantsKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "assistant.json")
	if err := os.WriteFile(path, []byte(`{"choice":"Ask me first"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(demoAssistantEnv, path)
	printed := &syncBuffer{}
	o := &serveOptions{stdout: printed}
	cleanup, err := ui.SetUpDemo(t.Context(), &o.s, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if err = o.addDemoAssistant(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(printed.String(), "khk_") {
		t.Errorf("printed %q", printed.String())
	}
}
