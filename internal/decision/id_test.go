package decision

import "testing"

func TestNewIDShape(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		id, err := NewID(KindDecision)
		if err != nil {
			t.Fatal(err)
		}
		if len(id) != 14 || id[:2] != "D-" {
			t.Fatalf("bad id %q", id)
		}
		if k, ok := ParseID(id); !ok || k != KindDecision {
			t.Fatalf("ParseID(%q) = %v, %v", id, k, ok)
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}

func TestParseIDRejects(t *testing.T) {
	for _, s := range []string{"", "D-", "D-7K3F9Q", "Z-7K3F9Q2M8X4C", "D-7K3F9Q2M8X4I", "D-7K3F9Q2M8X4CC", "D_7K3F9Q2M8X4C"} {
		if _, ok := ParseID(s); ok {
			t.Errorf("ParseID(%q) accepted", s)
		}
	}
}
