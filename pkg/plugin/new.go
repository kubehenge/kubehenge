package plugin

import (
	"errors"
	"strings"
)

const template = `---
# Replace TITLE, DESCRIPTION, LICENSE and the chart, then run: kubehenge plugin check
apiVersion: kubehenge.dev/v1beta1
kind: PluginFile
name: NAME
version: 0.1.0
requires: ">=0.9.0"
title: TITLE
description: DESCRIPTION
license: LICENSE
addon:
  charts:
    - release: SHORT
      namespace: SHORT
      repository: oci://registry.example.com/charts
      chart: SHORT
      version: 1.0.0@sha256:DIGEST
      values: {}
`

func New(name string) ([]byte, error) {
	var l faults
	l.name("name", name, Outside)
	if len(l) > 0 {
		return nil, errors.New(l[0].String())
	}
	_, short, _ := strings.Cut(name, ".")
	return []byte(strings.NewReplacer("name: NAME", "name: "+name, "SHORT", short).Replace(template)), nil
}
