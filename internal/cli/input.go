package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// readObject reads one JSON object from stdin under the corpus input rules:
// no duplicate keys, no null.
func readObject(env Env) (map[string]any, error) {
	data, err := io.ReadAll(env.Stdin)
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, errors.New("expected a JSON object on stdin")
	}
	v, err := corpus.ParseJSON(data)
	if err != nil {
		return nil, fmt.Errorf("invalid input: %w", err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("invalid input: expected a JSON object")
	}
	return m, nil
}

// forbid rejects fields that chroniclr fills in itself.
func forbid(m map[string]any, keys ...string) error {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return fmt.Errorf("%s is assigned by chroniclr; leave it out", k)
		}
	}
	return nil
}

func objects(v any) []map[string]any {
	arr, _ := v.([]any)
	var out []map[string]any
	for _, e := range arr {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// completeDecision fills what chroniclr assigns to a decision read from
// input: its recorder, default force and claim status, and the local IDs
// of criteria, options and claims that have none.
func completeDecision(m map[string]any, rec decision.Recorded) error {
	if err := forbid(m, "id", "recorded"); err != nil {
		return err
	}
	if _, ok := m["force"]; !ok {
		m["force"] = string(decision.ForcePrecedent)
	}
	for _, cl := range objects(m["claims"]) {
		if p, ok := cl["provenance"].(map[string]any); ok {
			if _, has := p["recordedBy"]; has {
				return errors.New("claims[].provenance.recordedBy is assigned by chroniclr; leave it out")
			}
			p["recordedBy"] = rec.By
		}
		if _, ok := cl["status"]; !ok {
			cl["status"] = "unverified"
		}
	}
	assignLocalIDs(m, "criteria", "K")
	assignLocalIDs(m, "options", "O")
	assignLocalIDs(m, "claims", "C")
	return setRecorded(m, rec)
}

// assignLocalIDs numbers the entries of m[field] that have no id, after the
// numbers already used.
func assignLocalIDs(m map[string]any, field, prefix string) {
	used := map[string]bool{}
	items := objects(m[field])
	for _, it := range items {
		if id, ok := it["id"].(string); ok {
			used[id] = true
		}
	}
	n := 0
	for _, it := range items {
		if _, ok := it["id"]; ok {
			continue
		}
		for {
			n++
			if id := fmt.Sprintf("%s%d", prefix, n); !used[id] {
				it["id"] = id
				used[id] = true
				break
			}
		}
	}
}

func setRecorded(m map[string]any, rec decision.Recorded) error {
	g, err := corpus.ToGeneric(rec)
	if err != nil {
		return err
	}
	m["recorded"] = g
	return nil
}

// decodeInput checks a completed input against the record's schema and rules.
func decodeInput(k decision.Kind, m map[string]any, id string, v corpus.Record) error {
	m["id"] = id
	if err := corpus.DecodeRecord(k, m, v); err != nil {
		return fmt.Errorf("invalid input: %w", err)
	}
	return nil
}
