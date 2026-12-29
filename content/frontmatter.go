package content

import (
	"bytes"
	"crypto/sha256"
	"errors"

	"go.yaml.in/yaml/v4"

	"github.com/garyburd/vaultsite/site"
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
	// sum is the hash of the whole file, set by readProperties.
	sum [sha256.Size]byte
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

// fileLine offsets known YAML lines, since YAML line 1 is file line 2, after
// the opening delimiter. Zero remains unknown.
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

// setNodes records the nodes of a mapping's keys and values. It reports a key
// that is set twice and returns false.
func (p *properties) setNodes(mapping *yaml.Node, ps *problems) bool {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k, v := mapping.Content[i], mapping.Content[i+1]
		if first, dup := p.keys[k.Value]; dup && k.Kind == yaml.ScalarNode {
			// The yaml package's own error counts lines from the opening delimiter.
			ps.errorf(fileLine(k.Line), "key %q is already set on line %d", k.Value, fileLine(first.Line))
			return false
		}
		p.keys[k.Value] = k
		p.nodes[k.Value] = v
	}
	return true
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

// decodeProperties decodes a YAML mapping. Empty front matter yields an empty
// mapping. It reports other YAML types and malformed YAML, and returns nil.
func decodeProperties(text []byte, ps *problems) *properties {
	yamlErrors := func(err error) {
		for _, e := range site.YAMLErrors(err) {
			ps.errorf(fileLine(e.Line), "%s", e.Message)
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		yamlErrors(err)
		return nil
	}
	p := newProperties()
	p.options = newProperties()
	p.options.prefix = optionsKey + "."
	if len(doc.Content) == 0 || doc.Content[0].Kind == yaml.ScalarNode && doc.Content[0].Tag == "!!null" {
		return p
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		ps.errorf(fileLine(root.Line), "front matter must be a mapping of keys to values")
		return nil
	}
	if !p.setNodes(root, ps) {
		return nil
	}
	n := resolveAlias(p.nodes[optionsKey])
	if n != nil && n.Kind == yaml.MappingNode && !p.options.setNodes(n, ps) {
		return nil
	}
	if err := root.Decode(&p.meta); err != nil {
		yamlErrors(err)
		return nil
	}
	if p.meta == nil {
		p.meta = map[string]any{}
	}
	p.options.start = p.line(optionsKey)
	switch v := p.meta[optionsKey].(type) {
	case nil:
	case map[string]any:
		p.options.meta = v
	default:
		ps.errorf(p.options.start, "%s must be a mapping of option names to values", optionsKey)
	}
	return p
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
	if n := resolveAlias(p.nodes[key]); n != nil && n.Kind == yaml.SequenceNode && i < len(n.Content) {
		return fileLine(n.Content[i].Line)
	}
	return p.line(key)
}
