package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func attestationsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "attestations",
		Aliases: []string{"attestation"},
		Short:   "Record, inspect, and verify workspace snapshot attestations",
		Long: `Record, inspect, and offline-verify signed workspace snapshot and sandbox
posture attestations correlated to AIPlex runs and requests.

Omitted file counts and boolean sandbox posture flags stay unknown (null / "-")
and are never coerced to 0 or false.`,
		Example: `  aiplex attestations list --run-id run-123
  aiplex attestations get att_0123456789abcdef01234567
  aiplex attestations create -f snapshot.json
  aiplex attestations verify snapshot.json --pubkey-pem runner.pub.pem`,
		Annotations: map[string]string{"kind": "workspace-attestation"},
	}
	cmd.AddCommand(
		attestationsListCmd(),
		attestationsGetCmd(),
		attestationsCreateCmd(),
		attestationsVerifyCmd(),
	)
	return cmd
}

func attestationsListCmd() *cobra.Command {
	var (
		runID, requestID, actorID, principalID string
		limit                                  int
	)
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List workspace snapshot attestations",
		Example: "  aiplex attestations list\n  aiplex attestations list --request-id req-123 -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("limit") && (limit < 1 || limit > 1000) {
				return usageError("--limit must be between 1 and 1000")
			}
			list, err := newClient().ListAttestations(cmd.Context(), &aiplex.AttestationListOptions{
				RunID:       strings.TrimSpace(runID),
				RequestID:   strings.TrimSpace(requestID),
				ActorID:     strings.TrimSpace(actorID),
				PrincipalID: strings.TrimSpace(principalID),
				Limit:       limit,
			})
			if err != nil {
				return fmt.Errorf("list attestations: %w", err)
			}
			if list == nil {
				list = []aiplex.WorkspaceAttestation{}
			}
			if spStructured(cmd, map[string]any{"attestations": list}) {
				return nil
			}
			renderAttestationsTable(cmd.OutOrStdout(), list)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&runID, "run-id", "", "Filter by run ID")
	fl.StringVar(&requestID, "request-id", "", "Filter by request ID")
	fl.StringVar(&actorID, "actor-id", "", "Filter by actor ID")
	fl.StringVar(&principalID, "principal", "", "Filter by principal ID")
	fl.IntVar(&limit, "limit", 0, "Maximum attestations to return (1 to 1000)")
	return cmd
}

func renderAttestationsTable(out io.Writer, list []aiplex.WorkspaceAttestation) {
	if len(list) == 0 {
		_, _ = fmt.Fprintln(out, "No workspace attestations match.")
		return
	}
	t := newTable(
		keyCol("ID"),
		col("SIGNATURE"),
		col("RUNTIME"),
		col("ISOLATION"),
		col("NETWORK"),
		idCol("RUN ID"),
		idCol("REQUEST ID"),
		wideCol("PRINCIPAL"),
		wideCol("DIFF DIGEST"),
		wideCol("CREATED"),
	)
	for _, a := range list {
		t.add(
			a.ID,
			orUnknown(a.SignatureStatus),
			orUnknown(a.Sandbox.Runtime),
			orUnknown(a.Sandbox.IsolationLevel),
			orUnknown(a.Sandbox.NetworkPolicy),
			spDash(a.RunID),
			spDash(a.RequestID),
			spDash(a.PrincipalID),
			spDash(a.Workspace.DiffDigest),
			runsTime(a.CreatedAt),
		)
	}
	t.render(out)
	_, _ = fmt.Fprintf(out, "\n%d attestation(s)\n", len(list))
}

func attestationsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Inspect one workspace snapshot attestation",
		Example: "  aiplex attestations get att_0123456789abcdef01234567",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			item, err := newClient().GetAttestation(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get attestation: %w", err)
			}
			if spStructured(cmd, item) {
				return nil
			}
			renderAttestationDetail(cmd.OutOrStdout(), item)
			return nil
		},
	}
}

type createAttestationFlagValues struct {
	filePath, id, runID, requestID, accessPoint, canonicalURI string
	beforeHash, afterHash, diffDigest, snapshotID, parentID   string
	changedFiles, addedFiles, modifiedFiles, deletedFiles     int
	runtime, isolationLevel, networkPolicy                    string
	seccompEnforced, readOnlyBase                             bool
	runnerKeyID, runnerPubPEMPath, runnerSignature            string
}

