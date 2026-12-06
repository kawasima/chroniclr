package corpus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// ParseYAML reads the JSON-compatible YAML subset Chroniclr accepts and
// returns it as a generic JSON value (map[string]any, []any, string,
// json.Number, bool). It rejects anchors, aliases, explicit tags, merge
// keys, non-string and duplicate keys, null and multiple documents.
//
// Plain scalars are resolved by the YAML 1.2 core schema here, not by the
// YAML library, so YAML 1.1 forms (yes, 0b11, 1_000) stay text.
func ParseYAML(data []byte) (any, error) {
	loader, err := yaml.NewLoader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := loader.Load(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("empty document")
		}
		return nil, err
	}
	var extra yaml.Node
	if err := loader.Load(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("multiple YAML documents are not allowed")
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	return fromYAML(root)
}

func fromYAML(n *yaml.Node) (any, error) {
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
			k := n.Content[i]
			if k.Kind == yaml.ScalarNode && k.Tag == "!!merge" {
				return nil, fmt.Errorf("line %d: merge keys are not allowed", k.Line)
			}
			kv, err := fromYAML(k)
			if err != nil {
				return nil, err
			}
			key, ok := kv.(string)
			if !ok {
				return nil, fmt.Errorf("line %d: mapping keys must be strings", k.Line)
			}
			if _, dup := m[key]; dup {
				return nil, fmt.Errorf("line %d: duplicate key %q", k.Line, key)
			}
			v, err := fromYAML(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			m[key] = v
		}
		return m, nil
	case yaml.SequenceNode:
		s := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := fromYAML(c)
			if err != nil {
				return nil, err
			}
			s = append(s, v)
		}
		return s, nil
	case yaml.ScalarNode:
		if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return n.Value, nil
		}
		v, err := resolvePlain(n.Value)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n.Line, err)
		}
		return v, nil
	}
	return nil, fmt.Errorf("line %d: unsupported YAML node", n.Line)
}

// YAML 1.2 core schema forms of plain scalars.
var (
	coreNull  = regexp.MustCompile(`^(null|Null|NULL|~|)$`)
	coreTrue  = regexp.MustCompile(`^(true|True|TRUE)$`)
	coreFalse = regexp.MustCompile(`^(false|False|FALSE)$`)
	coreInt   = regexp.MustCompile(`^([-+]?[0-9]+|0o[0-7]+|0x[0-9a-fA-F]+)$`)
	coreFloat = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)
	coreInf   = regexp.MustCompile(`^([-+]?\.(inf|Inf|INF)|\.(nan|NaN|NAN))$`)
)

func resolvePlain(s string) (any, error) {
	switch {
	case coreNull.MatchString(s):
		return nil, errors.New("null is not allowed; leave the field out")
	case coreTrue.MatchString(s):
		return true, nil
	case coreFalse.MatchString(s):
		return false, nil
	case coreInt.MatchString(s):
		v, base := s, 10
		switch {
		case strings.HasPrefix(s, "0o"):
			v, base = s[2:], 8
		case strings.HasPrefix(s, "0x"):
			v, base = s[2:], 16
		}
		i, err := strconv.ParseInt(v, base, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a 64-bit integer", s)
		}
		return json.Number(strconv.FormatInt(i, 10)), nil
	case coreFloat.MatchString(s):
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a finite number", s)
		}
		return json.Number(strconv.FormatFloat(f, 'g', -1, 64)), nil
	case coreInf.MatchString(s):
		return nil, fmt.Errorf("%q is not a finite number", s)
	}
	return s, nil
}

// ParseJSON reads exactly one JSON value under the same rules as ParseYAML:
// duplicate keys and null are rejected, numbers are kept as json.Number.
func ParseJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := jsonValue(dec, "")
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the JSON value")
	}
	return v, nil
}

func jsonValue(dec *json.Decoder, path string) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		if err == io.EOF {
			return nil, errors.New("expected a JSON value")
		}
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			m := map[string]any{}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key := kt.(string)
				if _, dup := m[key]; dup {
					return nil, fmt.Errorf("%s: duplicate key %q", orRoot(path), key)
				}
				v, err := jsonValue(dec, path+"/"+key)
				if err != nil {
					return nil, err
				}
				m[key] = v
			}
			_, err := dec.Token()
			return m, err
		case '[':
			s := []any{}
			for i := 0; dec.More(); i++ {
				v, err := jsonValue(dec, fmt.Sprintf("%s/%d", path, i))
				if err != nil {
					return nil, err
				}
				s = append(s, v)
			}
			_, err := dec.Token()
			return s, err
		}
	case nil:
		return nil, fmt.Errorf("%s: null is not allowed; leave the field out", orRoot(path))
	}
	return tok, nil
}

func orRoot(path string) string {
	if path == "" {
		return "/"
	}
	return path
}

// EncodeYAML serializes v deterministically: struct field order, 2-space
// indentation, no line folding, block scalars for multi-line text.
func EncodeYAML(v any) ([]byte, error) {
	var buf bytes.Buffer
	d, err := yaml.NewDumper(&buf, yaml.WithIndent(2), yaml.WithLineWidth(-1))
	if err != nil {
		return nil, err
	}
	var n yaml.Node
	if err := n.Encode(v); err != nil {
		return nil, err
	}
	quotePlain(&n)
	if err := d.Dump(&n); err != nil {
		return nil, err
	}
	if err := d.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// quotePlain quotes every string the encoder would write plain that
// ParseYAML would not read back as that string: the encoder decides by its
// own rules, which differ at the edges, such as a number too large for a
// float, and the reader's are the ones that count.
func quotePlain(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" {
		// The style is the dumper's to choose, as when it dumps a value.
		n.Style = 0
		if v, err := resolvePlain(n.Value); err != nil || v != any(n.Value) {
			n.Style = yaml.SingleQuotedStyle
		}
	}
	for _, c := range n.Content {
		quotePlain(c)
	}
}
