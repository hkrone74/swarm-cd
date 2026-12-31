package swarmcd

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/docker/cli/cli/compose/loader"
	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/printer"
)

// marshalYAMLForDocker writes value like yaml.Marshal does, but double-quotes
// every string, key or value, that docker stack deploy would not read back
// as the same string. goccy/go-yaml leaves some of them plain, "-" for one,
// which then reads as a nested list. All other strings stay as yaml.Marshal
// writes them, so the bytes only change where they have to.
func marshalYAMLForDocker(value any) ([]byte, error) {
	node, err := yaml.ValueToNode(value)
	if err != nil {
		return nil, err
	}
	quoteAmbiguousStrings(node)
	var p printer.Printer
	return p.PrintNode(node), nil
}

func quoteAmbiguousStrings(node ast.Node) {
	switch typed := node.(type) {
	case *ast.MappingNode:
		for _, item := range typed.Values {
			quoteAmbiguousStrings(item)
		}
	case *ast.MappingValueNode:
		if key, ok := typed.Key.(*ast.StringNode); ok {
			quoteIfAmbiguous(key, true)
		}
		quoteAmbiguousStrings(typed.Value)
	case *ast.SequenceNode:
		for _, item := range typed.Values {
			quoteAmbiguousStrings(item)
		}
	case *ast.StringNode:
		quoteIfAmbiguous(typed, false)
	}
}

func quoteIfAmbiguous(node *ast.StringNode, isKey bool) {
	if alreadyQuoted(node.Value) || !needsQuoting(node.Value, isKey) {
		return
	}
	quoted := doubleQuote(node.Value)
	node.Value = quoted
	node.Token.Value = quoted
	node.Token.Origin = quoted
}

// alreadyQuoted tells whether goccy/go-yaml has quoted the string itself:
// it then holds strconv.Quote of it
func alreadyQuoted(text string) bool {
	if !strings.HasPrefix(text, `"`) {
		return false
	}
	_, err := strconv.Unquote(text)
	return err == nil
}

// needsQuoting writes s as goccy/go-yaml does, as a key or as a value and
// an item of a list, and reads it with the parser docker stack deploy uses.
// It needs quoting if it does not come back as the same string. Keys and
// values are probed apart: a multi-line string is fine as a value, but not
// as a key, and should only be quoted where it breaks.
func needsQuoting(s string, isKey bool) bool {
	var probe map[string]any
	if isKey {
		probe = map[string]any{"keys": map[string]any{s: "v"}}
	} else {
		probe = map[string]any{"value": s, "list": []any{s}}
	}
	written, err := yaml.Marshal(probe)
	if err != nil {
		return true
	}
	read, err := loader.ParseYAML(written)
	if err != nil {
		return true
	}
	return !reflect.DeepEqual(read, probe)
}

// doubleQuote writes s as a double-quoted YAML scalar. Control characters
// are escaped as \uXXXX, which every YAML parser reads.
func doubleQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || r == 0xfeff:
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
