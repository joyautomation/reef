package manifest

import (
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Lines tells on which line of a YAML file something is.
type Lines struct {
	doc *yaml.Node
	x   *fields
}

// LinesOf reads the file, nil when it isn't one that CheckYAML takes. A nil Lines knows no line.
func LinesOf(raw []byte) *Lines {
	if CheckYAML(raw) != nil {
		return nil
	}
	doc, err := docOf(raw)
	if err != nil {
		return nil
	}
	return &Lines{doc, newFields()}
}

// At is the line of the path, as a Finding has it, or of the part of it that is there: a finding can be about a key
// that is missing. 0 when not even its first key is.
func (l *Lines) At(path string) int {
	if l == nil {
		return 0
	}
	n, line := real(l.doc), 0
	for path != "" && n != nil {
		switch n.Kind {
		case yaml.MappingNode:
			// A key can have dots of its own: the longest that fits is meant.
			end, next := -1, 0
			var val *yaml.Node
			for i := 0; i+1 < len(n.Content); i += 2 {
				k := keyText(n.Content[i])
				if len(k) > end && strings.HasPrefix(path, k) && (len(path) == len(k) || path[len(k)] == '.' || path[len(k)] == '[') {
					end, next, val = len(k), n.Content[i].Line, n.Content[i+1]
				}
			}
			if end < 0 {
				return line
			}
			n, line, path = real(val), next, strings.TrimPrefix(path[end:], ".")
		case yaml.SequenceNode:
			num, rest, ok := strings.Cut(strings.TrimPrefix(path, "["), "]")
			i, err := strconv.Atoi(num)
			if !ok || path[0] != '[' || err != nil || i < 0 || i >= len(n.Content) {
				return line
			}
			line = n.Content[i].Line
			n, path = real(n.Content[i]), strings.TrimPrefix(rest, ".")
		default:
			return line
		}
	}
	return line
}

// Item is the line of the last item in the list at the key list whose key has the value.
func (l *Lines) Item(list, key, value string) int {
	if l == nil {
		return 0
	}
	f, _ := l.x.get(l.doc, list)
	line := 0
	if f.val != nil && f.val.Kind == yaml.SequenceNode {
		for _, n := range f.val.Content {
			if v, ok := l.x.get(n, key); ok && v.val.Value == value {
				line = n.Line
			}
		}
	}
	return line
}
