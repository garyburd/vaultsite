package content

import (
	"bytes"
	"errors"
	"fmt"

	"go.yaml.in/yaml/v4"
)

var bom = []byte("\xEF\xBB\xBF")

// frontMatter records delimiter boundaries without parsing Markdown.
type frontMatter struct {
	// yaml is the text between delimiters, or nil without front matter.
	yaml []byte
	// bodyOffset is the body's byte offset in the file.
	bodyOffset int
	// bodyLine is the 1-based file line on which the body starts.
	bodyLine int
}

// isDelimiter reports whether line, with or without its newline, is "---".
// Delimiters allow trailing spaces, tabs, and CR from Windows line endings.
func isDelimiter(line []byte) bool {
	return string(bytes.TrimRight(line, " \t\r\n")) == "---"
}

var errUnclosed = errors.New("front matter is not closed: no second --- line")

// splitFrontMatter accepts a delimiter on the first line, after an optional BOM.
func splitFrontMatter(data []byte) (frontMatter, error) {
	start := 0
	if bytes.HasPrefix(data, bom) {
		start = len(bom)
	}
	// pos is the offset after the current line; yamlStart is negative until
	// the opening delimiter.
	pos, line, yamlStart := start, 1, -1
	for l := range bytes.Lines(data[start:]) {
		pos += len(l)
		switch {
		case yamlStart >= 0 && isDelimiter(l):
			return frontMatter{yaml: data[yamlStart : pos-len(l)], bodyOffset: pos, bodyLine: line + 1}, nil
		case yamlStart >= 0:
		case isDelimiter(l):
			yamlStart = pos
		default:
			return frontMatter{bodyOffset: start, bodyLine: 1}, nil
		}
		line++
	}
	if yamlStart < 0 {
		// The file is empty.
		return frontMatter{bodyOffset: start, bodyLine: 1}, nil
	}
	return frontMatter{}, errUnclosed
}

// lineError is a problem at a line of the note's file.
type lineError struct {
	line int
	msg  string
}

// yamlErrors converts a YAML error to errors at file lines. YAML line 1 is
// file line 2, after the opening delimiter.
func yamlErrors(err error) []lineError {
	// Recheck error types and messages here and in site.loader.yamlError
	// when upgrading from the YAML v4 release candidate pinned in go.mod.
	if many, ok := errors.AsType[*yaml.LoadErrors](err); ok {
		var out []lineError
		for _, e := range many.Errors {
			out = append(out, lineError{fileLine(e.Mark.Line), e.Message})
		}
		return out
	}
	if one, ok := errors.AsType[*yaml.LoadError](err); ok {
		return []lineError{{fileLine(one.Mark.Line), one.Message}}
	}
	return []lineError{{0, err.Error()}}
}

// fileLine offsets known YAML lines; zero remains unknown.
func fileLine(yamlLine int) int {
	if yamlLine <= 0 {
		return 0
	}
	return yamlLine + 1
}

// properties retains raw metadata and source nodes for diagnostics.
type properties struct {
	meta  map[string]any
	keys  map[string]*yaml.Node // key name to its node
	nodes map[string]*yaml.Node // key name to its value's node

	// options is the value of the vaultsite property, empty if the property
	// is absent or invalid. It is nil in options itself.
	options *properties
	// prefix precedes key names in diagnostics.
	prefix string
	// start is the file line for keys without a node, or zero if unknown.
	start int
}

// newProperties returns empty properties.
func newProperties() *properties {
	return &properties{meta: map[string]any{}, keys: map[string]*yaml.Node{}, nodes: map[string]*yaml.Node{}}
}

// setNodes records the nodes of a mapping's keys and values.
func (p *properties) setNodes(mapping *yaml.Node) {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k, v := mapping.Content[i], mapping.Content[i+1]
		p.keys[k.Value] = k
		p.nodes[k.Value] = v
	}
}

// setOptions sets p.options from the vaultsite property.
func (p *properties) setOptions() []lineError {
	p.options = newProperties()
	p.options.prefix = optionsKey + "."
	p.options.start = p.line(optionsKey)
	switch v := p.meta[optionsKey].(type) {
	case nil:
	case map[string]any:
		p.options.meta = v
		n := p.nodes[optionsKey]
		if n != nil && n.Kind == yaml.AliasNode {
			n = n.Alias
		}
		if n != nil && n.Kind == yaml.MappingNode {
			p.options.setNodes(n)
		}
	default:
		return []lineError{{p.options.start, optionsKey + " must be a mapping of option names to values"}}
	}
	return nil
}

// duplicateKey returns an error if a mapping sets a key twice. The YAML
// package's own error counts lines from the opening delimiter.
func duplicateKey(mapping *yaml.Node) []lineError {
	first := make(map[string]int)
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k := mapping.Content[i]
		if l, dup := first[k.Value]; dup && k.Kind == yaml.ScalarNode {
			return []lineError{{fileLine(k.Line), fmt.Sprintf("key %q is already set on line %d", k.Value, l)}}
		}
		first[k.Value] = fileLine(k.Line)
	}
	return nil
}

// decodeProperties decodes a YAML mapping. Empty front matter yields an empty
// mapping; other YAML types are errors.
func decodeProperties(text []byte) (*properties, []lineError) {
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return nil, yamlErrors(err)
	}
	p := newProperties()
	if len(doc.Content) == 0 || doc.Content[0].Kind == yaml.ScalarNode && doc.Content[0].Tag == "!!null" {
		p.setOptions()
		return p, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, []lineError{{fileLine(root.Line), "front matter must be a mapping of keys to values"}}
	}
	if errs := duplicateKey(root); errs != nil {
		return nil, errs
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if k, v := root.Content[i], root.Content[i+1]; k.Value == optionsKey && v.Kind == yaml.MappingNode {
			if errs := duplicateKey(v); errs != nil {
				return nil, errs
			}
		}
	}
	if err := root.Decode(&p.meta); err != nil {
		return nil, yamlErrors(err)
	}
	if p.meta == nil {
		p.meta = map[string]any{}
	}
	p.setNodes(root)
	errs := p.setOptions()
	for i := 0; i+1 < len(root.Content); i += 2 {
		k := root.Content[i]
		if len(k.Value) > 0 && k.Value[0] == 0 {
			// NUL-prefixed keys are reserved for computed template fields.
			errs = append(errs, lineError{fileLine(k.Line), fmt.Sprintf("key %q starts with a NUL character", k.Value)})
		}
	}
	return p, errs
}

// line finds the value's file line, falling back to the key.
func (p *properties) line(key string) int {
	if n := p.nodes[key]; n != nil && n.Line > 0 {
		return fileLine(n.Line)
	}
	if n := p.keys[key]; n != nil {
		return fileLine(n.Line)
	}
	return p.start
}

// name returns key as diagnostics write it.
func (p *properties) name(key string) string { return p.prefix + key }

// elementLine returns the file line of element i of key's list value.
func (p *properties) elementLine(key string, i int) int {
	if n := p.nodes[key]; n != nil && n.Kind == yaml.SequenceNode && i < len(n.Content) {
		return fileLine(n.Content[i].Line)
	}
	return p.line(key)
}
