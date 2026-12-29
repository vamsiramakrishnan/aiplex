package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
)

// renderEnvoyCommand renders the Envoy bootstrap for the egress bridge from an
// envoylite request file. The Helm chart runs it as an init container, so the
// Envoy configuration in a cluster comes from the same renderer as
// `aiplex envoylite render` and from the same release image as the bridge.
const renderEnvoyCommand = "render-envoy"

// maxRenderRequestBytes bounds the request file; a real one is a few KiB.
const maxRenderRequestBytes = 1 << 20

func runRenderEnvoy(args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet("aiplex-egress-extproc "+renderEnvoyCommand, flag.ContinueOnError)
	fs.SetOutput(errOut)
	requestPath := fs.String("request", "", "envoylite request JSON with an egress_proxy section (required)")
	outPath := fs.String("out", "", "File to write the Envoy bootstrap to (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if *requestPath == "" || *outPath == "" {
		return errors.New("--request and --out are required")
	}
	raw, err := readBounded(*requestPath, maxRenderRequestBytes)
	if err != nil {
		return err
	}
	content, err := renderEgressEnvoy(raw)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(*outPath, []byte(content), 0o644)
}

// renderEgressEnvoy refuses anything but a standalone egress bridge request:
// this command exists to render the bridge, not an ingress edge.
func renderEgressEnvoy(raw []byte) (string, error) {
	var req envoylite.Request
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return "", fmt.Errorf("parse request: %w", err)
	}
	if dec.More() {
		return "", errors.New("parse request: trailing data after the JSON object")
	}
	if req.EgressProxy == nil {
		return "", errors.New("request has no egress_proxy section")
	}
	if req.Mode != "" && req.Mode != envoylite.ModeStandalone {
		return "", fmt.Errorf("mode %q is not supported here; use standalone", req.Mode)
	}
	req.Mode = envoylite.ModeStandalone
	bundle, err := envoylite.Render(req)
	if err != nil {
		return "", err
	}
	for _, a := range bundle.Artifacts {
		if a.Path == "envoy.yaml" {
			return a.Content, nil
		}
	}
	return "", errors.New("renderer returned no envoy.yaml")
}

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return raw, nil
}