func attestationsCreateCmd() *cobra.Command {
	var v createAttestationFlagValues
	cmd := &cobra.Command{
		Use:     "create",
		Short:   "Submit a workspace snapshot and sandbox posture attestation",
		Example: "  aiplex attestations create -f snapshot.json\n  aiplex attestations create --run-id run-1 --before-tree-hash sha256:... --runtime bwrap",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := buildCreateAttestationRequest(cmd, v)
			if err != nil {
				return err
			}
			created, err := newClient().CreateAttestation(cmd.Context(), req)
			if err != nil {
				return fmt.Errorf("create attestation: %w", err)
			}
			if spStructured(cmd, created) {
				return nil
			}
			renderAttestationDetail(cmd.OutOrStdout(), created)
			return nil
		},
	}
	bindCreateAttestationFlags(cmd, &v)
	return cmd
}

func bindCreateAttestationFlags(cmd *cobra.Command, v *createAttestationFlagValues) {
	fl := cmd.Flags()
	fl.StringVarP(&v.filePath, "file", "f", "", "Read attestation JSON or YAML from file (or - for stdin)")
	fl.StringVar(&v.id, "id", "", "Optional attestation ID (att_...)")
	fl.StringVar(&v.runID, "run-id", "", "Run ID")
	fl.StringVar(&v.requestID, "request-id", "", "Request ID")
	fl.StringVar(&v.accessPoint, "access-point", "", "Access point ID")
	fl.StringVar(&v.canonicalURI, "canonical-uri", "", "Canonical capability URI")
	fl.StringVar(&v.beforeHash, "before-tree-hash", "", "Workspace tree digest before execution (sha256:...)")
	fl.StringVar(&v.afterHash, "after-tree-hash", "", "Workspace tree digest after execution (sha256:...)")
	fl.StringVar(&v.diffDigest, "diff-digest", "", "Patch/diff digest (sha256:...)")
	fl.StringVar(&v.snapshotID, "snapshot-id", "", "Workspace snapshot ID")
	fl.StringVar(&v.parentID, "parent-snapshot-id", "", "Parent workspace snapshot ID")
	fl.IntVar(&v.changedFiles, "changed-files", 0, "Changed file count")
	fl.IntVar(&v.addedFiles, "added-files", 0, "Added file count")
	fl.IntVar(&v.modifiedFiles, "modified-files", 0, "Modified file count")
	fl.IntVar(&v.deletedFiles, "deleted-files", 0, "Deleted file count")
	fl.StringVar(&v.runtime, "runtime", "", "Sandbox runtime: bwrap, container, microsandbox, direct, or unknown")
	fl.StringVar(&v.isolationLevel, "isolation-level", "", "Isolation level: kernel, container, microvm, none, or unknown")
	fl.StringVar(&v.networkPolicy, "network-policy", "", "Network policy: deny_all, allowlist, unrestricted, or unknown")
	fl.BoolVar(&v.seccompEnforced, "seccomp-enforced", false, "Whether seccomp enforcement is active")
	fl.BoolVar(&v.readOnlyBase, "read-only-base", false, "Whether the rootfs/base tree is mounted read-only")
	fl.StringVar(&v.runnerKeyID, "runner-key-id", "", "Runner Ed25519 signing key ID")
	fl.StringVar(&v.runnerPubPEMPath, "runner-pubkey-pem", "", "Path to runner Ed25519 PKIX PEM public key")
	fl.StringVar(&v.runnerSignature, "runner-signature", "", "Base64 Ed25519 runner signature")
}

func buildCreateAttestationRequest(cmd *cobra.Command, v createAttestationFlagValues) (aiplex.CreateAttestationRequest, error) {
	var req aiplex.CreateAttestationRequest
	if strings.TrimSpace(v.filePath) != "" {
		if err := readSpecFile(v.filePath, &req); err != nil {
			return req, usageError("read attestation file: " + err.Error())
		}
	}
	fl := cmd.Flags()
	applyAttestationIdentityFlags(fl, &req, v)
	applyAttestationWorkspaceFlags(fl, &req, v)
	applyAttestationSandboxAndSignerFlags(fl, &req, v)
	if fl.Changed("runner-pubkey-pem") {
		rawPEM, err := os.ReadFile(v.runnerPubPEMPath)
		if err != nil {
			return req, fmt.Errorf("read runner public key: %w", err)
		}
		req.RunnerPublicKeyPEM = string(rawPEM)
	}
	return req, nil
}

