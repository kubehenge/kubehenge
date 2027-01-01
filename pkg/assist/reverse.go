package assist

import (
	_ "embed"
	"encoding/json"
	"slices"
)

type Reverse struct {
	Change string `json:"change"`
	New    string `json:"new"`
	Button string `json:"button"`
	Title  string `json:"title"`
}

//go:embed reverses.json
var reverses []byte

var Reverses = func() map[string][]Reverse {
	var all map[string][]Reverse
	if err := json.Unmarshal(reverses, &all); err != nil {
		panic(err)
	}
	return all
}()

type previewed struct {
	Changes []previewedChange `json:"changes"`
}

type previewedChange struct {
	Name string `json:"name"`
	New  string `json:"new"`
}

func ReverseOf(action string, preview json.RawMessage) (Reverse, bool) {
	var p previewed
	if json.Unmarshal(preview, &p) != nil {
		return Reverse{}, false
	}
	for _, r := range Reverses[action] {
		if slices.ContainsFunc(p.Changes, func(c previewedChange) bool {
			return (r.Change == "" || c.Name == r.Change) && c.New == r.New
		}) {
			return r, true
		}
	}
	return Reverse{}, false
}
