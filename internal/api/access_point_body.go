package api

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

// requestBody is a body with its document, so that the one pass that checks it
// also finds the model, answers statefulRequest, places a native model name and
// serves the gateway behind the access point. The document speaks only for the
// very bytes it was made from.
type requestBody struct {
	data []byte
	doc  *modelapi.JSONDocument
}

// documentOf is the document of data, or nil unless data is the very slice that
// was parsed.
func (b requestBody) documentOf(data []byte) *modelapi.JSONDocument {
	if b.doc != nil && len(data) > 0 && len(b.data) == len(data) && &b.data[0] == &data[0] {
		return b.doc
	}
	return nil
}

// model is the "model" string, or "". The name is matched without regard to
// case, as for a struct field; a validated body has at most one such key.
func (b requestBody) model() string {
	raw, _ := b.doc.MemberFold("model")
	var model string
	if raw == nil || json.Unmarshal(raw, &model) != nil {
		return ""
	}
	return model
}

// withModel is the body with another value of its top-level "model" string. See
// rewriteBodyModel.
func (b requestBody) withModel(model string) (requestBody, error) {
	if !b.doc.IsObject() {
		return requestBody{}, fmt.Errorf("request body must be one JSON object")
	}
	current, ok := b.doc.Member("model")
	if !ok {
		return requestBody{}, fmt.Errorf("request body must name a model")
	}
	if current[0] != '"' {
		return requestBody{}, fmt.Errorf("request body model must be a string")
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		return requestBody{}, err
	}
	doc, err := b.doc.ReplaceMember("model", encoded)
	if err != nil {
		return requestBody{}, err
	}
	return requestBody{data: doc.Bytes(), doc: doc}, nil
}

// parsedBody is a replacedBody that hands its document to the model gateway.
type parsedBody struct {
	replacedBody
	doc *modelapi.JSONDocument // nil once taken, or once a part was read
}

func (b *parsedBody) Read(p []byte) (int, error) {
	b.doc = nil
	return b.replacedBody.Read(p)
}

func (b *parsedBody) TakeJSONDocument() *modelapi.JSONDocument {
	doc := b.doc
	if doc != nil {
		b.doc = nil
		b.ReadCloser = readCloser(nil) // read to its end
	}
	return doc
}

var _ modelapi.JSONDocumentBody = (*parsedBody)(nil)

// readRequestBody reads the body of r, at most one byte beyond limit.
func readRequestBody(r *http.Request, limit int64) ([]byte, error) {
	return modelapi.ReadBody(r.Body, r.ContentLength, limit)
}
