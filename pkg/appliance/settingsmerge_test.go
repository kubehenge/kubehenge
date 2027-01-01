package appliance

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"
)

func TestRebase(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/settingsmerge.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string    `json:"name"`
		Opened  *Settings `json:"opened"`
		Typed   *Settings `json:"typed"`
		Saved   *Settings `json:"saved"`
		Merged  *Settings `json:"merged"`
		Clashes []string  `json:"clashes"`
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		merged, clashes, err := Rebase(c.Opened, c.Typed, c.Saved)
		if err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if !slices.Equal(clashes, c.Clashes) {
			t.Errorf("%s: clashes %q, want %q", c.Name, clashes, c.Clashes)
		}
		if !reflect.DeepEqual(merged, c.Merged) {
			t.Errorf("%s: merged %+v, want %+v", c.Name, merged, c.Merged)
		}
	}
}
