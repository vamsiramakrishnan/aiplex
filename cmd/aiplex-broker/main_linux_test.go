package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof/broker"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof/linuxpeer"
	"golang.org/x/sys/unix"
)

func TestApproved(t *testing.T) {
	uid, root := uint32(1001), uint32(0)
	build := processproof.Digest([]byte("fixture"))
	good := config{UID: &uid, DeviceID: "device-24", Builds: []string{build}}
	if approved, err := good.approved(); err != nil || !approved[build] || len(approved) != 1 {
		t.Fatal("valid device policy rejected")
	}
	for _, change := range []func(*config){
		func(c *config) { c.UID = nil },
		func(c *config) { c.UID = &root },
		func(c *config) { c.DeviceID = "" },
		func(c *config) { c.Builds = nil },
		func(c *config) { c.Builds = []string{build, "bad"} },
		func(c *config) { c.Builds = []string{strings.ToUpper(build)} },
	} {
		bad := good
		change(&bad)
		if approved, err := bad.approved(); err == nil || approved != nil {
			t.Fatal("accepted invalid device policy")
		}
	}
}

func TestBrokerKeyProtection(t *testing.T) {
	for _, mode := range []os.FileMode{0400, 0600} {
		if !privateKeyMode(mode) {
			t.Errorf("refused %v", mode)
		}
	}
	for _, mode := range []os.FileMode{0444, 0640, 0644, 0700, 0600 | os.ModeDir, 0400 | os.ModeSymlink, 0600 | os.ModeSetuid} {
		if privateKeyMode(mode) {
			t.Errorf("accepted %v", mode)
		}
	}
	if _, err := readBrokerFile("relative.pem", true); err == nil {
		t.Fatal("unprotected key path accepted")
	}
}

func transportPair(t *testing.T, days int, usage x509.ExtKeyUsage) ([]byte, []byte, *ecdsa.PublicKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().AddDate(0, 0, days)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	priv, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}), &key.PublicKey
}

func TestBrokerPrivateEdgeMTLS(t *testing.T) {
	cert, key, _ := transportPair(t, 0, x509.ExtKeyUsageClientAuth)
	_, _, pub := transportPair(t, 0, x509.ExtKeyUsageClientAuth)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.VerifiedChains) == 0 || r.Host != "businessaicode.googleapis.com" {
			t.Error("missing device authentication or wrong BAIC authority")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cert) {
		t.Fatal("invalid fixture")
	}
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	srv.StartTLS()
	defer srv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	cfg := config{ClientCert: "cert", ClientKey: "key", CA: "ca"}
	client, err := cfg.client(pub, func(path string, private bool) ([]byte, error) {
		if private != (path == "key") {
			t.Fatal("wrong path protection")
		}
		return map[string][]byte{"cert": cert, "key": key, "ca": ca}[path], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(key, make([]byte, len(key))) {
		t.Error("private PEM retained")
	}
	f, err := broker.New(broker.Config{Origin: srv.URL, Channel: "egress", Host: "businessaicode.googleapis.com", Proxy: "edge"}, client,
		func(_ context.Context, _ processproof.Route, _ string) (string, error) {
			return "test.proof.bytes", nil
		})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := f.Forward(t.Context(), []byte("GET /v1beta:fetchLicenses HTTP/1.1\r\nHost: businessaicode.googleapis.com\r\nAuthorization: Bearer synthetic\r\n\r\n"), processproof.Digest([]byte("verified")))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal("edge did not accept client certificate")
	}
}

