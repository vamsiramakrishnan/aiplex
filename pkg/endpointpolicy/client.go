// Package endpointpolicy supplies an operator-pinned outbound network boundary.
// It validates origins and pins validated DNS answers at dial time, retaining
// normal TLS hostname verification. It never uses ambient HTTP proxies.
package endpointpolicy

import (
	"cmp"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultConnectTimeout        = 10 * time.Second
	DefaultResponseHeaderTimeout = 5 * time.Minute
	DefaultRequestTimeout        = 15 * time.Second

	tlsHandshakeTimeout = 10 * time.Second // net/http's default, set here so that Limits can report it
	minAddressTimeout   = 2 * time.Second  // the least net.Dialer gives one address of a name
)

type Resolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

// Config is the network object of the connections file. Its JSON encoding is
// part of the digests that pin a quota attempt or a governance binding to its
// configuration, so a new field must encode to nothing while it is unset.
type Config struct {
	AllowedOrigins    []string `json:"allowed_origins"`
	AllowPrivateCIDRs []string `json:"allow_private_cidrs,omitempty"`
	AllowLoopback     bool     `json:"allow_loopback,omitempty"`
	// Timeout sets each of the three limits below that is not set itself.
	Timeout time.Duration `json:"timeout,omitempty"`
	// ConnectTimeout covers the DNS answer and the TCP connection, for all
	// addresses of a name together.
	ConnectTimeout time.Duration `json:"connect_timeout,omitempty"`
	// ResponseHeaderTimeout is how long StreamingClient waits for the response
	// headers once the request is sent.
	ResponseHeaderTimeout time.Duration `json:"response_header_timeout,omitempty"`
	// RequestTimeout covers a whole call of Client, including the body.
	RequestTimeout time.Duration `json:"request_timeout,omitempty"`
	Resolver       Resolver      `json:"-"`
	TLSConfig      *tls.Config   `json:"-"`
}

// Limits are the time limits a policy applies.
type Limits struct{ Connect, TLSHandshake, ResponseHeader, Request time.Duration }

type Policy struct {
	origins  map[string]bool
	private  []netip.Prefix
	loopback bool
	resolver Resolver
	limits   Limits
	dialer   net.Dialer
	tls      *tls.Config
}