func applyAttestationIdentityFlags(fl *pflag.FlagSet, req *aiplex.CreateAttestationRequest, v createAttestationFlagValues) {
	if fl.Changed("id") {
		req.ID = v.id
	}
	if fl.Changed("run-id") {
		req.RunID = v.runID
	}
	if fl.Changed("request-id") {
		req.RequestID = v.requestID
	}
	if fl.Changed("access-point") {
		req.AccessPointID = v.accessPoint
	}
	if fl.Changed("canonical-uri") {
		req.CanonicalURI = v.canonicalURI
	}
}

func applyAttestationWorkspaceFlags(fl *pflag.FlagSet, req *aiplex.CreateAttestationRequest, v createAttestationFlagValues) {
	if fl.Changed("before-tree-hash") {
		req.Workspace.BeforeTreeHash = v.beforeHash
	}
	if fl.Changed("after-tree-hash") {
		req.Workspace.AfterTreeHash = v.afterHash
	}
	if fl.Changed("diff-digest") {
		req.Workspace.DiffDigest = v.diffDigest
	}
	if fl.Changed("snapshot-id") {
		req.Workspace.SnapshotID = v.snapshotID
	}
	if fl.Changed("parent-snapshot-id") {
		req.Workspace.ParentSnapshotID = v.parentID
	}
	if fl.Changed("changed-files") {
		val := v.changedFiles
		req.Workspace.ChangedFiles = &val
	}
	if fl.Changed("added-files") {
		val := v.addedFiles
		req.Workspace.AddedFiles = &val
	}
	if fl.Changed("modified-files") {
		val := v.modifiedFiles
		req.Workspace.ModifiedFiles = &val
	}
	if fl.Changed("deleted-files") {
		val := v.deletedFiles
		req.Workspace.DeletedFiles = &val
	}
}

func applyAttestationSandboxAndSignerFlags(fl *pflag.FlagSet, req *aiplex.CreateAttestationRequest, v createAttestationFlagValues) {
	if fl.Changed("runtime") {
		req.Sandbox.Runtime = v.runtime
	}
	if fl.Changed("isolation-level") {
		req.Sandbox.IsolationLevel = v.isolationLevel
	}
	if fl.Changed("network-policy") {
		req.Sandbox.NetworkPolicy = v.networkPolicy
	}
	if fl.Changed("seccomp-enforced") {
		val := v.seccompEnforced
		req.Sandbox.SeccompEnforced = &val
	}
	if fl.Changed("read-only-base") {
		val := v.readOnlyBase
		req.Sandbox.ReadOnlyBase = &val
	}
	if fl.Changed("runner-key-id") {
		req.RunnerKeyID = v.runnerKeyID
	}
	if fl.Changed("runner-signature") {
		req.RunnerSignature = v.runnerSignature
	}
}

func attestationsVerifyCmd() *cobra.Command {
	var pubPEMFile, pubBase64 string
	cmd := &cobra.Command{
		Use:   "verify [file]",
		Short: "Offline-verify a workspace attestation Ed25519 runner signature",
		Long: `Verify the canonical attestation hash and Ed25519 runner signature of a saved
WorkspaceAttestation JSON/YAML document without contacting an API server.

Reads from stdin when no file or "-" is passed.`,
		Example: "  aiplex attestations verify attestation.json --pubkey-pem runner.pub.pem",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pinnedPub, err := parsePinnedEd25519KeyFlags(pubPEMFile, pubBase64)
			if err != nil {
				return usageError(err.Error())
			}
			src := "-"
			if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
				src = strings.TrimSpace(args[0])
			}
			var raw []byte
			if src == "-" {
				raw, err = io.ReadAll(cmd.InOrStdin())
			} else {
				raw, err = os.ReadFile(src)
			}
			if err != nil {
				return fmt.Errorf("read attestation: %w", err)
			}
			var att attestation.WorkspaceAttestation
			if err := json.Unmarshal(raw, &att); err != nil {
				return usageError("parse attestation JSON: " + err.Error())
			}
			valid, err := attestation.VerifyRunnerSignature(att, pinnedPub)
			result := map[string]any{
				"id":         att.ID,
				"valid":      valid && err == nil,
				"key_pinned": len(pinnedPub) > 0,
				"key_id":     att.RunnerKeyID,
				"hash":       att.AttestationHash,
			}
			if err != nil {
				result["error"] = err.Error()
			}
			if spStructured(cmd, result) {
				if !valid || err != nil {
					return newCLIError(exitError, fmt.Sprintf("attestation verification failed: %v", err))
				}
				return nil
			}
			out := cmd.OutOrStdout()
			if valid && err == nil {
				_, _ = fmt.Fprintf(out, "Verified attestation %s (key_id=%s key_pinned=%t)\n", spDash(att.ID), spDash(att.RunnerKeyID), len(pinnedPub) > 0)
				return nil
			}
			msg := "signature missing or unverified"
			if err != nil {
				msg = err.Error()
			}
			return newCLIError(exitError, fmt.Sprintf("attestation verification failed: %s", msg))
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&pubPEMFile, "pubkey-pem", "", "Path to pinned Ed25519 PKIX PEM public key")
	fl.StringVar(&pubBase64, "pubkey-base64", "", "Pinned base64-encoded 32-byte Ed25519 public key")
	return cmd
}

