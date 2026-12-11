package backupstore

import (
	"strings"
	"testing"
)

func TestValidKeyLeavesRoomForTheMetadataName(t *testing.T) {
	t.Parallel()
	for n, ok := range map[int]bool{250: true, 251: false, 255: false} {
		if got := ValidKey("a/" + strings.Repeat("b", n)); got != ok {
			t.Errorf("a part of %d bytes: %v, want %v", n, got, ok)
		}
	}
}
