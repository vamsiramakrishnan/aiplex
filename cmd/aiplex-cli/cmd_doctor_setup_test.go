package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDoctorSetupPrintsChecksWithFixes(t *testing.T) {
	body := `{"tenant_id":"t1","checks":[` +
		`{"code":"ROLE_BINDING_UNPINNED","severity":"error","subject":"bare","message":"role binding \"bare\" matches nobody","fix":"aiplex iam role-bindings apply -f binding.yaml"},` +
		`{"code":"MODEL_UNPRICED","severity":"warning","subject":"google/m","message":"model \"m\" has no saved model price","fix":"aiplex usage prices catalog import --all-for-access-point ide"}` +
		`],"errors":1,"warnings":1}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/setup/checks" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	healthEnv(t, server.URL, healthTestToken)
	defer func() { output = "table" }()

	run := func(args ...string) (string, error) {
		root := newTestRootCmd(t)
		var buf bytes.Buffer
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(args)
		err := root.Execute()
		return buf.String(), err
	}
	out, err := run("doctor", "--setup")
	var cerr *cliError
	if !errors.As(err, &cerr) || cerr.code != exitError {
		t.Fatalf("an error-severity check must fail the command: %v\n%s", err, out)
	}
	for _, want := range []string{"[FAIL] ROLE_BINDING_UNPINNED", "Fix: aiplex iam role-bindings apply -f binding.yaml", "[WARN] MODEL_UNPRICED", "1 error(s), 1 warning(s) found."} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	out, err = run("doctor", "--setup", "-o", "json")
	if err == nil {
		t.Fatal("json output must also fail on errors")
	}
	var report struct {
		Checks []struct{ Code, Fix string } `json:"checks"`
		Errors int                          `json:"errors"`
	}
	if jerr := json.Unmarshal([]byte(out[:strings.LastIndex(out, "}")+1]), &report); jerr != nil || report.Errors != 1 || len(report.Checks) != 2 || report.Checks[0].Fix == "" {
		t.Fatalf("json: %v %+v\n%s", jerr, report, out)
	}

	body = `{"tenant_id":"t1","checks":[{"code":"MODEL_UNPRICED","severity":"warning","message":"m","fix":"f"}],"errors":0,"warnings":1}`
	if out, err := run("doctor", "--setup"); err != nil || !strings.Contains(out, "1 warning(s), no errors.") {
		t.Fatalf("warnings only: %v\n%s", err, out)
	}
}
