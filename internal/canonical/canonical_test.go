// SPDX-License-Identifier: AGPL-3.0-only

package canonical

import (
	"encoding/json"
	"testing"
)

func TestCanonicalJSON(t *testing.T) {
	v := map[string]any{
		"z":   1,
		"a":   map[string]any{"b": true, "a": nil},
		"arr": []any{"x", json.Number("2"), int64(3), false},
		"s":   `a"b\c` + "\n\t\x01" + "\u00e9",
	}
	got, err := JSON(v)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":{"a":null,"b":true},"arr":["x",2,3,false],"s":"a\"b\\c\n\t\u0001é","z":1}`
	if string(got) != want {
		t.Fatalf("canonical mismatch:\n got: %s\nwant: %s", got, want)
	}
	if b, err := JSON([]any{}); err != nil || string(b) != "[]" {
		t.Fatalf("empty array: %s %v", b, err)
	}
	if b, err := JSON(map[string]any{}); err != nil || string(b) != "{}" {
		t.Fatalf("empty object: %s %v", b, err)
	}
	if _, err := JSON(json.Number("01")); err == nil {
		t.Fatal("invalid number accepted")
	}
	if _, err := JSON(struct{}{}); err == nil {
		t.Fatal("unsupported type accepted")
	}
}
