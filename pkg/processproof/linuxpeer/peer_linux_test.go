package linuxpeer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func unixConn(t *testing.T, fd int) *net.UnixConn {
	t.Helper()
	f := os.NewFile(uintptr(fd), "fixture")
	defer f.Close()
	conn, err := net.FileConn(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn.(*net.UnixConn)
}

func pair(t *testing.T, kind int) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, kind|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	pidfd, err := unix.GetsockoptInt(fds[0], unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	if errors.Is(err, unix.ENOPROTOOPT) {
		unix.Close(fds[0])
		unix.Close(fds[1])
		t.Skip("kernel lacks SO_PEERPIDFD, broker fails closed")
	}
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(pidfd)
	return unixConn(t, fds[0]), unixConn(t, fds[1])
}

func fixtureDigest(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

const fixtureRequest = "GET /api HTTP/1.1\r\nHost: fixture.invalid\r\n\r\n"

func TestReceiveAndStreamResponse(t *testing.T) {
	// Use a socketpair so this works even on hosts that forbid bind().
	// The child creates its own connection and hands the receiving end to
	// the test server. The connection's peer PID must be the child's PID.
	parent, child := pair(t, unix.SOCK_SEQPACKET)
	f, err := child.File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRequestHelper$")
	cmd.ExtraFiles = []*os.File{f}
	cmd.Env = append(os.Environ(), "AIPLEX_TEST_PEER=1")
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cmd.Wait(); err != nil {
			t.Errorf("child: %v %s", err, logs.Bytes())
		}
	}()
	control := make([]byte, unix.CmsgSpace(4))
	_, n, _, _, err := parent.ReadMsgUnix(make([]byte, 1), control)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := unix.ParseSocketControlMessage(control[:n])
	if err != nil || len(msgs) != 1 {
		t.Fatalf("child control: %v", err)
	}
	fds, err := unix.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		t.Fatalf("child connection: %v", err)
	}
	server := unixConn(t, fds[0])
	defer server.Close()

	// Only this fixture trusts the owner of the freshly built test binary.
	uid := uint32(os.Getuid())
	digest := fixtureDigest(t)
	body, got, err := receive(server, uid, map[string]bool{digest: true}, uid)
	if err != nil || got != digest || string(body) != fixtureRequest {
		t.Fatalf("receive: got %q %q %v", body, got, err)
	}
	for _, chunk := range [][]byte{bytes.Repeat([]byte("x"), MaxResponsePacketBytes), []byte("tail")} {
		if _, err := server.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRequestHelper(t *testing.T) {
	if os.Getenv("AIPLEX_TEST_PEER") != "1" {
		return
	}
	parent := unixConn(t, 3)
	server, client := pair(t, unix.SOCK_SEQPACKET)
	f, err := server.File()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parent.WriteMsgUnix([]byte{1}, unix.UnixRights(int(f.Fd())), nil); err != nil {
		t.Fatal(err)
	}
	f.Close()
	server.Close()
	if err := Send(client, []byte(fixtureRequest)); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(ResponseReader(client))
	want := append(bytes.Repeat([]byte("x"), MaxResponsePacketBytes), "tail"...)
	if err != nil || !bytes.Equal(response, want) {
		t.Fatalf("response length: %d %v", len(response), err)
	}
}

func TestReceiveDeniesUnapprovedPeer(t *testing.T) {
	digest := fixtureDigest(t)
	uid := uint32(os.Getuid())
	for _, tc := range []struct {
		name       string
		uid, owner uint32
		kind       int
		approved   bool
	}{
		{"wrong user", uid + 1, uid, unix.SOCK_SEQPACKET, true},
		{"untrusted owner", uid, uid + 1, unix.SOCK_SEQPACKET, true},
		{"denied build", uid, uid, unix.SOCK_SEQPACKET, false},
		{"stream socket", uid, uid, unix.SOCK_STREAM, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, _ := pair(t, tc.kind)
			body, got, err := receive(server, tc.uid, map[string]bool{digest: tc.approved}, tc.owner)
			if err == nil || body != nil || got != "" {
				t.Fatal("accepted untrusted peer")
			}
		})
	}
	if uid != 0 {
		server, _ := pair(t, unix.SOCK_SEQPACKET)
		if _, _, err := Receive(server, uid, map[string]bool{digest: true}); !errors.Is(err, errPeer) {
			t.Fatalf("unprivileged owner accepted: %v", err)
		}
	}
}

func TestReceiveRejectsUnboundPackets(t *testing.T) {
	uid := uint32(os.Getuid())
	digest := fixtureDigest(t)
	for _, tc := range []string{"challenge", "oversize", "empty", "ancillary", "inherited"} {
		t.Run(tc, func(t *testing.T) {
			server, client := pair(t, unix.SOCK_SEQPACKET)
			result := make(chan error, 1)
			go func() {
				_, _, err := receive(server, uid, map[string]bool{digest: true}, uid)
				result <- err
			}()
			if tc == "inherited" {
				// A child has the same UID, build and connected descriptor.
				// Per-message credentials reveal the different sender.
				f, err := client.File()
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				cmd := exec.Command(os.Args[0], "-test.run=^TestInheritedSocketHelper$")
				cmd.ExtraFiles = []*os.File{f}
				cmd.Env = append(os.Environ(), "AIPLEX_TEST_PEER=1")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("child: %v %s", err, out)
				}
			} else {
				packet := make([]byte, challengeSize+1)
				if n, err := client.Read(packet); err != nil || n != challengeSize {
					t.Fatalf("challenge: %d %v", n, err)
				}
				var control []byte
				switch tc {
				case "challenge":
					packet[0] ^= 1
				case "oversize":
					packet = append(packet, make([]byte, MaxRequestBytes)...)
				case "empty":
					packet = packet[:challengeSize]
				case "ancillary":
					control = unix.UnixRights(int(os.Stdin.Fd()))
				}
				if _, _, err := client.WriteMsgUnix(packet, control, nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-result; !errors.Is(err, errFrame) {
				t.Fatalf("want rejected frame, got %v", err)
			}
		})
	}
}

func TestInheritedSocketHelper(t *testing.T) {
	if os.Getenv("AIPLEX_TEST_PEER") != "1" {
		return
	}
	if err := Send(unixConn(t, 3), []byte("fixture request")); err != nil {
		t.Fatal(err)
	}
}

func TestSendRejectsOversizedChallengeAndRequest(t *testing.T) {
	server, client := pair(t, unix.SOCK_SEQPACKET)
	if err := Send(client, make([]byte, MaxRequestBytes+1)); !errors.Is(err, errFrame) {
		t.Fatal(err)
	}
	if _, err := server.Write(bytes.Repeat([]byte{1}, challengeSize+1)); err != nil {
		t.Fatal(err)
	}
	if err := Send(client, []byte("fixture request")); !errors.Is(err, errFrame) {
		t.Fatal(err)
	}
}

func TestOversizeResponsePacketRejectedWithoutExposingPrefix(t *testing.T) {
	server, client := pair(t, unix.SOCK_SEQPACKET)
	if _, err := server.Write(make([]byte, MaxResponsePacketBytes+1)); err != nil {
		t.Fatal(err)
	}
	reader := ResponseReader(client)
	for range 2 {
		if n, err := reader.Read(make([]byte, 32)); n != 0 || !errors.Is(err, errFrame) {
			t.Fatalf("read %d: %v", n, err)
		}
	}
}