func TestInvalidTransportCredentials(t *testing.T) {
	cert, key, same := transportPair(t, 0, x509.ExtKeyUsageClientAuth)
	_, wrong, pub := transportPair(t, 0, x509.ExtKeyUsageClientAuth)
	expired, expiredKey, _ := transportPair(t, -1, x509.ExtKeyUsageClientAuth)
	future, futureKey, _ := transportPair(t, 1, x509.ExtKeyUsageClientAuth)
	server, serverKey, _ := transportPair(t, 0, x509.ExtKeyUsageServerAuth)
	files := map[string][]byte{"cert": cert, "key": key, "wrong": wrong, "expired": expired, "expiredKey": expiredKey, "future": future, "futureKey": futureKey, "server": server, "serverKey": serverKey, "bad": []byte("sensitive-fixture"), "combined": append(bytes.Clone(cert), key...)}
	read := func(path string, _ bool) ([]byte, error) { return bytes.Clone(files[path]), nil }
	for _, tt := range []struct {
		cert, key string
		pub       *ecdsa.PublicKey
	}{
		{"cert", "", pub}, {"", "key", pub}, {"cert", "cert", pub}, {"cert", "wrong", pub}, {"cert", "key", same},
		{"expired", "expiredKey", pub}, {"future", "futureKey", pub}, {"server", "serverKey", pub}, {"bad", "key", pub}, {"combined", "key", pub},
	} {
		c := config{ClientCert: tt.cert, ClientKey: tt.key}
		if _, err := c.client(tt.pub, read); err == nil || strings.Contains(err.Error(), "sensitive-fixture") {
			t.Errorf("certificate validation failed for %s/%s", tt.cert, tt.key)
		}
	}
	if _, err := (config{CA: "bad"}).client(pub, read); err == nil {
		t.Fatal("bad CA accepted")
	}
	plain, err := (config{}).client(pub, read)
	if err != nil {
		t.Fatal(err)
	}
	tc := plain.Transport.(*http.Transport).TLSClientConfig
	if tc.RootCAs != nil || tc.InsecureSkipVerify || len(tc.Certificates) != 0 || tc.MinVersion < tls.VersionTLS12 {
		t.Fatal("changed default TLS trust")
	}
}

func TestLargeChunkedResponseOverUnixpacket(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	var pair [2]*net.UnixConn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socketpair")
		c, err := net.FileConn(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		pair[i] = c.(*net.UnixConn)
	}
	// bytes.Reader.WriteTo sends the entire body to the HTTP chunk writer
	// in one call, including a tail shorter than a packet.
	want := bytes.Repeat([]byte("data: a\n\n"), 100000)
	done := make(chan error, 1)
	go func() {
		resp := http.Response{
			StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1,
			Header:           http.Header{"Content-Type": {"text/event-stream"}},
			TransferEncoding: []string{"chunked"}, ContentLength: -1,
			Body: io.NopCloser(bytes.NewReader(want)),
		}
		err := resp.Write(packetWriter{pair[0]})
		_ = pair[0].CloseWrite()
		done <- err
	}()
	r, err := http.ReadResponse(bufio.NewReader(linuxpeer.ResponseReader(pair[1])), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	got, err := io.ReadAll(r.Body)
	if writerErr := <-done; writerErr != nil {
		t.Fatal(writerErr)
	}
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("received %d of %d bytes: %v", len(got), len(want), err)
	}
}

func TestExamplePolicy(t *testing.T) {
	raw, err := os.ReadFile("../../examples/process-broker/broker.json")
	if err != nil {
		t.Fatal(err)
	}
	var c config
	if err := processproof.DecodeStrict(raw, &c); err != nil {
		t.Fatal(err)
	}
	if _, err := c.approved(); err == nil {
		t.Fatal("placeholder policy must not permit dispatch")
	}
	c.Builds = []string{processproof.Digest([]byte("approved executable"))}
	c.DeviceID = "dev-0123456789abcdef01234567"
	if _, err := c.approved(); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.New(c.Forward, nil, func(context.Context, processproof.Route, string) (string, error) { panic("unexpected signing") }); err != nil {
		t.Fatal(err)
	}
	if c.Forward.Proxy != "egress-west" || c.Forward.AccessPoint != "ide" || c.Roots["regional-7"] == "" || c.ClientKey == "" || c.ClientCert == "" {
		t.Fatal("example does not match the documented mutual TLS deployment")
	}
}
