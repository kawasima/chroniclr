package corpus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// DecodeYAML decodes the JSON-compatible YAML subset Chroniclr accepts into v.
// Anchors, aliases, explicit tags, merge keys, non-string keys and multiple
// documents are rejected. Unknown fields are rejected by DecodeJSON.
func DecodeYAML(data []byte, v any) error {
	loader, err := yaml.NewLoader(bytes.NewReader(data))
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := loader.Load(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("empty document")
		}
		return err
	}
	var extra yaml.Node
	if err := loader.Load(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return err
		}
		return errors.New("multiple YAML documents are not allowed")
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	generic, err := toJSONValue(root)
	if err != nil {
		return err
	}
	if err := checkKeysOf(generic, v); err != nil {
		return err
	}
	raw, err := json.Marshal(generic)
	if err != nil {
		return err
	}
	return decodeStrict(raw, v)
}

// DecodeJSON decodes a single JSON value into v, rejecting unknown fields and trailing data.
func DecodeJSON(data []byte, v any) error {
	if t := reflect.TypeOf(v); t != nil && t.Kind() == reflect.Pointer && t.Elem().Kind() != reflect.Interface {
		var generic any
		if err := json.Unmarshal(data, &generic); err != nil {
			return err
		}
		if err := checkKeysOf(generic, v); err != nil {
			return err
		}
	}
	return decodeStrict(data, v)
}

// checkKeysOf checks generic's keys against the type v points to.
func checkKeysOf(generic, v any) error {
	t := reflect.TypeOf(v)
	if t == nil || t.Kind() != reflect.Pointer || t.Elem().Kind() == reflect.Interface {
		return nil
	}
	return checkKeys(generic, t.Elem(), "")
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after JSON value")
	}
	return nil
}

func toJSONValue(n *yaml.Node) (any, error) {
	if n.Anchor != "" {
		return nil, fmt.Errorf("line %d: anchors are not allowed", n.Line)
	}
	if n.Style&yaml.TaggedStyle != 0 {
		return nil, fmt.Errorf("line %d: explicit tags are not allowed", n.Line)
	}
	switch n.Kind {
	case yaml.AliasNode:
		return nil, fmt.Errorf("line %d: aliases are not allowed", n.Line)
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, val := n.Content[i], n.Content[i+1]
			if k.Anchor != "" || k.Style&yaml.TaggedStyle != 0 {
				return nil, fmt.Errorf("line %d: anchors and tags are not allowed on keys", k.Line)
			}
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				if k.Tag == "!!merge" {
					return nil, fmt.Errorf("line %d: merge keys are not allowed", k.Line)
				}
				return nil, fmt.Errorf("line %d: mapping keys must be strings", k.Line)
			}
			if _, dup := m[k.Value]; dup {
				return nil, fmt.Errorf("line %d: duplicate key %q", k.Line, k.Value)
			}
			cv, err := toJSONValue(val)
			if err != nil {
				return nil, err
			}
			m[k.Value] = cv
		}
		return m, nil
	case yaml.SequenceNode:
		s := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			cv, err := toJSONValue(c)
			if err != nil {
				return nil, err
			}
			s = append(s, cv)
		}
		return s, nil
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!null":
			return nil, fmt.Errorf("line %d: null is not allowed; leave the field out", n.Line)
		case "!!bool":
			return strconv.ParseBool(n.Value)
		case "!!int":
			if !coreInt.MatchString(n.Value) {
				return n.Value, nil // a YAML 1.1 form such as 1_000 or 0b11 is text in YAML 1.2
			}
			return yamlInt(n)
		case "!!float":
			if coreInt.MatchString(n.Value) {
				return yamlInt(n) // an integer just past the resolver's range, such as math.MinInt64
			}
			if !coreFloat.MatchString(n.Value) {
				if strings.Contains(strings.ToLower(n.Value), "inf") || strings.Contains(strings.ToLower(n.Value), "nan") {
					return nil, fmt.Errorf("line %d: %q is not a finite number", n.Line, n.Value)
				}
				return n.Value, nil
			}
			f, err := strconv.ParseFloat(n.Value, 64)
			if err != nil {
				return nil, fmt.Errorf("line %d: %q is not a finite number", n.Line, n.Value)
			}
			return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), nil
		default: // !!str, !!timestamp and anything else stays text
			return n.Value, nil
		}
	default:
		return nil, fmt.Errorf("line %d: unsupported YAML node", n.Line)
	}
}

// YAML 1.2 core schema number forms.
var (
	coreInt   = regexp.MustCompile(`^([-+]?[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+)$`)
	coreFloat = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)
)

// yamlInt converts a YAML 1.2 core integer to a JSON number.
func yamlInt(n *yaml.Node) (any, error) {
	v, base := n.Value, 10
	switch {
	case strings.HasPrefix(v, "0o"):
		v, base = v[2:], 8
	case strings.HasPrefix(v, "0x"):
		v, base = v[2:], 16
	}
	i, err := strconv.ParseInt(v, base, 64)
	if err != nil {
		return nil, fmt.Errorf("line %d: %q is not a 64-bit integer", n.Line, n.Value)
	}
	return json.Number(strconv.FormatInt(i, 10)), nil
}

// EncodeYAML serializes v deterministically: struct field order, 2-space
// indentation, no line folding, block scalars for multi-line text.
func EncodeYAML(v any) ([]byte, error) {
	var buf bytes.Buffer
	d, err := yaml.NewDumper(&buf, yaml.WithIndent(2), yaml.WithLineWidth(-1))
	if err != nil {
		return nil, err
	}
	if err := d.Dump(v); err != nil {
		return nil, err
	}
	if err := d.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
