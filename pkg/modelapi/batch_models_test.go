package modelapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
)

// allowModels lets the caller use the given models only.
func allowModels(models ...string) func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error {
	return func(_ context.Context, _ contracts.RequestContext, _ Surface, _ Operation, m Metadata) error {
		for _, model := range m.NamedModels() {
			if !slices.Contains(models, strings.TrimPrefix(model, "publishers/google/models/")) {
				return errors.New("no right to " + model)
			}
		}
		return nil
	}
}

func requestLine(body string) string {
	return `{"custom_id":"1","method":"POST","url":"/v1/responses","body":` + body + "}\n"
}

// A batch runs on every model that its items or its input file name. Without
// the right to one of them nothing reaches the provider. The test walks every
// catalog, so a new operation that creates a batch needs an example here.
func TestEveryModelOfABatchIsAuthorized(t *testing.T) {
	type request struct{ path, contentType, body string }
	upload := func(models ...string) request {
		var lines strings.Builder
		for _, model := range models {
			lines.WriteString(requestLine(`{"model":"` + model + `"}`))
		}
		body, contentType := multipartBody(t, map[string]string{"purpose": "batch"}, "in.jsonl", []byte(lines.String()))
		return request{"/v1/files", contentType, string(body)}
	}
	post := func(path, body string) request { return request{path, "application/json", body} }
	fromFile := func(file string) request {
		return post("/v1/batches", `{"input_file_id":"`+file+`","endpoint":"/v1/responses","completion_window":"24h"}`)
	}
	const message = `{"custom_id":"a","params":{"model":"model-a"}}`
	examples := map[string]struct{ allowed, other request }{
		"openai.v1.files-create":             {upload("model-a", "model-a"), upload("model-a", "model-b")},
		"openai.v1.batches-create":           {fromFile("file-a"), fromFile("file-ab")},
		"anthropic.message-batches-create":   {post("/v1/messages/batches", `{"requests":[`+message+`]}`), post("/v1/messages/batches", `{"requests":[`+message+`,{"custom_id":"b","params":{"model":"model-b"}}]}`)},
		"gemini.models.batchGenerateContent": {post("/v1beta/models/model-a:batchGenerateContent", `{"batch":{}}`), post("/v1beta/models/model-b:batchGenerateContent", `{"batch":{}}`)},
		"batch.create":                       {post(vertexBase+"/batchPredictionJobs", `{"model":"publishers/google/models/model-a"}`), post(vertexBase+"/batchPredictionJobs", `{"model":"publishers/google/models/model-b"}`)},
	}

	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"object-%[1]d","name":"batches/%[1]d","status":"validating","processing_status":"in_progress"}`, calls)
	}))
	defer upstream.Close()
	models := []string{"model-a", "model-b"}
	createsBatch := func(op Operation) bool {
		return op.Action == Create && (op.ResourceKind == providerBatchResource || op.ResourceKind == openAIBatchFileResource)
	}
	var surfaces []Surface
	for _, op := range Operations() {
		if createsBatch(op) {
			s := googleSurfaceFor("google", op.ID)(upstream.URL)
			s.Models = models
			surfaces = append(surfaces, s)
		}
	}
	for provider, ops := range providerCatalog() {
		for _, op := range ops {
			if createsBatch(op.op) {
				p := Provider{ID: provider}
				if provider == ProviderAnthropic {
					p.AnthropicVersion = "2023-06-01"
				}
				surfaces = append(surfaces, providerSurfaceFor(p, op.protocol, models, op.op.ID)(upstream.URL))
			}
		}
	}
	if len(surfaces) < len(examples) {
		t.Fatalf("the catalogs create batches in %d operations, want at least %d", len(surfaces), len(examples))
	}
	for _, s := range surfaces {
		t.Run(s.ProviderID()+"/"+s.Operations[0].ID, func(t *testing.T) {
			example, ok := examples[s.Operations[0].ID]
			if !ok {
				t.Fatal("no example of this operation")
			}
			owners := newOwnership()
			opts := options(t, upstream.URL, owners)
			opts.Batches = NewMemoryBatchStore()
			if s.Provider != nil {
				opts.TokenSource, opts.Credential = nil, NoCredential()
			}
			g, err := NewGateway(s, opts)
			if err != nil {
				t.Fatal(err)
			}
			owner := Owner{"tenant", "alice", s.ID}
			_ = owners.BindFile(context.Background(), owner, Resource{openAIBatchFileResource, "file-a"}, models[:1])
			_ = owners.BindFile(context.Background(), owner, Resource{openAIBatchFileResource, "file-ab"}, models)
			for _, test := range []struct {
				name    string
				rights  []string
				request request
				sent    int
			}{
				{"the only granted model", models[:1], example.allowed, 1},
				{"a model that is not granted", models[:1], example.other, 0},
				{"two granted models", models, example.other, 1},
			} {
				before := calls
				g.options.Authorize = allowModels(test.rights...)
				r := httptest.NewRequest("POST", test.request.path, strings.NewReader(test.request.body))
				r.Header.Set("Content-Type", test.request.contentType)
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if calls != before+test.sent || (w.Code == http.StatusOK) != (test.sent == 1) {
					t.Errorf("%s: answer %d %s, calls to the provider: %d", test.name, w.Code, w.Body, calls-before)
				}
			}
		})
	}
}

// The provider reads the uploaded file itself, so a file that two readers can
// understand differently is refused.
func TestBatchFileNamesItsModels(t *testing.T) {
	small, big := requestLine(`{"model":"model-a"}`), requestLine(`{"model":"model-b"}`)
	long := requestLine(`{"model":"model-a","input":"` + strings.Repeat("x", 1<<10) + `"}`)
	most := strings.Repeat(`{"body":{"model":"model-a"}}`+"\n\n", maxBatchRequests)
	for name, tc := range map[string]struct {
		file, refusal string
		models        []string
	}{
		"several models":          {file: small + big + small, models: []string{"model-a", "model-b"}},
		"blank lines":             {file: "\n" + small + "\r\n\r\n", models: []string{"model-a"}},
		"no end of line":          {file: strings.TrimSpace(small), models: []string{"model-a"}},
		"no model":                {file: small + requestLine(`{"input":"x"}`), refusal: "line 2 of the batch file names no model"},
		"no body":                 {file: `{"custom_id":"1"}`, refusal: "line 1 of the batch file names no model"},
		"a model that is no text": {file: requestLine(`{"model":["model-a"]}`), refusal: "line 1 of the batch file names no model"},
		"an unserved model":       {file: requestLine(`{"model":"model-c"}`), refusal: `names the model "model-c", which this surface does not serve`},
		"a line that is too long": {file: small + long + requestLine(`{"model":"model-c"}`), refusal: "line 2 of the batch file exceeds 1024 bytes"},
		"two bodies":              {file: strings.Replace(small, `"body"`, `"body":{"model":"model-b"},"body"`, 1), refusal: "unique member names"},
		"body and Body":           {file: strings.Replace(small, `"body"`, `"Body":{"model":"model-b"},"body"`, 1), refusal: "unique member names"},
		"model and Model":         {file: requestLine(`{"model":"model-a","Model":"model-b"}`), refusal: "unique member names"},
		"Model alone":             {file: requestLine(`{"Model":"model-b"}`), refusal: "names no model"},
		"two requests in a line":  {file: strings.TrimSpace(small) + big, refusal: "unique member names"},
		"no JSON":                 {file: "model-a", refusal: "line 1 of the batch file is not a JSON object"},
		"no request":              {file: "\n", refusal: "the batch file has no requests"},
		"as many as can be":       {file: most, models: []string{"model-a"}},
		"one too many":            {file: most + small, refusal: "the batch file has more than 100000 requests"},
	} {
		t.Run(name, func(t *testing.T) {
			body, contentType := multipartBody(t, map[string]string{"purpose": "batch"}, "in.jsonl", []byte(tc.file))
			expectUpload(t, body, contentType, tc.refusal, tc.models)
		})
	}
}

// expectUpload sends an upload and compares the refusal, or the models that are
// kept for the file.
func expectUpload(t *testing.T, body []byte, contentType, refusal string, models []string) {
	t.Helper()
	h := newBatchHarness(t, Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"model-a", "model-b"}, "openai.v1.files-create")
	h.route("POST", "/v1/files", 200, "application/json", []byte(`{"id":"file-1"}`))
	g := h.gateway(nil)
	g.options.MaxBodyBytes = 1 << 10
	w := h.do(g, "POST", "/v1/files", contentType, body)
	kept, _ := h.ownership.FileModels(context.Background(), Owner{"tenant", "alice", "native"}, Resource{openAIBatchFileResource, "file-1"})
	if (w.Code == 200) != (refusal == "") || !strings.Contains(w.Body.String(), refusal) || !slices.Equal(kept, models) {
		t.Errorf("answer %d %s, models %q; want the refusal %q and the models %q", w.Code, w.Body, kept, refusal, models)
	}
}

// spoiled returns its content in small pieces, like a part of an upload, and turns
// each piece into line ends before it returns the next one. It has its end once.
type spoiled struct {
	content io.Reader
	piece   []byte
}

func (s *spoiled) Read(p []byte) (int, error) {
	for i := range s.piece {
		s.piece[i] = '\n'
	}
	n, err := s.content.Read(p[:min(len(p), 4<<10)])
	s.piece = p[:n]
	if err != nil {
		s.content = iotest.ErrReader(errors.New("read after its end"))
	}
	return n, err
}

// A reader that searches a line from its start after every piece takes time with the
// square of the length of the line. Here it finds line ends that were not there before. A
// line over the bound is not read to its end.
func TestBatchLinesAreSearchedOnce(t *testing.T) {
	for _, length := range []int{100, 10_000, 1_000_000} {
		content := strings.Repeat(strings.Repeat("x", length-1)+"\n", 3)
		lines := newBatchLines(&spoiled{content: strings.NewReader(strings.TrimSpace(content))}, int64(length))
		for _, want := range []int{length, length, length - 1} {
			if line, err := lines.next(t.Context()); len(line) != want || err != nil {
				t.Fatalf("a line of %d bytes: got %d, %v", want, len(line), err)
			}
		}
		if _, err := lines.next(t.Context()); err != io.EOF {
			t.Fatalf("after the last line: %v", err)
		}
		source := strings.NewReader(content)
		_, err := newBatchLines(source, int64(length/2)).next(t.Context())
		if read := len(content) - source.Len(); err != errBodyTooLarge || read > length/2+64<<10 {
			t.Fatalf("a line of %d bytes, twice the bound: read %d, %v", length, read, err)
		}
	}
}

// The check of a file ends when its caller has left, and there is no answer.
func TestBatchFileCheckIsInterrupted(t *testing.T) {
	g := newBatchHarness(t, Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"model-a"}, "openai.v1.files-create").gateway(nil)
	g.options.Authorize = func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error {
		t.Error("the upload of a caller who has left goes on")
		return nil
	}
	body, contentType := multipartBody(t, map[string]string{"purpose": "batch"}, "in.jsonl", []byte(strings.Repeat(requestLine(`{"model":"model-a"}`), 10_000)))
	left, leave := context.WithCancel(t.Context())
	leave()
	r := httptest.NewRequestWithContext(left, "POST", "/v1/files", bytes.NewReader(body))
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	if g.ServeHTTP(w, r); w.Body.Len() != 0 {
		t.Errorf("a caller who has left gets %d %s", w.Code, w.Body)
	}

	upload, err := spoolMultipart(bytes.NewReader(body), contentType, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer upload.Close()
	_, err = g.batchFileModels(left, upload)
	if read, _ := upload.file.Seek(0, io.SeekCurrent); err == nil || read > upload.size/2 {
		t.Errorf("the check read %d of %d bytes for a caller who has left: %v", read, upload.size, err)
	}
}

// It is not the fault of the caller when the temporary file of an upload cannot be made,
// written or read.
func TestUploadNeedsItsTemporaryFile(t *testing.T) {
	h := newBatchHarness(t, Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"model-a"}, "openai.v1.files-create")
	g := h.gateway(nil)
	body, contentType := multipartBody(t, map[string]string{"purpose": "batch"}, "in.jsonl", []byte(strings.Repeat(requestLine(`{"model":"model-a"}`), 10_000)))
	upload, err := spoolMultipart(bytes.NewReader(body), contentType, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	defer upload.Close()
	if err = upload.file.Truncate(upload.size / 2); err != nil {
		t.Fatal(err)
	}
	if models, err := g.batchFileModels(t.Context(), upload); err != errSpoolUnavailable {
		t.Errorf("the models of half a file: %v, %v", models, err)
	}

	folder, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"cannot be read", "is closed"} {
		upload := &spooledUpload{file: folder, size: 1, files: 1, contentType: contentType}
		if err := upload.validateStrict(); err != errSpoolUnavailable {
			t.Errorf("the form of a file that %s: %v", state, err)
		}
		if models, err := g.batchFileModels(t.Context(), upload); err != errSpoolUnavailable {
			t.Errorf("the models of a file that %s: %v, %v", state, models, err)
		}
		_ = folder.Close()
	}

	full := &countingWriter{w: &failingWriter{io.ErrShortWrite}, limit: 1}
	if _, err := full.Write([]byte("x")); err == nil || full.refusal != errSpoolUnavailable {
		t.Errorf("a file that takes no more: %v, %v", err, full.refusal)
	}

	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if w := h.do(g, "POST", "/v1/files", contentType, body); w.Code != 503 || w.Header().Get("X-Aiplex-Error-Code") != "UPLOAD_UNAVAILABLE" {
		t.Errorf("no directory for the file: %d %s", w.Code, w.Body)
	}
}

// The part that AIPlex reads is the part that the provider takes.
func TestBatchUploadHasOneFile(t *testing.T) {
	type part struct{ name, file, model string }
	good := part{"file", "in.jsonl", "model-a"}
	for name, tc := range map[string]struct {
		parts   []part
		refusal string
	}{
		"one file":                  {parts: []part{good}},
		"a second file":             {parts: []part{good, {"file", "b.jsonl", "model-b"}}, refusal: "exactly one part named file"},
		"a file under another name": {parts: []part{{"document", "in.jsonl", "model-a"}}, refusal: "exactly one part named file"},
		"another file beside it":    {parts: []part{good, {"document", "b.jsonl", "model-b"}}, refusal: "exactly one part named file"},
		"a field named file":        {parts: []part{good, {"file", "", "model-b"}}, refusal: "exactly one part named file"},
		"a field named File":        {parts: []part{{"File", "", "model-b"}, good}, refusal: "exactly one part named file"},
		"no file":                   {parts: []part{{"file", "", "model-a"}}, refusal: "a file part is required"},
		"other fields":              {parts: []part{{"expires_after", "", "model-b"}, good}},
	} {
		t.Run(name, func(t *testing.T) {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			_ = form.WriteField("purpose", "batch")
			for _, p := range tc.parts {
				line := []byte(requestLine(`{"model":"` + p.model + `"}`))
				if p.file == "" {
					_ = form.WriteField(p.name, string(line))
					continue
				}
				w, _ := form.CreateFormFile(p.name, p.file)
				_, _ = w.Write(line)
			}
			_ = form.Close()
			var models []string
			if tc.refusal == "" {
				models = []string{"model-a"}
			}
			expectUpload(t, body.Bytes(), form.FormDataContentType(), tc.refusal, models)
		})
	}
}

// Grants, policies and the surface can change between the upload of a file and
// the batch made from it, and 2.2.0 did not read the files that it took.
func TestBatchAsksAgainForTheModelsOfItsFile(t *testing.T) {
	h := newBatchHarness(t, Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"model-a", "model-b"}, "openai.v1.batches-create")
	h.route("POST", "/v1/batches", 200, "application/json", []byte(`{"id":"batch_1","object":"batch","status":"validating"}`))
	owner := Owner{"tenant", "alice", "native"}
	for file, models := range map[string][]string{"file-1": {"model-a", "model-b"}, "file-old": nil, "file-gone": {"model-a", "model-c"}} {
		_ = h.ownership.BindFile(context.Background(), owner, Resource{openAIBatchFileResource, file}, models)
	}
	g := h.gateway(nil)
	for _, test := range []struct {
		name, file, refusal string
		rights              []string
		status              int
	}{
		{"without the right to a model", "file-1", "", []string{"model-a"}, 403},
		{"with the right to both", "file-1", "", []string{"model-a", "model-b"}, 200},
		{"from a file of 2.2.0", "file-old", "upload the file again", []string{"model-a"}, 400},
		{"with a model that the surface dropped", "file-gone", "model-c", []string{"model-a", "model-c"}, 403},
		{"from somebody else's file", "file-x", "ownership denied", []string{"model-a"}, 403},
	} {
		g.options.Authorize = allowModels(test.rights...)
		w := h.do(g, "POST", "/v1/batches", "application/json", []byte(`{"input_file_id":"`+test.file+`","endpoint":"/v1/responses","completion_window":"24h"}`))
		if w.Code != test.status || !strings.Contains(w.Body.String(), test.refusal) {
			t.Errorf("a batch %s: %d %s", test.name, w.Code, w.Body)
		}
	}
}

// A Vertex AI batch job runs on its model, so it is not enough that it names one in
// another field.
func TestVertexBatchJobNeedsItsModel(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the job reached the provider")
	}))
	defer upstream.Close()
	s := googleSurfaceFor("google", "batch.create")(upstream.URL)
	s.Agents = []string{"agent-a"}
	g, err := NewGateway(s, options(t, upstream.URL, newOwnership()))
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{``, `{"displayName":"job"}`, `{"model":null}`, `{"baseModel":"model-a"}`, `{"base_model":"model-a"}`, `{"agent":"agent-a"}`} {
		if w := serve(t, g, "POST", vertexBase+"/batchPredictionJobs", body, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}

// A surface that takes batch files needs a store that keeps their models.
func TestBatchFilesNeedTheirStore(t *testing.T) {
	s := providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"model-a"}, "openai.v1.files-create")("https://api.openai.com")
	opts := options(t, s.Origin, struct{ Ownership }{newOwnership()})
	opts.TokenSource, opts.Credential = nil, NoCredential()
	if _, err := NewGateway(s, opts); err == nil || !strings.Contains(err.Error(), "BatchFiles") {
		t.Fatalf("a gateway without the store: %v", err)
	}
}
