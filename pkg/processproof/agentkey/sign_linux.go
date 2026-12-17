// Package agentkey signs process proofs with a dedicated Linux SSH agent.
// A trusted administrator must provision a broker-only agent and disable
// forwarding. Socket credentials identify the local peer, but cannot prove
// hardware key protection or detect a privileged service relaying requests.
package agentkey

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/asn1"
	"errors"
	"math/big"
	"net"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/sys/unix"
)

var (
	errSocket = errors.New("device agent requires a root-owned 0600 socket in a protected 0700 directory")
	errSign   = errors.New("device agent unavailable or signature does not match enrolled key")
)

// New pins the enrolled P-256 device key and returns a signer for DeviceProof.
// The signer takes the original JWS signing input and returns DER. It never
// consults SSH_AUTH_SOCK. Keep the callback private to the trusted forwarder.
func New(socketPath string, pub *ecdsa.PublicKey) (func(context.Context, []byte) ([]byte, error), error) {
	key, err := pin(pub)
	if err != nil {
		return nil, err
	}
	if !protectedPath(socketPath, true, unix.Lstat) {
		return nil, errSocket
	}
	return func(ctx context.Context, input []byte) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		// Recheck after service restarts. Never reuse an authenticated connection.
		if !protectedPath(socketPath, true, unix.Lstat) {
			return nil, errSocket
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		if err != nil {
			return nil, errSign
		}
		defer func() { _ = conn.Close() }()
		if !rootPeer(conn.(*net.UnixConn)) {
			return nil, errors.New("device agent requires a local root peer")
		}
		return sign(ctx, conn, key, input)
	}, nil
}

func pin(pub *ecdsa.PublicKey) (ssh.PublicKey, error) {
	// Bytes panics on nil coordinates, so they are checked first.
	if pub == nil || pub.Curve != elliptic.P256() || pub.X == nil || pub.Y == nil { //nolint:staticcheck // SA1019: the deprecated fields are read only to reject nil.
		return nil, errors.New("device agent requires a P-256 public key")
	}
	point, err := pub.Bytes()
	if err != nil {
		return nil, err
	}
	// NewPublicKey aliases its input. Keep our own immutable copy.
	copyKey, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, err
	}
	return ssh.NewPublicKey(copyKey)
}

// CheckFile verifies an absolute path to a root-owned regular file. Symlinks
// and group or other write access are forbidden at every level of the path.
func CheckFile(path string) error {
	if !protectedPath(path, false, unix.Lstat) {
		return errors.New("broker file requires a root-owned regular file and protected parent directories")
	}
	return nil
}

func protectedPath(path string, socket bool, lstat func(string, *unix.Stat_t) error) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return false
	}
	if socket && (filepath.Dir(path) == "/" || len(path) >= len(unix.RawSockaddrUnix{}.Path)) {
		return false
	}
	// Walk from the root so no child lookup follows an untrusted parent.
	prefix := "/"
	for part := range strings.SplitSeq(path, "/") {
		prefix = filepath.Join(prefix, part)
		var st unix.Stat_t
		if lstat(prefix, &st) != nil || st.Uid != 0 || st.Mode&0022 != 0 {
			return false
		}
		if prefix == path {
			if socket {
				return st.Mode == unix.S_IFSOCK|0600 && st.Nlink == 1
			}
			return st.Mode&unix.S_IFMT == unix.S_IFREG
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || (socket && prefix == filepath.Dir(path) && st.Mode != unix.S_IFDIR|0700) {
			return false
		}
	}
	return false
}

func rootPeer(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var ok bool
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		ok = err == nil && cred.Uid == 0 && cred.Pid > 0
	})
	return err == nil && ok
}

func sign(ctx context.Context, conn net.Conn, key ssh.PublicKey, input []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok || conn.SetDeadline(deadline) != nil {
		return nil, errSign
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	sig, err := agent.NewClient(conn).Sign(key, input)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || sig == nil || len(sig.Rest) != 0 || key.Verify(input, sig) != nil {
		return nil, errSign
	}
	// SSH encodes ECDSA as two mpints. ES256 requires the same SHA-256 digest.
	var pair struct{ R, S *big.Int }
	if ssh.Unmarshal(sig.Blob, &pair) != nil {
		return nil, errSign
	}
	return asn1.Marshal(pair)
}
