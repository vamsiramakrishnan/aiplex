//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

// TestFleetReadHelperProcess is the child of the TwoLocalUsers test: it reads
// the fleet file as the account it was started as.
func TestFleetReadHelperProcess(t *testing.T) {
	if os.Getenv("AIPLEX_FLEET_HELPER") != "1" {
		t.Skip("child process of the TwoLocalUsers test")
	}
	if _, err := readFleetFile(); err != nil {
		os.Stdout.WriteString("ERR " + err.Error() + "\n")
		os.Exit(3)
	}
	os.Stdout.WriteString("OK\n")
	os.Exit(0)
}

// Needs root. The kernel decides: the assigned account reads the file the
// device report wrote, and a second account gets the distinct message.
func TestFleetReportFleetFileTwoLocalUsers(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root on Linux to run the reader as two other accounts")
	}
	root, err := os.MkdirTemp("", "aiplex-fleet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for d := root; ; d = filepath.Dir(d) {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o001 == 0 {
			t.Skipf("%s is not traversable by other accounts; set TMPDIR to a traversable directory", d)
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	exe := filepath.Join(root, "cli.test")
	src, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, src, 0o755); err != nil {
		t.Fatal(err)
	}
	enterprise := filepath.Join(root, "enterprise.json")
	t.Setenv("AIPLEX_ENTERPRISE_CONFIG", enterprise)
	exp := time.Now().Add(time.Hour)
	if err := writeFleetFile(fleetFilePath(), fleetDeviceFile{Version: fleetFileVersion, DeviceID: "dev-aaa", PresenceCode: testPresenceCode, ExpiresAt: &exp}, mdm.FileReader{User: "61001"}); err != nil {
		t.Skipf("the filesystem cannot limit the file to one user: %v", err)
	}
	as := func(uid uint32) (string, error) {
		cmd := exec.Command(exe, "-test.run=^TestFleetReadHelperProcess$")
		cmd.Env = []string{"AIPLEX_FLEET_HELPER=1", "AIPLEX_ENTERPRISE_CONFIG=" + enterprise, "HOME=" + root}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := as(61001); err != nil || !strings.HasPrefix(out, "OK") {
		t.Fatalf("assigned user: %v\n%s", err, out)
	}
	out, err := as(61002)
	if err == nil || !strings.Contains(out, "this account cannot read the device's fleet file") || strings.Contains(out, testPresenceCode) {
		t.Fatalf("second user: %v\n%s", err, out)
	}
}
