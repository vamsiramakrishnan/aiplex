// Package linuxpeer attributes one cooperative unixpacket request to a pinned
// native Linux executable. It requires a trusted host and a protected socket.
package linuxpeer

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

const (
	// MaxRequestBytes includes the complete request line, headers and body.
	MaxRequestBytes = 128 << 10
	// MaxResponsePacketBytes bounds one write, not the whole HTTP response.
	MaxResponsePacketBytes = 128 << 10
	challengeSize          = 32
)

var (
	errPeer  = errors.New("unverified Linux process or executable")
	errFrame = errors.New("invalid broker request packet")
)

// Send answers the broker's challenge with one complete HTTP request. Dial a
// fresh, protected unixpacket socket and set a deadline first. Read the HTTP
// response via ResponseReader. The caller owns the connection.
func Send(conn *net.UnixConn, rawHTTP []byte) error {
	if conn == nil || len(rawHTTP) == 0 || len(rawHTTP) > MaxRequestBytes {
		return errFrame
	}
	packet := make([]byte, challengeSize+len(rawHTTP))
	n, _, flags, _, err := conn.ReadMsgUnix(packet[:challengeSize], nil)
	if err != nil {
		return err
	}
	if n != challengeSize || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 {
		return errFrame
	}
	copy(packet[challengeSize:], rawHTTP)
	_, err = conn.Write(packet)
	return err
}

// ResponseReader streams the response without discarding the tail of a
// unixpacket when an HTTP parser issues short reads. The caller closes conn.
func ResponseReader(conn *net.UnixConn) io.Reader {
	return &packetReader{conn: conn}
}

type packetReader struct {
	conn    *net.UnixConn
	buf     [MaxResponsePacketBytes]byte
	pending []byte
	err     error
}

func (r *packetReader) Read(p []byte) (int, error) {
	if len(p) == 0 || r.err != nil {
		return 0, r.err
	}
	if len(r.pending) == 0 {
		n, _, flags, _, err := r.conn.ReadMsgUnix(r.buf[:], nil)
		if errors.Is(err, io.EOF) {
			err = io.EOF // ReadMsgUnix wraps EOF in net.OpError.
		}
		if err != nil {
			r.err = err
			return 0, err
		}
		if n == 0 || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 {
			r.err = errFrame
			return 0, r.err
		}
		r.pending = r.buf[:n]
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

// Receive uses the socket peer, per-message sender and running image to
// authenticate one request. uid and approved (lowercase SHA-256 digests) must
// come from protected operator policy. Set a deadline before calling. Parse and
// validate the HTTP request separately, write a response, then close conn.
func Receive(conn *net.UnixConn, uid uint32, approved map[string]bool) ([]byte, string, error) {
	return receive(conn, uid, approved, 0)
}

func receive(conn *net.UnixConn, uid uint32, approved map[string]bool, imageOwner uint32) ([]byte, string, error) {
	if conn == nil || len(approved) == 0 {
		return nil, "", errPeer
	}
	peer, pidfd, err := identify(conn)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = unix.Close(pidfd) }()
	if peer.Uid != uid || peer.Pid <= 0 || !alive(pidfd) {
		return nil, "", errPeer
	}
	// Keep the image open until the post-receive check so an inode cannot
	// be recycled. Only hash it once, without trusting a process cache.
	exe, before, err := inspect(peer, imageOwner)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = exe.Close() }()
	h := sha256.New()
	size, err := io.Copy(h, exe)
	digest := hex.EncodeToString(h.Sum(nil))
	if err != nil || size != before.Size || !approved[digest] || !alive(pidfd) {
		return nil, "", errPeer
	}

	// A packet queued before the first measurement cannot know the challenge.
	// The per-packet credentials must still match the original socket opener.
	var nonce [challengeSize]byte
	_, _ = rand.Read(nonce[:])
	if _, err := conn.Write(nonce[:]); err != nil {
		return nil, "", err
	}
	packet := make([]byte, challengeSize+MaxRequestBytes)
	// Allow room only for credentials. The kernel closes excess rights and
	// reports MSG_CTRUNC. Also reject and close any rights delivered in-band.
	control := make([]byte, unix.CmsgSpace(unix.SizeofUcred))
	n, oobn, flags, _, err := conn.ReadMsgUnix(packet, control)
	if err != nil {
		return nil, "", err
	}
	if !sameSender(control[:oobn], peer) || flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0 ||
		n <= challengeSize || !bytes.Equal(nonce[:], packet[:challengeSize]) {
		return nil, "", errFrame
	}
	current, after, err := inspect(peer, imageOwner)
	if err != nil {
		return nil, "", err
	}
	_ = current.Close()
	if before.Dev != after.Dev || before.Ino != after.Ino || before.Size != after.Size ||
		before.Ctim != after.Ctim || before.Mtim != after.Mtim || !alive(pidfd) {
		return nil, "", errPeer
	}
	return packet[challengeSize:n], digest, nil
}

