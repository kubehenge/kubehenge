package plugin

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/signature"
)

func FuzzCheck(f *testing.F) {
	f.Add([]byte(filled(f)))
	f.Add([]byte("a: &a [*a]"))
	f.Add([]byte("apiVersion: kubehenge.dev/v1beta1\nkind: PluginFile\naddon: {charts: [null], settings: {a: &s {b: 1}, c: *s}}"))
	f.Fuzz(func(_ *testing.T, raw []byte) {
		Check(raw, Official)
	})
}

func FuzzReadIndex(f *testing.F) {
	key, trusted := testKey(f)
	f.Add([]byte(index("1", digest64)))
	f.Add([]byte("apiVersion: kubehenge.dev/v1beta1\nkind: PluginIndexFile\nplugins: [null]"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		ix, err := ReadIndex(raw, signature.Sign(raw, key), trusted, Outside)
		if err == nil {
			if got, warnings := Accept(ix, ix); got.Serial != ix.Serial || len(warnings) != 0 {
				t.Errorf("an index read again: %v", warnings)
			}
		}
	})
}

func FuzzSerial(f *testing.F) {
	f.Add("1", "2")
	f.Add("9223372036854775807", "-1")
	key, trusted := testKey(f)
	f.Fuzz(func(t *testing.T, a, b string) {
		read := func(serial string) *Index {
			raw := []byte(index(serial, digest64))
			ix, err := ReadIndex(raw, signature.Sign(raw, key), trusted, Outside)
			if err != nil {
				return nil
			}
			return ix
		}
		held, next := read(a), read(b)
		if held == nil || next == nil {
			return
		}
		if got, _ := Accept(held, next); got.Serial != max(held.Serial, next.Serial) {
			t.Errorf("held %d, read %d, now %d", held.Serial, next.Serial, got.Serial)
		}
	})
}

func FuzzSignature(f *testing.F) {
	key, trusted := testKey(f)
	raw := []byte(filled(f))
	f.Add(raw, signature.Sign(raw, key))
	f.Add([]byte("x"), "not base64\n\n====")
	f.Fuzz(func(t *testing.T, data []byte, sig string) {
		if _, err := Read(data, sig, trusted, Outside); err == nil && !bytes.Equal(data, raw) {
			t.Errorf("took a signature for %q", data)
		}
	})
}

func FuzzRefs(f *testing.F) {
	f.Add([]byte(`{"$ref":"#/a","properties":{"b":{"$ref":"https://example.com/s"}}}`))
	f.Add([]byte(`[{"$schema":"::","$dynamicRef":1}]`))
	f.Fuzz(func(_ *testing.T, raw []byte) {
		var doc any
		if json.Unmarshal(raw, &doc) == nil {
			var l faults
			l.refs("settings", doc)
		}
	})
}
