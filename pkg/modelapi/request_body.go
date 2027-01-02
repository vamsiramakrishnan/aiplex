package modelapi

import (
	"encoding/json"
	"io"
	"net/http"
)

// A declared length takes memory before the body has arrived: at most
// firstBodyBytes at once, and then at most bodyGrowth times what was received.
const (
	firstBodyBytes = 64 << 10
	bodyGrowth     = 4
)

// ReadBody is io.ReadAll(io.LimitReader(r, limit+1)) for a body whose length is
// declared, or not when declared is negative. A body of the declared length is
// read into one slice of that size. The declaration is only a hint: a body that
// is shorter or longer is read as it is.
func ReadBody(r io.Reader, declared, limit int64) ([]byte, error) {
	r = io.LimitReader(r, limit+1)
	if declared < 0 || declared > limit {
		return io.ReadAll(r)
	}
	// One more byte than declared, so that the end is seen without growing.
	body := make([]byte, 0, min(declared, firstBodyBytes)+1)
	for {
		n, err := r.Read(body[len(body):cap(body)])
		body = body[:len(body)+n]
		if err == io.EOF {
			return body, nil
		}
		if err != nil {
			return body, err
		}
		if len(body) == cap(body) {
			size := 2 * int64(len(body)) // longer than declared
			if int64(len(body)) <= declared {
				size = min(bodyGrowth*int64(len(body)), declared+1)
			}
			body = append(make([]byte, 0, size), body...)
		}
	}
}

// JSONDocumentBody is a request body that was parsed before. Gateway takes the
// document instead of reading and parsing the same bytes again. The document
// travels in the body itself, so a request given another body loses it.
type JSONDocumentBody interface {
	io.ReadCloser
	// TakeJSONDocument reads the body to its end at once. It is nil when a part
	// of the body was read before.
	TakeJSONDocument() *JSONDocument
}

// requestBody reads the body of a request, and its document if it has one.
// It is false for a body that cannot be read or is longer than MaxBodyBytes.
func (g *Gateway) requestBody(r *http.Request) ([]byte, *JSONDocument, bool) {
	limit := g.options.MaxBodyBytes
	if parsed, ok := r.Body.(JSONDocumentBody); ok {
		if doc := parsed.TakeJSONDocument(); doc != nil {
			return doc.raw, doc, int64(len(doc.raw)) <= limit
		}
	}
	body, err := ReadBody(r.Body, r.ContentLength, limit)
	return body, nil, err == nil && int64(len(body)) <= limit
}

// requestObject is the top level of a request body. doc is its document, or nil.
func requestObject(body []byte, doc *JSONDocument) (*JSONDocument, map[string]json.RawMessage, error) {
	if doc == nil {
		var err error
		if doc, err = ParseJSONDocument(body); err != nil {
			return nil, nil, err
		}
	}
	object, _ := doc.Object()
	return doc, object, nil
}
