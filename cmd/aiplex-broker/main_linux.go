// Command aiplex-broker serves one authenticated Linux unixpacket exchange
// per systemd socket activation. It never exposes a token or signing RPC.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof/agentkey"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof/broker"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof/linuxpeer"
)

type config struct {
	UID        *uint32           `json:"uid"`
	DeviceID   string            `json:"device_id"`
	Issuer     string            `json:"issuer"`
	Audience   string            `json:"audience"`
	Roots      map[string]string `json:"enrollment_keys"`
	Signer     string            `json:"antigravity_signer"`
	Builds     []string          `json:"antigravity_builds"`
	Enrollment string            `json:"enrollment_file"`
	Agent      string            `json:"agent_socket"`
	CA         string            `json:"ca_file,omitempty"`
	ClientCert string            `json:"client_cert_file,omitempty"`
	ClientKey  string            `json:"client_key_file,omitempty"`
	Forward    broker.Config     `json:"forward"`
}

func main() {
	path := flag.String("config", "/etc/aiplex/broker.json", "protected JSON policy")
	check := flag.Bool("check", false, "verify policy, enrollment and local device key without contacting the provider")
	flag.Parse()
	if err := run(*path, *check); err != nil {
		fmt.Fprintln(os.Stderr, "aiplex-broker:", err)
		os.Exit(1)
	}
}

func readProtected(path string) ([]byte, error) {
	return readBrokerFile(path, false)
}

