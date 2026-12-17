//go:build integration && !windows

package integration

const EndsChildrenItself = false

func OwnChildren() error { return nil }

func EndChildren() error { return nil }
