package modelapi

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"
	"testing/iotest"
)

// ReadBody must return what io.ReadAll of a limited reader returns, whatever
// length is declared.
func TestReadBodyMatchesReadAll(t *testing.T) {
	const limit = 3 << 20
	full := bytes.Repeat([]byte("0123456789abcdef"), (limit+4096)/16)
	sizes := []int{0, 1, 511, 4096, firstBodyBytes - 1, firstBodyBytes, firstBodyBytes + 1, firstBodyBytes + 2, 2 << 20, limit - 1, limit, limit + 1, limit + 4096}
	for _, size := range sizes {
		declared := []int64{-1, 0, 1}
		for _, d := range sizes {
			declared = append(declared, int64(d))
		}
		want, _ := io.ReadAll(io.LimitReader(bytes.NewReader(full[:size]), limit+1))
		for _, d := range declared {
			got, err := ReadBody(bytes.NewReader(full[:size]), d, limit)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("%d bytes declared as %d: %d bytes, %v; want %d", size, d, len(got), err, len(want))
			}
		}
		got, err := ReadBody(iotest.DataErrReader(bytes.NewReader(full[:size])), int64(size), limit)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%d bytes that end with their last read: %d bytes, %v", size, len(got), err)
		}
	}
	broken := errors.New("connection lost")
	got, err := ReadBody(io.MultiReader(bytes.NewReader(full[:100]), iotest.ErrReader(broken)), 200, limit)
	if !errors.Is(err, broken) || len(got) != 100 {
		t.Fatalf("a body that breaks off: %d bytes, %v", len(got), err)
	}
}

// What a client declares does not take memory for bytes that it has not sent.
func TestReadBodyDoesNotTrustTheDeclaredLength(t *testing.T) {
	got, err := ReadBody(bytes.NewReader([]byte("short")), 1<<30, 1<<30)
	if err != nil || string(got) != "short" || cap(got) > firstBodyBytes+1 {
		t.Fatalf("%q, %v, %d bytes of memory", got, err, cap(got))
	}
	sent := bytes.Repeat([]byte("x"), firstBodyBytes+1)
	if got, err = ReadBody(bytes.NewReader(sent), 1<<30, 1<<30); err != nil || len(got) != len(sent) || cap(got) > bodyGrowth*len(sent) {
		t.Fatalf("%d bytes, %v, %d bytes of memory", len(got), err, cap(got))
	}
}

type fakeDocumentBody struct {
	io.ReadCloser
	doc *JSONDocument
}

func (b fakeDocumentBody) TakeJSONDocument() *JSONDocument { return b.doc }

func TestRequestBodyTakesTheDocument(t *testing.T) {
	doc, err := ParseJSONDocument([]byte(`{"model":"m"}`))
	if err != nil {
		t.Fatal(err)
	}
	unread := io.NopCloser(iotest.ErrReader(errors.New("the body was read")))
	g := &Gateway{}
	g.options.MaxBodyBytes = int64(len(doc.raw))
	body, parsed, ok := g.requestBody(&http.Request{Body: fakeDocumentBody{unread, doc}})
	if !ok || parsed != doc || !bytes.Equal(body, doc.raw) {
		t.Fatalf("%q, %v, %v", body, parsed, ok)
	}
	g.options.MaxBodyBytes--
	if _, _, ok = g.requestBody(&http.Request{Body: fakeDocumentBody{unread, doc}}); ok {
		t.Fatal("a document longer than MaxBodyBytes was accepted")
	}
	g.options.MaxBodyBytes++
	body, parsed, ok = g.requestBody(&http.Request{ContentLength: -1, Body: fakeDocumentBody{io.NopCloser(bytes.NewReader([]byte(`{}`))), nil}})
	if !ok || parsed != nil || string(body) != `{}` {
		t.Fatalf("a body without a document: %q, %v, %v", body, parsed, ok)
	}
}
