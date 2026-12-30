package manifest

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"

	"gopkg.in/yaml.v3"
)

// source is what has to be read from the compose file itself, before Docker
// runs: Compose makes up a missing name, and it resolves `include` and
// `extends` without a trace in its output, downloading an `include` from git on
// the way.
type source struct {
	Name    string
	Include bool
	Extends []string // services that extend one from another file
}

func readSource(file string) (*source, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, errors.New("nao foi possivel ler o compose")
	}
	s := &source{}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var doc yaml.Node
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		// Walking the nodes does not check what decoding does: repeated keys
		// and anchors that contain themselves.
		var whole any
		if err := doc.Decode(&whole); err != nil {
			return nil, err
		}

		var name any
		switch top := whole.(type) {
		case map[string]any:
			name = top["name"]
		case map[any]any: // some key is not a plain text
			name = top["name"]
		}
		if text, ok := name.(string); ok && text != "" {
			s.Name = text
		}
		s.Include = s.Include || len(lookup(&doc, "include")) > 0
		for _, services := range lookup(&doc, "services") {
			eachPair(services, func(name string, service *yaml.Node) {
				for _, extends := range lookup(service, "extends") {
					if len(lookup(extends, "file")) > 0 {
						s.Extends = append(s.Extends, name)
					}
				}
			})
		}
	}
	slices.Sort(s.Extends)
	s.Extends = slices.Compact(s.Extends)
	return s, nil
}

// lookup returns every value a mapping has for key. A key that `<<` merges in
// counts even if another one would win over it: which one wins is up to
// Compose, and a file that hides a key this way is not worth the doubt.
func lookup(n *yaml.Node, key string) []*yaml.Node {
	var out []*yaml.Node
	eachPair(n, func(k string, v *yaml.Node) {
		if k == key {
			out = append(out, v)
		}
	})
	return out
}

func eachPair(n *yaml.Node, visit func(key string, value *yaml.Node)) {
	switch n = target(n); n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode: // the document, or `<<: [*a, *b]`
		for _, c := range n.Content {
			eachPair(c, visit)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, value := keyText(target(n.Content[i])), n.Content[i+1]
			if key == "<<" {
				eachPair(value, visit)
				continue
			}
			visit(key, value)
		}
	}
}

// keyText decodes the key, because `!!binary aW5jbHVkZQ==` also says `include`.
func keyText(key *yaml.Node) string {
	var s string
	if err := key.Decode(&s); err != nil {
		return key.Value
	}
	return s
}

func target(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}
