package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/slackmgr/types"
	"go.yaml.in/yaml/v3"
)

// matchAllField is the only field in the API settings that is not text (or a list or map of text).
const matchAllField = "matchAll"

// ParseAPISettings parses a YAML settings file, and initializes and validates the settings with
// [APISettings.InitAndValidate]. Applications should load their settings file with this function, so that a file is
// accepted or rejected by the same rules everywhere, including the check-routing command.
//
// It is stricter than decoding the file with a general configuration library, which typically ignores or converts
// what it does not understand. These are errors:
//   - Unknown fields, such as misspelled ones. Field names are case-sensitive
//   - The same field or alert type twice in a map
//   - Numbers, booleans and dates where text is expected. A key like 0123 must be quoted, since it is a number in YAML
//   - Fields and list items without a value
//   - More than one YAML document, since only the first one would be used
//
// All errors of this kind are returned together, with line numbers. [APISettings.InitAndValidate] returns the first
// error only. An empty file, or one with only comments or a document start (---), gives empty settings.
func ParseAPISettings(data []byte, logger types.Logger) (*APISettings, error) {
	settings := &APISettings{}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	err := decoder.Decode(settings)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("failed to parse settings: %w", err)
	}

	if err == nil {
		if err := checkYAMLDocument(data); err != nil {
			return nil, fmt.Errorf("failed to parse settings: %w", err)
		}
	}

	if err := settings.InitAndValidate(logger); err != nil {
		return nil, fmt.Errorf("invalid settings: %w", err)
	}

	return settings, nil
}

// checkYAMLDocument returns the errors that decoding to [APISettings] does not find.
func checkYAMLDocument(data []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(data))

	var document, next yaml.Node

	if err := decoder.Decode(&document); err != nil {
		return err
	}

	var errs []error

	// A document without content is like an empty file.
	if !isEmptyYAMLDocument(&document) {
		errs = checkYAMLNode(&document)
	}

	if err := decoder.Decode(&next); !errors.Is(err, io.EOF) {
		errs = append(errs, errors.New("the file has more than one YAML document: remove the '---' separator"))
	}

	return errors.Join(errs...)
}

// isEmptyYAMLDocument returns true if the document has no content, not even an explicit null.
func isEmptyYAMLDocument(document *yaml.Node) bool {
	return len(document.Content) == 1 && document.Content[0].ShortTag() == "!!null" && document.Content[0].Value == ""
}

// checkYAMLNode returns an error for each value that is not text. Aliases are not followed, since the node they
// refer to is checked where it is defined.
func checkYAMLNode(node *yaml.Node) []error {
	switch node.Kind {
	case yaml.ScalarNode:
		return checkYAMLText(node)
	case yaml.MappingNode:
		var errs []error

		// The content is alternating keys and values.
		for pair := range slices.Chunk(node.Content, 2) {
			key, value := pair[0], pair[1]

			if key.ShortTag() != "!!merge" {
				errs = append(errs, checkYAMLText(key)...)
			}

			if key.Value != matchAllField || value.ShortTag() != "!!bool" {
				errs = append(errs, checkYAMLNode(value)...)
			}
		}

		return errs
	case yaml.DocumentNode, yaml.SequenceNode:
		var errs []error

		for _, item := range node.Content {
			errs = append(errs, checkYAMLNode(item)...)
		}

		return errs
	case yaml.AliasNode:
	}

	return nil
}

func checkYAMLText(node *yaml.Node) []error {
	switch tag := node.ShortTag(); tag {
	case "!!str":
		return nil
	case "!!null":
		return []error{fmt.Errorf("line %d: missing value", node.Line)}
	default:
		return []error{fmt.Errorf("line %d: %s is not text in YAML (%s): put it in quotes", node.Line, node.Value, tag)}
	}
}
