package hooks

import (
	"bytes"
	"errors"
	"strings"
)

// modelArmorStructuredText adds two bounded views to the protocol's assembled
// content: every decoded JSON scalar value in wire order, then every decoded
// object key. These cover tool definitions, descriptions, schemas, metadata,
// numeric arguments, and fields outside the transformable-parts extractor.
//
// The views intentionally overlap: removing known text from the structured view
// would miss a value split between a normal content field and another field.
// Concatenation may conservatively match across unrelated fields. Nothing in
// this representation is ever written back into the provider request/response.
func modelArmorStructuredText(text *strings.Builder, in Input) error {
	content := in.content
	var values, keys strings.Builder
	appendText := func(to *strings.Builder, value string) error {
		if len(value) > MaxModelArmorTextBytes-text.Len()-values.Len()-keys.Len()-2 {
			return errors.New("Model Armor combined views exceed the inspection bound")
		}
		to.WriteString(value)
		return nil
	}
	var visit func(*node, []byte, int) error
	visit = func(n *node, doc []byte, encodedDepth int) error {
		switch n.kind {
		case 'o':
			for i, key := range n.keys {
				if err := appendText(&keys, key); err != nil {
					return err
				}
				if err := visit(n.vals[i], doc, encodedDepth); err != nil {
					return err
				}
			}
		case 'a':
			for _, value := range n.elems {
				if err := visit(value, doc, encodedDepth); err != nil {
					return err
				}
			}
		case 's':
			if err := appendText(&values, n.str); err != nil {
				return err
			}
			// OpenAI tool arguments are themselves JSON inside a JSON string.
			// Inspect decoded nested objects/arrays too, including escaped Unicode.
			trimmed := strings.TrimSpace(n.str)
			if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
				if nested, err := parseJSON([]byte(trimmed)); err == nil {
					if encodedDepth >= 8 {
						return errors.New("Model Armor nested JSON encoding exceeds the inspection bound")
					}
					return visit(nested, []byte(trimmed), encodedDepth+1)
				} else if errors.Is(err, errJSONStructure) {
					// Treat ordinary source/code snippets as text. An encoded
					// object with duplicate keys or excessive nesting is instead
					// unknown; its escaped values were not fully inspected.
					return errors.New("Model Armor encoded JSON is ambiguous or exceeds the inspection bound")
				}
			}
		case 'n', 'b', 'z':
			return appendText(&values, string(doc[n.start:n.end]))
		}
		return nil
	}
	replacements := make(map[int]string, len(in.Parts))
	for _, part := range in.Parts {
		replacements[part.Index] = part.Text
	}
	perDoc := content.replacementEdits(replacements)
	for i, original := range content.docs {
		doc := original
		if len(perDoc[i]) != 0 {
			doc = splice(doc, perDoc[i])
		}
		root, err := parseJSON(doc)
		if err != nil {
			return errors.New("Model Armor structured content is not inspectable")
		}
		if err := visit(root, doc, 0); err != nil {
			return err
		}
	}
	if content.stream != nil {
		for _, event := range content.stream.events {
			for _, line := range event.lines {
				// Parsed JSON data is above. Comments, event names, IDs, and
				// terminal marker text are also bytes delivered to the caller.
				if bytes.HasPrefix(line, []byte("data:")) && event.doc >= 0 {
					continue
				}
				_, value, found := bytes.Cut(line, []byte(":"))
				if !found {
					value = line
				}
				if err := appendText(&values, string(value)); err != nil {
					return err
				}
			}
		}
	}
	if values.Len() != 0 || keys.Len() != 0 {
		text.WriteByte('\n')
		text.WriteString(values.String())
		text.WriteByte('\n')
		text.WriteString(keys.String())
	}
	return nil
}