func renderAttestationDetail(out io.Writer, a *aiplex.WorkspaceAttestation) {
	if a == nil {
		return
	}
	_, _ = fmt.Fprintf(out, "ID:               %s\n", a.ID)
	_, _ = fmt.Fprintf(out, "Signature:        %s\n", orUnknown(a.SignatureStatus))
	_, _ = fmt.Fprintf(out, "Attestation Hash: %s\n", spDash(a.AttestationHash))
	_, _ = fmt.Fprintf(out, "Run / Request:    %s / %s\n", spDash(a.RunID), spDash(a.RequestID))
	_, _ = fmt.Fprintf(out, "Canonical URI:    %s\n", spDash(a.CanonicalURI))
	_, _ = fmt.Fprintf(out, "Principal/Actor:  %s / %s\n", spDash(a.PrincipalID), spDash(a.ActorID))
	_, _ = fmt.Fprintf(out, "Before / After:   %s -> %s\n", spDash(a.Workspace.BeforeTreeHash), spDash(a.Workspace.AfterTreeHash))
	_, _ = fmt.Fprintf(out, "Diff Digest:      %s\n", spDash(a.Workspace.DiffDigest))
	_, _ = fmt.Fprintf(out, "File Counts:      changed=%s added=%s modified=%s deleted=%s\n",
		formatOptInt(a.Workspace.ChangedFiles), formatOptInt(a.Workspace.AddedFiles), formatOptInt(a.Workspace.ModifiedFiles), formatOptInt(a.Workspace.DeletedFiles))
	_, _ = fmt.Fprintf(out, "Sandbox:          runtime=%s isolation=%s network=%s seccomp=%s read_only_base=%s\n",
		orUnknown(a.Sandbox.Runtime), orUnknown(a.Sandbox.IsolationLevel), orUnknown(a.Sandbox.NetworkPolicy),
		formatOptBool(a.Sandbox.SeccompEnforced), formatOptBool(a.Sandbox.ReadOnlyBase))
	if a.RunnerKeyID != "" {
		_, _ = fmt.Fprintf(out, "Runner Key ID:    %s\n", a.RunnerKeyID)
	}
}

func formatOptInt(v *int) string {
	if v == nil {
		return spUnknown
	}
	return fmt.Sprintf("%d", *v)
}

func formatOptBool(v *bool) string {
	if v == nil {
		return spUnknown
	}
	return fmt.Sprintf("%t", *v)
}

func parsePinnedEd25519KeyFlags(pemFile, b64 string) (ed25519.PublicKey, error) {
	pemFile = strings.TrimSpace(pemFile)
	b64 = strings.TrimSpace(b64)
	if pemFile != "" && b64 != "" {
		return nil, errors.New("pass at most one of --pubkey-pem or --pubkey-base64")
	}
	if pemFile != "" {
		raw, err := os.ReadFile(pemFile)
		if err != nil {
			return nil, fmt.Errorf("read --pubkey-pem: %w", err)
		}
		pub, err := receipts.ParseEd25519PublicKeyPEM(string(raw))
		if err != nil {
			return nil, fmt.Errorf("parse --pubkey-pem: %w", err)
		}
		return pub, nil
	}
	if b64 != "" {
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, fmt.Errorf("decode --pubkey-base64: %w", err)
		}
		if len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("--pubkey-base64 must decode to %d bytes, got %d", ed25519.PublicKeySize, len(raw))
		}
		return ed25519.PublicKey(raw), nil
	}
	return nil, nil
}
