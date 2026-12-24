// Package broker forwards a single OS-attributed request to a pinned AIPlex
// access point or private Envoy listener. It does not inspect the OS itself.
package broker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
)

var (
	ErrDenied      = errors.New("broker rejected request")
	ErrUnavailable = errors.New("broker could not complete request")

	googleHost = regexp.MustCompile(`^businessaicode(?:\.[a-z0-9][a-z0-9-]{0,62}\.rep)?\.googleapis\.com$`)
	id         = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	bearer     = regexp.MustCompile(`^(?i:bearer) [a-zA-Z0-9._~+/-]+=*$`)
	codeID     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,95}$`)
)

// Config is supplied by an administrator. Origin authenticates the server
// over TLS. Host is the HTTP authority expected by that server.
type Config struct {
	Origin      string `json:"origin"`
	Channel     string `json:"channel"`
	Host        string `json:"host,omitempty"`
	Proxy       string `json:"proxy,omitempty"`
	AccessPoint string `json:"access_point,omitempty"`
}

type Forwarder struct {
	cfg       Config
	authority string
	transport *http.Transport
	sign      func(context.Context, processproof.Route, string) (string, error)
}

// New takes only TLS trust and client credentials from client. The broker
// never inherits proxy settings, redirects, retries, cookies or custom dialers.
func New(cfg Config, client *http.Client, sign func(context.Context, processproof.Route, string) (string, error)) (*Forwarder, error) {
	u, err := url.Parse(cfg.Origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.TrimSuffix(cfg.Origin, "/") != "https://"+u.Host || sign == nil ||
		(cfg.AccessPoint != "" && !id.MatchString(cfg.AccessPoint)) {
		return nil, errors.New("broker requires a fixed HTTPS origin, signer and valid access point")
	}
	if googleHost.MatchString(strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")) {
		return nil, errors.New("broker origin must be an enforcement endpoint")
	}
	switch cfg.Channel {
	case "managed":
		if cfg.AccessPoint == "" || cfg.Proxy != "" || (cfg.Host != "" && cfg.Host != u.Host) {
			return nil, errors.New("managed broker requires an access point and the API authority")
		}
		cfg.Host = u.Host
	case "egress":
		if !googleHost.MatchString(cfg.Host) || !id.MatchString(cfg.Proxy) {
			return nil, errors.New("egress broker requires a Business AI Code host and proxy ID")
		}
	default:
		return nil, errors.New("broker channel must be managed or egress")
	}

	// The provider's HTTP Host selects an Envoy virtual host. Authenticate
	// TLS to the deployment-owned origin, never to the provider hostname.
	tc := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}
	if client != nil && client.Transport != nil {
		t, ok := client.Transport.(*http.Transport)
		if !ok || t == nil || (t.TLSClientConfig != nil && t.TLSClientConfig.InsecureSkipVerify) {
			return nil, errors.New("broker requires a certificate-verifying TLS transport")
		}
		if src := t.TLSClientConfig; src != nil {
			if src.ServerName != "" && src.ServerName != u.Hostname() {
				return nil, errors.New("TLS server name must match the broker origin")
			}
			tc.RootCAs, tc.Certificates, tc.GetClientCertificate = src.RootCAs, src.Certificates, src.GetClientCertificate
			tc.VerifyConnection, tc.VerifyPeerCertificate = src.VerifyConnection, src.VerifyPeerCertificate
			tc.MinVersion, tc.MaxVersion = max(tc.MinVersion, src.MinVersion), src.MaxVersion
		}
	}
	// A proof is single-use. Go may transparently retry an idempotent request
	// after a pooled connection fails, so use one fresh HTTP/1 exchange.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	// No limit on the wait for response headers: a model that answers in one
	// piece sends them only when the answer is ready. The caller's context
	// bounds the exchange.
	transport := &http.Transport{
		TLSClientConfig: tc, Protocols: protocols, DisableKeepAlives: true, DisableCompression: true,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return &Forwarder{cfg: cfg, authority: u.Host, transport: transport, sign: sign}, nil
}

// Forward accepts one HTTP/1.1 origin-form frame and an independently measured
// executable digest. The caller must close the returned streaming body.
func (f *Forwarder) Forward(ctx context.Context, raw []byte, build string) (*http.Response, error) {
	if !processproof.ValidDigest(build) || ctx.Err() != nil {
		return nil, ErrDenied
	}
	r, body, err := parse(raw, f.cfg.Host)
	if err != nil {
		return nil, ErrDenied
	}
	r.URL.Scheme, r.URL.Host = "https", f.authority
	route, err := f.cfg.route(r, body)
	if err != nil {
		return nil, ErrDenied
	}
	assertion, err := f.sign(ctx, route, build)
	if err != nil || assertion == "" || len(assertion) > egresscallout.MaxProcessAssertionBytes {
		return nil, ErrUnavailable
	}
	r.RequestURI = ""
	r.Header.Set(egresscallout.ProcessAssertionHeader, assertion)
	response, err := f.transport.RoundTrip(r.WithContext(ctx))
	if err != nil {
		return nil, ErrUnavailable
	}
	return cleanResponse(response)
}

// Check the frame before net/http can coalesce repeated Content-Length fields,
// unfold continuation lines or consume transfer-encoding headers.
func validHeaders(head []byte) bool {
	start, headers, ok := bytes.Cut(head, []byte("\r\n"))
	if !ok || bytes.ContainsAny(start, "\r\n") {
		return false
	}
	seen := map[string]bool{}
	for line := range bytes.SplitSeq(headers, []byte("\r\n")) {
		name, _, found := bytes.Cut(line, []byte(":"))
		key := http.CanonicalHeaderKey(string(name))
		if !found || seen[key] || bytes.ContainsAny(line, "\r\n") {
			return false
		}
		switch key {
		case "Host", "Authorization", "Accept", "Content-Type", "Content-Length", "User-Agent", "X-Goog-Api-Client":
			seen[key] = true
		default:
			return false
		}
	}
	return true
}

func parse(raw []byte, host string) (*http.Request, []byte, error) {
	if len(raw) == 0 || len(raw) > 128<<10 {
		return nil, nil, ErrDenied
	}
	raw = bytes.Clone(raw)
	head, body, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !ok || !validHeaders(head) {
		return nil, nil, ErrDenied
	}
	r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(raw)))
	if err != nil || r.Proto != "HTTP/1.1" || r.Host != host || r.URL.IsAbs() ||
		!strings.HasPrefix(r.RequestURI, "/") || len(r.RequestURI) > egresscallout.MaxDestinationPathBytes || r.RequestURI != r.URL.RequestURI() ||
		r.ContentLength != int64(len(body)) || !bearer.MatchString(r.Header.Get("Authorization")) ||
		!validQuery(r.URL.RawQuery) {
		return nil, nil, ErrDenied
	}
	switch r.Method {
	case http.MethodGet:
		if len(body) != 0 {
			return nil, nil, ErrDenied
		}
	case http.MethodPost:
		mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mt != "application/json" || (len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8"))) ||
			!utf8.Valid(body) || !bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
			return nil, nil, ErrDenied
		}
	default:
		return nil, nil, ErrDenied
	}
	return r, body, nil
}

func validQuery(raw string) bool {
	q, err := url.ParseQuery(raw)
	if err != nil || strings.ContainsAny(raw, "#\\") || (raw != "" && len(q) != strings.Count(raw, "&")+1) {
		return false
	}
	seen := map[string]bool{}
	for name, values := range q {
		key := strings.ToLower(name)
		if !id.MatchString(name) || seen[key] || len(values) != 1 || !utf8.ValidString(values[0]) || strings.ContainsAny(values[0], "\r\n\x00") {
			return false
		}
		switch key {
		case "key", "api_key", "access_token", "oauth_token", "authorization":
			return false
		}
		seen[key] = true
	}
	return true
}

func (cfg Config) route(r *http.Request, body []byte) (processproof.Route, error) {
	target := egresscallout.EvaluateRequest{
		DestinationHost: cfg.Host, DestinationPath: r.URL.Path, Method: r.Method, Body: body,
		WireFormat: egresscallout.WireBusinessAICode, ProxyID: cfg.Proxy, AccessPointID: cfg.AccessPoint,
	}
	if cfg.Channel == "managed" {
		// Keep signed exchanges off unrelated tools and administration routes.
		prefix := "/ap/" + cfg.AccessPoint
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			return processproof.Route{}, ErrDenied
		}
		target.DestinationPath = strings.TrimPrefix(r.URL.Path, prefix)
		target.ProxyID, target.DestinationHost = "managed", r.URL.Hostname()
		if strings.HasPrefix(target.DestinationPath, "/v1beta/models/") {
			target.WireFormat = egresscallout.WireGenAI
		}
	}
	if r.URL.RawPath != "" || r.URL.EscapedPath() != r.URL.Path {
		return processproof.Route{}, ErrDenied
	}
	// ExtractTarget applies modelapi.ValidateJSON, including recursive
	// duplicate-field checks, before extracting either channel's target.
	if _, err := egresscallout.ExtractTarget(target); err != nil {
		return processproof.Route{}, ErrDenied
	}
	if cfg.Channel == "managed" {
		return processproof.ManagedRoute(r.Method, r.RequestURI, body), nil
	}
	var queryDigest string
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		queryDigest = processproof.Digest([]byte(r.URL.RawQuery))
	}
	return processproof.EgressRoute(r.Method, cfg.Host, r.URL.Path, queryDigest, cfg.AccessPoint, cfg.Proxy, body)
}

// Return only protocol data needed by the local client, never the original
// request, headers, trailers, TLS state, status text or an upstream error body.
func cleanResponse(in *http.Response) (*http.Response, error) {
	code := in.StatusCode
	if code < 200 || (code >= 300 && code < 400) || in.Header.Get("Content-Encoding") != "" {
		_ = in.Body.Close()
		return nil, ErrUnavailable
	}
	out := &http.Response{
		StatusCode: code, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Close: true,
		Header: make(http.Header), Body: in.Body, ContentLength: in.ContentLength,
	}
	if code >= 400 {
		_ = in.Body.Close()
		out.Body, out.ContentLength = http.NoBody, 0
		if value := in.Header.Get(errorcode.Header); codeID.MatchString(value) {
			out.Header.Set(errorcode.Header, value)
		}
		if retry, err := strconv.ParseUint(in.Header.Get("Retry-After"), 10, 32); err == nil {
			out.Header.Set("Retry-After", strconv.FormatUint(retry, 10))
		}
	} else if mt, _, err := mime.ParseMediaType(in.Header.Get("Content-Type")); err == nil && (mt == "application/json" || mt == "text/event-stream") {
		out.Header.Set("Content-Type", mt)
	}
	return out, nil
}