func readBrokerFile(path string, private bool) ([]byte, error) {
	if err := agentkey.CheckFile(path); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open protected broker input")
	}
	defer func() { _ = f.Close() }()
	if private {
		info, err := f.Stat()
		if err != nil || !privateKeyMode(info.Mode()) {
			return nil, errors.New("client_key_file must have mode 0400 or 0600")
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(data) > 65536 {
		return nil, errors.New("unreadable broker input or size exceeds 64 KiB")
	}
	return data, nil
}

func (c config) approved() (map[string]bool, error) {
	if c.UID == nil || *c.UID == 0 || !processproof.ValidID(c.DeviceID) || len(c.Builds) == 0 {
		return nil, errors.New("set a non-root uid, device_id and approved builds")
	}
	approved := make(map[string]bool, len(c.Builds))
	for _, build := range c.Builds {
		if !processproof.ValidDigest(build) {
			return nil, errors.New("approved build must be lowercase SHA-256 hex")
		}
		approved[build] = true
	}
	return approved, nil
}

func (c config) forwarder(check bool) (*broker.Forwarder, error) {
	roots, err := processproof.Roots(c.Roots)
	if err != nil {
		return nil, err
	}
	raw, err := readProtected(c.Enrollment)
	if err != nil {
		return nil, fmt.Errorf("enrollment_file: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	e, err := processproof.VerifyEnrollment(token, roots, c.Issuer, c.Audience, time.Now())
	if err != nil || e.DeviceID != c.DeviceID {
		return nil, errors.New("check enrollment signature, device_id, issuer, audience and expiry")
	}
	pub, err := processproof.ParsePublicKey(e.PublicKey)
	if err != nil {
		return nil, err
	}
	sign, err := agentkey.New(c.Agent, pub)
	if err != nil {
		return nil, err
	}
	if check {
		var nonce [32]byte
		_, _ = rand.Read(nonce[:])
		if _, err := sign(context.Background(), nonce[:]); err != nil {
			return nil, err
		}
	}
	proof, err := processproof.DeviceProof(token, roots, c.Issuer, c.Audience, c.Signer, sign)
	if err != nil {
		return nil, err
	}
	client, err := c.client(pub, readBrokerFile)
	if err != nil {
		return nil, err
	}
	return broker.New(c.Forward, client, proof)
}

func privateKeyMode(mode os.FileMode) bool { return mode == 0400 || mode == 0600 }

// client uses system trust unless an administrator supplies a dedicated CA.
// Device transport and process proof use separate keys and rotation schedules.
func (c config) client(pub *ecdsa.PublicKey, read func(string, bool) ([]byte, error)) (*http.Client, error) {
	if (c.ClientCert == "") != (c.ClientKey == "") || (c.ClientCert != "" && c.ClientCert == c.ClientKey) {
		return nil, errors.New("provide client_cert_file and client_key_file together as separate files")
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.CA != "" {
		ca, err := read(c.CA, false)
		if err != nil {
			return nil, fmt.Errorf("ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if bytes.Contains(ca, []byte("PRIVATE KEY")) || !pool.AppendCertsFromPEM(ca) {
			return nil, errors.New("ca_file needs a PEM trust anchor")
		}
		tc.RootCAs = pool
	}
	if c.ClientCert != "" {
		cert, err := read(c.ClientCert, false)
		if err != nil {
			return nil, fmt.Errorf("client_cert_file: %w", err)
		}
		key, err := read(c.ClientKey, true)
		if err != nil {
			return nil, fmt.Errorf("client_key_file: %w", err)
		}
		defer clear(key)
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil || bytes.Contains(cert, []byte("PRIVATE KEY")) || !usablePair(pair, pub, time.Now()) {
			return nil, errors.New("check client certificate validity, client auth usage and matching transport key distinct from the enrollment key")
		}
		tc.Certificates = []tls.Certificate{pair}
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: tc}}, nil
}

func usablePair(pair tls.Certificate, pub *ecdsa.PublicKey, now time.Time) bool {
	for i, der := range pair.Certificate {
		cert, err := x509.ParseCertificate(der)
		if err != nil || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
			return false
		}
		if i == 0 {
			if pub == nil || pub.Equal(cert.PublicKey) || cert.IsCA || (cert.KeyUsage != 0 && cert.KeyUsage&x509.KeyUsageDigitalSignature == 0) {
				return false
			}
			clientAuth := len(cert.ExtKeyUsage) == 0 && len(cert.UnknownExtKeyUsage) == 0
			for _, usage := range cert.ExtKeyUsage {
				clientAuth = clientAuth || usage == x509.ExtKeyUsageClientAuth || usage == x509.ExtKeyUsageAny
			}
			if !clientAuth {
				return false
			}
		}
	}
	return len(pair.Certificate) != 0
}

func run(path string, check bool) error {
	raw, err := readProtected(path)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	var c config
	if err := processproof.DecodeStrict(raw, &c); err != nil {
		return err
	}
	approved, err := c.approved()
	if err != nil {
		return err
	}
	f, err := c.forwarder(check)
	if err != nil {
		return err
	}
	if check {
		fmt.Println("Verified local policy, enrollment and signing key. No upstream request sent.")
		return nil
	}
	conn, err := net.FileConn(os.Stdin)
	if err != nil {
		return errors.New("expected one accepted unixpacket socket on stdin")
	}
	defer func() { _ = conn.Close() }()
	peer, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("expected a local Unix peer")
	}
	if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	request, build, err := linuxpeer.Receive(peer, *c.UID, approved)
	if err != nil {
		return errors.New("denied peer, executable or request frame")
	}
	return serve(peer, f, request, build)
}

func serve(peer *net.UnixConn, f *broker.Forwarder, request []byte, build string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := peer.SetDeadline(deadline); err != nil {
		return err
	}
	resp, err := f.Forward(ctx, request, build)
	if err != nil {
		code := http.StatusServiceUnavailable
		if errors.Is(err, broker.ErrDenied) {
			code = http.StatusForbidden
		}
		_, _ = fmt.Fprintf(peer, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", code, http.StatusText(code))
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := resp.Write(packetWriter{peer}); err != nil {
		return errors.New("stream interrupted, check the usage ledger before retrying")
	}
	return nil
}

// HTTP can write a whole chunk in one call. Keep every unixpacket within
// the receiver's frame limit while retaining backpressure on large streams.
type packetWriter struct{ dst io.Writer }

func (w packetWriter) Write(data []byte) (int, error) {
	written := 0
	for written < len(data) {
		size := min(len(data)-written, linuxpeer.MaxResponsePacketBytes)
		n, err := w.dst.Write(data[written : written+size])
		written += n
		if err != nil {
			return written, err
		}
		if n != size {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}
