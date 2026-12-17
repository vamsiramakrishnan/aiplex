package agentkey

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/sys/unix"
)

func testKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv
}

func viaAgent(t *testing.T, a agent.Agent, key ssh.PublicKey, input []byte) ([]byte, error) {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	go func() {
		defer server.Close()
		_ = agent.ServeAgent(a, server)
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	return sign(ctx, client, key, input)
}

type otherSigner struct {
	agent.Agent
	signer ssh.Signer
}

func (a otherSigner) Sign(_ ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return a.signer.Sign(rand.Reader, data)
}

func TestAgentSignsOnceWithEnrolledKey(t *testing.T) {
	priv := testKey(t)
	ring := agent.NewKeyring()
	if err := ring.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
		t.Fatal(err)
	}
	pub := priv.PublicKey
	key, err := pin(&pub)
	if err != nil {
		t.Fatal(err)
	}
	pub = ecdsa.PublicKey{} // Pinning must not retain the caller's key.
	input := []byte("eyJhbGciOiJFUzI1NiJ9.e30")
	der, err := viaAgent(t, ring, key, input)
	h := sha256.Sum256(input)
	if err != nil || !ecdsa.VerifyASN1(&priv.PublicKey, h[:], der) {
		t.Fatalf("invalid ES256 signature: %v", err)
	}
	other, err := ssh.NewSignerFromKey(testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []agent.Agent{agent.NewKeyring(), otherSigner{ring, other}} {
		if der, err := viaAgent(t, a, key, input); der != nil || !errors.Is(err, errSign) {
			t.Errorf("accepted missing or substituted key: %v", err)
		}
	}
}

func TestAgentTimeoutAndCancellation(t *testing.T) {
	key, err := pin(&testKey(t).PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, interrupt := range []bool{false, true} {
		client, server := net.Pipe()
		timeout := 50 * time.Millisecond
		if interrupt {
			timeout = time.Second
		}
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		if interrupt {
			go func() {
				_, _ = io.ReadFull(server, make([]byte, 4))
				cancel()
			}()
		}
		der, err := sign(ctx, client, key, []byte("test"))
		cancel()
		client.Close()
		server.Close()
		if der != nil || err == nil || (interrupt && !errors.Is(err, context.Canceled)) {
			t.Errorf("unexpected result on stalled agent: %v", err)
		}
	}
}

func TestPrivateSocketAndProtectedFile(t *testing.T) {
	const (
		dir  = unix.S_IFDIR
		sock = unix.S_IFSOCK
		file = unix.S_IFREG
	)
	stats := map[string]unix.Stat_t{
		"/": {Mode: dir | 0755}, "/run": {Mode: dir | 0755}, "/run/broker": {Mode: dir | 0700},
		"/run/broker/key": {Mode: sock | 0600, Nlink: 1}, "/run/config": {Mode: file | 0644},
	}
	lstat := func(path string, st *unix.Stat_t) error {
		v, ok := stats[path]
		if !ok {
			return unix.ENOENT
		}
		*st = v
		return nil
	}
	for _, tc := range []struct {
		path    string
		socket  bool
		change  string
		replace unix.Stat_t
	}{
		{"/run/broker/key", true, "/run", unix.Stat_t{Mode: dir | 0775}},
		{"/run/broker/key", true, "/run/broker", unix.Stat_t{Mode: dir | 0755}},
		{"/run/broker/key", true, "/run/broker/key", unix.Stat_t{Mode: sock | 0660, Nlink: 1}},
		{"/run/broker/key", true, "/run/broker/key", unix.Stat_t{Mode: sock | 0600, Uid: 1000, Nlink: 1}},
		{"/run/broker/key", true, "/run/broker/key", unix.Stat_t{Mode: sock | 0600, Nlink: 2}},
		{"/run/broker/key", true, "/run/broker/key", unix.Stat_t{Mode: file | 0600, Nlink: 1}},
		{"/run/config", false, "/run", unix.Stat_t{Mode: dir | 0755, Uid: 1000}},
		{"/run/config", false, "/run", unix.Stat_t{Mode: unix.S_IFLNK | 0755}},
		{"/run/config", false, "/run/config", unix.Stat_t{Mode: unix.S_IFLNK | 0644}},
		{"/run/config", false, "/run/config", unix.Stat_t{Mode: file | 0664}},
	} {
		original := stats[tc.change]
		if !protectedPath(tc.path, tc.socket, lstat) {
			t.Fatalf("rejected valid path %q", tc.path)
		}
		stats[tc.change] = tc.replace
		if protectedPath(tc.path, tc.socket, lstat) {
			t.Errorf("accepted unsafe %q at %q", tc.path, tc.change)
		}
		stats[tc.change] = original
	}
}

func TestNoAmbientAgentOrInvalidPublicKey(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "/run/broker/key")
	for _, path := range []string{"", "@abstract", "../agent", "/run/../root", "/tmp/agent", "/etc/passwd"} {
		if f, err := New(path, &testKey(t).PublicKey); f != nil || !errors.Is(err, errSocket) {
			t.Errorf("accepted untrusted socket %q", path)
		}
	}
	if CheckFile("/etc") == nil || CheckFile("relative") == nil {
		t.Fatal("accepted invalid file")
	}
	for _, pub := range []*ecdsa.PublicKey{nil, {}, {Curve: elliptic.P384()}, {Curve: elliptic.P256(), X: new(big.Int), Y: new(big.Int)}} {
		if _, err := pin(pub); err == nil {
			t.Fatal("accepted invalid key")
		}
	}
}

func TestRootPeerUsesKernelUID(t *testing.T) {
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[1])
	file := os.NewFile(uintptr(pair[0]), "test")
	defer file.Close()
	conn, err := net.FileConn(file)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if rootPeer(conn.(*net.UnixConn)) != (os.Geteuid() == 0) {
		t.Fatal("peer does not match kernel identity")
	}
}
