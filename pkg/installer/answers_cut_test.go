package installer

import (
	"os"
	"path/filepath"
	"testing"
)

// A write cut off leaves a partial file beside the answers, never in their place.
func TestSaveAnswersKeepsTheOldFileWhenCutOff(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "answers.json")
	if err := saveAnswers(path, &Config{DNS: "192.0.2.53"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", []byte("{\"dns\": \"192.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	if a := loadAnswers(path); a == nil || a.DNS != "192.0.2.53" {
		t.Fatalf("answers = %+v", a)
	}
	if err := saveAnswers(path, &Config{DNS: "192.0.2.54"}); err != nil {
		t.Fatal(err)
	}
	if a := loadAnswers(path); a == nil || a.DNS != "192.0.2.54" {
		t.Fatalf("answers after the next save = %+v", a)
	}
}
