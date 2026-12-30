package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	clientsVerifySendTimeout = 30 * time.Second
	clientsVerifyWait        = 10 * time.Second
	clientsVerifyPoll        = 250 * time.Millisecond
)

func clientsVerifyCmd() *cobra.Command {
	var model, credentialEnv, credentialContext string
	command := &cobra.Command{
		Use:   "verify <id>",
		Short: "Send one model request with a client's token and verify it in the usage ledger",
		Long: "Sends one small, billable model request with the client's token to the registration's access point, then asks the API to check the usage ledger for it. " +
			"Name the client's token with --credential-env or --credential-context; the token_helper and credential_env of the registration are never run or read. " +
			"The operator credential (--token, AIPLEX_TOKEN or the context) is used for the API.\n\n" +
			"It proves one request with that token; not that the installed client or other processes use AIPlex.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := resolveTarget()
			api := clientForTarget(target)
			record, reg, err := clientsVerifyRegistration(cmd.Context(), api, args[0])
			if err != nil {
				return err
			}
			connect, err := api.ConnectAccessPoint(cmd.Context(), reg.DestinationRef, "generic")
			if err != nil {
				return fmt.Errorf("get connection details: %w", err)
			}
			token, err := clientVerifyCredential(credentialEnv, credentialContext, target.URL)
			if err != nil {
				return err
			}
			req, err := clientVerifyProbe(reg, connect, model)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			status, requestID, err := clientsVerifySend(cmd.Context(), req)
			if err != nil {
				return err
			}
			result, err := clientsVerifyResult(cmd.Context(), api, args[0], requestID, record.Revision)
			if err != nil {
				return fmt.Errorf("verify request %s (model request answered HTTP %d): %w", requestID, status, err)
			}
			return clientsVerifyReport(cmd, result, status)
		},
	}
	command.Flags().StringVar(&model, "model", "", "Model to request (default: the registration's model)")
	command.Flags().StringVar(&credentialEnv, "credential-env", "", "Environment variable holding the client's token")
	command.Flags().StringVar(&credentialContext, "credential-context", "", "CLI context whose stored token is the client's")
	return command
}

func clientsVerifyRegistration(ctx context.Context, api *aiplex.Client, id string) (aiplex.ClientRegistrationRecord, aiplex.ClientRegistration, error) {
	var reg aiplex.ClientRegistration
	record, err := api.GetClientRegistration(ctx, id)
	if err != nil {
		return record, reg, fmt.Errorf("get client registration: %w", err)
	}
	if err := json.Unmarshal(record.Spec, &reg); err != nil {
		return record, reg, fmt.Errorf("read client registration %s: %w", id, err)
	}
	if reg.DestinationRef == "" {
		return record, reg, fmt.Errorf("the registration names no access point, so it cannot be verified")
	}
	return record, reg, nil
}

// clientsVerifySend sends the model request exactly once, without following
// redirects, and returns the answer's status and AIPlex request id. A refusal
// from the model route is not an error here: the ledger records it.
func clientsVerifySend(parent context.Context, req *http.Request) (int, string, error) {
	ctx, cancel := context.WithTimeout(parent, clientsVerifySendTimeout)
	defer cancel()
	resp, err := aiplex.NewNoRedirectHTTPClient(clientsVerifySendTimeout).Do(req.WithContext(ctx))
	if err != nil {
		return 0, "", fmt.Errorf("send the model request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := aiplex.RefusedRedirect(req.URL, resp); err != nil {
		return 0, "", err
	}
	// The reply is not used; a failed drain only costs the connection.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	requestID := resp.Header.Get("X-Aiplex-Request-Id")
	if requestID == "" {
		return 0, "", newCLIError(exitError, fmt.Sprintf("no AIPlex request id; nothing was verified (model request answered HTTP %d)", resp.StatusCode))
	}
	return resp.StatusCode, requestID, nil
}

// Ledger writes complete asynchronously. Repeat only the verification; never
// replay the model request.
func clientsVerifyResult(parent context.Context, api *aiplex.Client, id, requestID string, revision uint64) (aiplex.ClientVerification, error) {
	ctx, cancel := context.WithTimeout(parent, clientsVerifyWait)
	defer cancel()
	tick := time.NewTicker(clientsVerifyPoll)
	defer tick.Stop()
	for {
		result, err := api.VerifyClientRegistration(ctx, id, requestID, revision)
		var apiErr *aiplex.Error
		if !errors.As(err, &apiErr) || apiErr.Code != "VERIFICATION_REQUEST_NOT_FOUND" {
			return result, err
		}
		select {
		case <-ctx.Done():
			return result, err
		case <-tick.C:
		}
	}
}

func clientsVerifyReport(cmd *cobra.Command, result aiplex.ClientVerification, modelStatus int) error {
	verified := result.Status == clientplex.VerificationVerified
	if !spStructured(cmd, result) {
		out := cmd.OutOrStdout()
		_, _ = fmt.Fprintf(out, "Status:                %s\n", result.Status)
		if result.Reason != "" {
			_, _ = fmt.Fprintf(out, "Reason:                %s\n", result.Reason)
		}
		_, _ = fmt.Fprintf(out, "Request id:            %s\n", result.RequestID)
		_, _ = fmt.Fprintf(out, "Registration revision: %d\n", result.RegistrationRevision)
		if verified {
			_, _ = fmt.Fprintln(out, "Proves one request with this client's token; not that the installed client or other processes use AIPlex.")
		}
	}
	if !verified {
		return newCLIError(exitConflict, "client verification failed: "+result.Reason, fmt.Sprintf("The model request answered HTTP %d.", modelStatus))
	}
	return nil
}
