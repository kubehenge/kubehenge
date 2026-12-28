package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"
)

func TestAPassingErrorIsNotLoggedAsOne(t *testing.T) {
	t.Parallel()
	var lines []string
	log := quiet(funcr.NewJSON(func(line string) { lines = append(lines, line) }, funcr.Options{})).WithName("a").WithValues("node", "pve2")
	log.Error(context.DeadlineExceeded, "reading")
	log.Error(errors.New("broken"), "writing")
	if len(lines) != 2 || strings.Contains(lines[0], `"error"`) || !strings.Contains(lines[0], `"reason":"context deadline exceeded"`) ||
		!strings.Contains(lines[0], `"node":"pve2"`) || !strings.Contains(lines[1], `"error":"broken"`) {
		t.Errorf("lines = %q", lines)
	}
}