func identify(conn *net.UnixConn) (*unix.Ucred, int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, -1, err
	}
	var peer *unix.Ucred
	var sockErr error
	pidfd := -1
	err = raw.Control(func(fd uintptr) {
		kind, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_TYPE)
		if err != nil || kind != unix.SOCK_SEQPACKET {
			sockErr = errFrame
			return
		}
		if sockErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSCRED, 1); sockErr != nil {
			return
		}
		if peer, sockErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); sockErr != nil {
			return
		}
		pidfd, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	})
	if err != nil || sockErr != nil || pidfd < 0 {
		return nil, -1, errors.New("broker requires Linux unixpacket peer credentials and SO_PEERPIDFD")
	}
	return peer, pidfd, nil
}

func sameSender(control []byte, peer *unix.Ucred) bool {
	msgs, err := unix.ParseSocketControlMessage(control)
	if err != nil {
		return false
	}
	for i := range msgs {
		if fds, err := unix.ParseUnixRights(&msgs[i]); err == nil {
			for _, fd := range fds {
				_ = unix.Close(fd)
			}
		}
	}
	if len(msgs) != 1 || len(msgs[0].Data) != unix.SizeofUcred {
		return false
	}
	sender, err := unix.ParseUnixCredentials(&msgs[0])
	return err == nil && *sender == *peer
}

func alive(pidfd int) bool {
	n, err := unix.Poll([]unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}, 0)
	return err == nil && n == 0
}

func inspect(peer *unix.Ucred, owner uint32) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	proc := "/proc/" + strconv.Itoa(int(peer.Pid))
	if !sameNamespaces(proc) || !sameIDs(proc, peer) {
		return nil, st, errPeer
	}
	exe, err := os.Open(proc + "/exe")
	if err != nil {
		return nil, st, errPeer
	}
	if err := unix.Fstat(int(exe.Fd()), &st); err != nil || st.Uid != owner || st.Nlink == 0 ||
		st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&0o022 != 0 || st.Mode&0o111 == 0 {
		_ = exe.Close()
		return nil, st, errPeer
	}
	return exe, st, nil
}

func sameNamespaces(proc string) bool {
	for _, name := range []string{"pid", "user", "mnt"} {
		self, err := os.Stat("/proc/self/ns/" + name)
		if err != nil {
			return false
		}
		other, err := os.Stat(proc + "/ns/" + name)
		if err != nil || !os.SameFile(self, other) {
			return false
		}
	}
	return true
}

func sameIDs(proc string, peer *unix.Ucred) bool {
	// Real, effective, saved and filesystem IDs must all agree.
	status, err := os.ReadFile(proc + "/status")
	if err != nil {
		return false
	}
	matches := func(field string, id uint32) bool {
		return bytes.Contains(status, []byte(fmt.Sprintf("\n%s:\t%[2]d\t%[2]d\t%[2]d\t%[2]d\n", field, id)))
	}
	return matches("Uid", peer.Uid) && matches("Gid", peer.Gid)
}
