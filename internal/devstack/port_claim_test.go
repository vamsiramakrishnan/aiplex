package devstack

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
)

// A port that is already taken is refused before the stack opens anything.
func TestStartRefusesATakenAPIPort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	_, err = Start(context.Background(), Options{APIBinary: "aiplex-api-not-started", Port: port, Dir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "is already in use") {
		t.Fatalf("Start on a taken port: %v", err)
	}
}

// While the claim is held nothing else can bind the API port, so the stack's
// own listeners cannot take it; once released, the API process can.
func TestClaimedPortIsHeldUntilReleased(t *testing.T) {
	port, err := FreePort()
	if err != nil {
		t.Fatal(err)
	}
	claim, err := claimPort(port)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
		t.Fatal("a second listener bound the claimed port")
	}
	if err := claim.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("the port is not free after the claim is released: %v", err)
	}
	again.Close()
}
