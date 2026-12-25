package memplex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// screen returns a text as the hook of a namespace leaves it.
func (s *Service) screen(ctx context.Context, ns *NamespaceSpec, text string) (string, error) {
	if s.hook == nil || !ns.HooksEnabled() || text == "" {
		return text, nil
	}
	changed, denied, reason, err := s.hook(ctx, text)
	switch {
	case err != nil:
		return "", fmt.Errorf("%w: hook evaluation failed: %v", ErrHookDenied, err)
	case denied && reason != "":
		return "", fmt.Errorf("%w: %s", ErrHookDenied, reason)
	case denied:
		return "", ErrHookDenied
	}
	return cmp.Or(changed, text), nil
}

// screenValue returns a JSON value without the space in it and with each string as the
// hook leaves it. Names and numbers stay as they are, because a masked name is another
// member and a masked number is no number. The hook gets them in one text, a line each,
// and can only refuse them.
func (s *Service) screenValue(ctx context.Context, ns *NamespaceSpec, value []byte) (json.RawMessage, error) {
	if len(value) == 0 {
		return nil, nil
	}
	var compact, out bytes.Buffer
	if err := json.Compact(&compact, value); err != nil {
		return nil, fmt.Errorf("%w: invalid json value: %v", ErrInvalid, err)
	}
	var fixed strings.Builder
	sent := compact.Bytes()
	tokens := json.NewDecoder(bytes.NewReader(sent))
	tokens.UseNumber()
	for start, end := 0, 0; end < len(sent); start = end {
		token, err := tokens.Token()
		if err != nil {
			return nil, fmt.Errorf("%w: invalid json value: %v", ErrInvalid, err)
		}
		end = int(tokens.InputOffset())
		literal := sent[start:end] // With the comma or colon before the token.
		changed := token
		switch token := token.(type) {
		case json.Number:
			fixed.WriteString(token.String() + "\n")
		case string:
			if end < len(sent) && sent[end] == ':' { // The name of a member.
				fixed.WriteString(token + "\n")
			} else if changed, err = s.screen(ctx, ns, token); err != nil {
				return nil, err
			}
		}
		if changed == token {
			out.Write(literal)
			continue
		}
		out.Write(literal[:bytes.IndexByte(literal, '"')])
		if err := writeCanonicalJSON(&out, changed); err != nil {
			return nil, err
		}
	}
	if _, err := s.screen(ctx, ns, fixed.String()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
