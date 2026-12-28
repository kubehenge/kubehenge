package ui

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestAnAssistantsSpecCardNamesEveryWorkerPool(t *testing.T) {
	t.Parallel()
	a, _, spec := exported(t)
	cluster, _, _ := strings.Cut(spec, "\n---")
	two := regexp.MustCompile(`(?m)^( *)- class: worker\n +name: md-0\n +replicas: 2`).ReplaceAllString(cluster, "$0\n$1- class: worker\n$1  name: gpu\n$1  replicas: 3")
	if two == cluster {
		t.Fatal(cluster)
	}
	q, err := a.create(t, specBody(t, map[string]any{"spec": strings.Replace(two, "\n  name: web\n", "\n  name: web4\n", 1)}))
	if err != nil {
		t.Fatal(err)
	}
	var got preview
	if err = json.Unmarshal(q.Preview, &got); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, c := range got.Changes {
		if strings.HasPrefix(c.Name, "workers") {
			count, _, _ := strings.Cut(c.New, " ")
			rows = append(rows, c.Name+": "+count)
		}
	}
	slices.Sort(rows)
	if !slices.Equal(rows, []string{"workers in pool gpu: 3", "workers: 2"}) {
		t.Errorf("the card reads %q\n%s", rows, two)
	}
}
