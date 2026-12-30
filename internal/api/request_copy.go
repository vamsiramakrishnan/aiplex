package api

import (
	"context"
	"net/http"
)

// withContext is r.WithContext without the copy when ctx is already r's
// context. The caller must not assign to the fields of the result.
func withContext(r *http.Request, ctx context.Context) *http.Request {
	if r.Context() == ctx {
		return r
	}
	return r.WithContext(ctx)
}

// copyRequest copies what a delegating handler changes: the request itself,
// its URL and its headers. It is cheaper than r.Clone, which also copies
// Trailer, TransferEncoding, Form, PostForm, MultipartForm and the path values.
// The copy shares all of these with r; no delegated handler in this package
// writes them.
func copyRequest(r *http.Request, ctx context.Context) *http.Request {
	c := r.WithContext(ctx)
	u := *r.URL
	c.URL = &u
	c.Header = r.Header.Clone()
	return c
}