func New(cfg Config) (*Policy, error) {
	if min(cfg.Timeout, cfg.ConnectTimeout, cfg.ResponseHeaderTimeout, cfg.RequestTimeout) < 0 {
		return nil, fmt.Errorf("negative timeout")
	}
	p := &Policy{
		origins:  map[string]bool{},
		loopback: cfg.AllowLoopback,
		resolver: cfg.Resolver,
		limits: Limits{
			Connect:        cmp.Or(cfg.ConnectTimeout, cfg.Timeout, DefaultConnectTimeout),
			TLSHandshake:   tlsHandshakeTimeout,
			ResponseHeader: cmp.Or(cfg.ResponseHeaderTimeout, cfg.Timeout, DefaultResponseHeaderTimeout),
			Request:        cmp.Or(cfg.RequestTimeout, cfg.Timeout, DefaultRequestTimeout),
		},
		// Three unanswered probes, 15s apart, end an idle connection after about
		// one minute. Go's default of nine takes two and a half.
		dialer: net.Dialer{KeepAliveConfig: net.KeepAliveConfig{Enable: true, Count: 3}},
		tls:    cfg.TLSConfig,
	}
	if p.resolver == nil {
		p.resolver = net.DefaultResolver
	}
	if p.tls != nil {
		p.tls = p.tls.Clone()
	}
	if p.tls != nil && p.tls.InsecureSkipVerify {
		return nil, fmt.Errorf("TLS verification cannot be disabled")
	}
	for _, raw := range cfg.AllowedOrigins {
		u, e := parse(raw, cfg.AllowLoopback)
		if e != nil {
			return nil, e
		}
		if u.Path != "" && u.Path != "/" || u.RawQuery != "" {
			return nil, fmt.Errorf("allowed origin cannot include a path/query")
		}
		p.origins[origin(u)] = true
	}
	if len(p.origins) == 0 {
		return nil, fmt.Errorf("at least one explicit origin required")
	}
	for _, raw := range cfg.AllowPrivateCIDRs {
		v, e := netip.ParsePrefix(raw)
		if e != nil {
			return nil, e
		}
		p.private = append(p.private, v)
	}
	return p, nil
}
func parse(raw string, local bool) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, "\r\n\\") {
		return nil, fmt.Errorf("invalid endpoint URL")
	}
	if u.Scheme != "https" {
		ip, e := netip.ParseAddr(u.Hostname())
		isLocal := u.Hostname() == "localhost" || (e == nil && ip.IsLoopback())
		if u.Scheme != "http" || !local || !isLocal {
			return nil, fmt.Errorf("HTTPS required; loopback HTTP requires explicit opt-in")
		}
	}
	if strings.Contains(u.Hostname(), "%") {
		return nil, fmt.Errorf("scoped addresses unsupported")
	}
	return u, nil
}
func origin(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}
func (p *Policy) ValidateURL(raw string) error {
	u, e := parse(raw, p.loopback)
	if e != nil {
		return e
	}
	if !p.origins[origin(u)] {
		return fmt.Errorf("origin not approved")
	}
	return nil
}
func (p *Policy) allowed(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	// Metadata and platform-reserved endpoints remain prohibited even if a broad
	// corporate CIDR was approved. Never turn private networking into metadata access.
	for _, block := range []string{"169.254.0.0/16", "100.100.100.200/32", "168.63.129.16/32", "fd00:ec2::254/128", "fd20:ce::254/128"} {
		if netip.MustParsePrefix(block).Contains(ip) {
			return false
		}
	}
	if ip.IsLoopback() {
		return p.loopback
	}
	if ip.IsPrivate() {
		for _, prefix := range p.private {
			if prefix.Contains(ip) {
				return true
			}
		}
		return false
	}
	return ip.IsGlobalUnicast()
}
func (p *Policy) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, e := net.SplitHostPort(address)
	if e != nil {
		return nil, e
	}
	// Dialing must also be origin-authorized; hostname alone is insufficient.
	authorized, plain := false, true
	for o := range p.origins {
		u, _ := url.Parse(o)
		if strings.EqualFold(u.Hostname(), host) && u.Port() == port {
			authorized = true
			if u.Scheme == "https" {
				plain = false
			}
		}
	}
	if !authorized {
		return nil, fmt.Errorf("dial destination not approved")
	}
	ctx, cancel := context.WithTimeout(ctx, p.limits.Connect)
	defer cancel()
	var ips []netip.Addr
	if ip, e := netip.ParseAddr(host); e == nil {
		ips = []netip.Addr{ip}
	} else {
		ips, e = p.resolver.LookupNetIP(ctx, "ip", host)
		if e != nil {
			return nil, e
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("empty DNS answer")
	}
	for _, ip := range ips {
		if !p.allowed(ip) {
			return nil, fmt.Errorf("DNS answer includes disallowed address")
		}
		// Plain http is permitted only to loopback (allow_loopback): a name such
		// as localhost must resolve to loopback addresses only, never to a public
		// or private one, which would carry the request over the network
		// unencrypted. The https rules are unchanged.
		if plain && !ip.Unmap().IsLoopback() {
			return nil, fmt.Errorf("plain http origin resolved to a non-loopback address")
		}
	}
	// Each address gets an equal share of the time that is left, as in
	// net.Dialer, so that a silent one cannot use up the limit of the others.
	deadline, _ := ctx.Deadline()
	var last error
	for i, ip := range ips {
		d := p.dialer
		d.Timeout = max(time.Until(deadline)/time.Duration(len(ips)-i), minAddressTimeout)
		conn, e := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if e == nil {
			return conn, nil
		}
		last = e
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

type transport struct {
	policy *Policy
	next   http.RoundTripper
}

func (t transport) RoundTrip(req *http.Request) (*http.Response, error) {
	if e := t.policy.ValidateURL(req.URL.String()); e != nil {
		return nil, e
	}
	if req.Host != "" && !strings.EqualFold(req.Host, req.URL.Host) {
		return nil, fmt.Errorf("Host override prohibited")
	}
	return t.next.RoundTrip(req)
}

func (t transport) CloseIdleConnections() {
	if c, ok := t.next.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// Limits returns the limits in force. A nil policy, which is what a runtime
// without approved origins has, applies none.
func (p *Policy) Limits() Limits {
	if p == nil {
		return Limits{}
	}
	return p.limits
}

func (p *Policy) client(header, total time.Duration) *http.Client {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil
	base.DialContext = p.DialContext
	base.TLSHandshakeTimeout = p.limits.TLSHandshake
	base.ResponseHeaderTimeout = header
	// A PING after 30s of silence, and no answer within 15s, ends an HTTP/2
	// connection. A call on a dead one would otherwise wait for the header limit.
	base.HTTP2 = &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 15 * time.Second}
	if p.tls != nil {
		base.TLSClientConfig = p.tls.Clone()
	}
	return &http.Client{Transport: transport{p, base}, Timeout: total, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Client is for calls that are expected to end quickly, such as tokens,
// governance and hooks: the request limit covers the whole call.
func (p *Policy) Client() *http.Client { return p.client(p.limits.Request, p.limits.Request) }

func NewClient(cfg Config) (*http.Client, error) {
	p, e := New(cfg)
	if e != nil {
		return nil, e
	}
	return p.Client(), nil
}

// StreamingClient is for model, tool and agent calls. It has the connect and
// response header limits but leaves the body lifetime to request cancellation
// and the protocol adapter's frame/session bounds.
func (p *Policy) StreamingClient() *http.Client { return p.client(p.limits.ResponseHeader, 0) }
