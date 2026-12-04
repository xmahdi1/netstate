package intent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"go.yaml.in/yaml/v4"
	"go.yaml.in/yaml/v4/plugin/loaderlimits"
)

func readYAML(data []byte, multiDocument bool, visit func([]byte, int) error) error {
	loader, err := yaml.NewLoader(bytes.NewReader(data), yaml.WithPlugin(
		loaderlimits.New(loaderlimits.DepthValue(maxDepth), loaderlimits.AliasValue(0)),
	))
	if err != nil {
		return err
	}
	for number := 1; ; number++ {
		var document yaml.Node
		err := loader.Load(&document)
		if err == io.EOF {
			if number == 1 {
				return errors.New("expected a YAML document")
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("document %d: %w", number, err)
		}
		if number > 1 && !multiDocument {
			return errors.New("expected a single YAML document")
		}
		if document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
			return fmt.Errorf("document %d: expected a YAML value", number)
		}
		value, err := yamlValue(document.Content[0])
		if err != nil {
			return fmt.Errorf("document %d: %w", number, err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("document %d: %w", number, err)
		}
		if err := visit(encoded, document.Content[0].Line); err != nil {
			return fmt.Errorf("document %d: %w", number, err)
		}
	}
}

// yamlValue converts a YAML syntax tree to values representable in JSON.
// The versioned schema then checks the same fields and types in both formats.
func yamlValue(node *yaml.Node) (any, error) {
	if node.Anchor != "" || node.Kind == yaml.AliasNode {
		return nil, fmt.Errorf("line %d, column %d: YAML anchors and aliases are unsupported", node.Line, node.Column)
	}
	switch node.ShortTag() {
	case "!!map":
		if node.Kind != yaml.MappingNode {
			break
		}
		object := make(map[string]any, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || key.Anchor != "" {
				return nil, fmt.Errorf("line %d, column %d: expected a plain string key", key.Line, key.Column)
			}
			if _, exists := object[key.Value]; exists {
				return nil, fmt.Errorf("line %d, column %d: duplicate key %q", key.Line, key.Column, key.Value)
			}
			value, err := yamlValue(node.Content[i+1])
			if err != nil {
				return nil, err
			}
			object[key.Value] = value
		}
		return object, nil
	case "!!seq":
		if node.Kind != yaml.SequenceNode {
			break
		}
		values := make([]any, len(node.Content))
		for i, child := range node.Content {
			value, err := yamlValue(child)
			if err != nil {
				return nil, err
			}
			values[i] = value
		}
		return values, nil
	case "!!str", "!!bool", "!!int", "!!float", "!!null":
		if node.Kind == yaml.ScalarNode {
			var value any
			if err := node.Decode(&value); err != nil {
				return nil, err
			}
			if node.ShortTag() == "!!float" {
				number, err := json.Marshal(value)
				if err != nil {
					return nil, err
				}
				// Preserve the distinction between floating-point and integer input.
				if !bytes.ContainsAny(number, ".eE") {
					number = append(number, '.', '0')
				}
				return json.Number(number), nil
			}
			return value, nil
		}
	}
	return nil, fmt.Errorf("line %d, column %d: unsupported YAML tag %q", node.Line, node.Column, node.ShortTag())
}
