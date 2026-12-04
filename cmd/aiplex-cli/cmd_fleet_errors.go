package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// explainFleet explains the refusals of docs/fleet-rollouts.md. It returns nil
// for any other code, which the general explanation then handles; the revision
// codes stay on that path.
//
// Every explanation ends its message with the API code in parentheses, the same
// code the Console shows, so the two surfaces name a refusal alike. The code is
// the refusal's own identifier; no presence code, token or details value is
// printed.
func explainFleet(cmd *cobra.Command, args []string, apiErr *aiplex.Error, what func(string) string) *cliError {
	ce := explainFleetRefusal(cmd, args, apiErr, what)
	if ce != nil {
		ce.msg += " (" + apiErr.Code + ")"
	}
	return ce
}

func explainFleetRefusal(cmd *cobra.Command, args []string, apiErr *aiplex.Error, what func(string) string) *cliError {
	if !strings.HasPrefix(apiErr.Code, "FLEET_") && apiErr.Code != "USAGE_LEDGER_UNAVAILABLE" {
		return nil
	}
	refuse := func(code int, hints ...string) *cliError {
		msg := apiErr.Message
		if msg == "" {
			msg = strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(apiErr.Code, "FLEET_"), "_", " "))
		}
		return &cliError{msg: what(msg), hints: hints, code: code, err: apiErr}
	}
	id := "<id>"
	if len(args) > 0 {
		id = args[0]
	}
	switch apiErr.Code {
	case "FLEET_DEVICE_NOT_ENROLLED":
		ce := fleetNotEnrolled(apiErr, "")
		ce.msg = what(ce.msg)
		return ce
	case "FLEET_DEVICE_CREDENTIAL_REQUIRED":
		return refuse(exitAuth, "File and network reports come from the device's own credential, not a signed-in user.",
			"Run: aiplex fleet report files --bundle <enrollment.json> --token-file <device token>")
	case "FLEET_DEVICE_MISMATCH":
		return refuse(exitAuth, "The receipt names a device other than the one this credential is enrolled as.",
			"Run the device report with this device's own token file.")
	case "FLEET_DEVELOPER_CREDENTIAL_REQUIRED":
		return refuse(exitAuth, "Sign-in and model-turn reports come from a signed-in developer, not a workload or a delegated agent.",
			"Sign in with: aiplex login, then run the report again.")
	case "FLEET_PRESENCE_REJECTED":
		return refuse(exitAuth, "Run the device report again, then retry: the presence code expires after seven days.",
			"On the device, an administrator's MDM runs: aiplex fleet report files --bundle <enrollment.json> --token-file <device token>")
	case "FLEET_SIGN_IN_REQUIRED":
		return refuse(exitConflict, "Run aiplex fleet report sign-in first.",
			"Then report the model turn again.")
	case "FLEET_DEVICE_NOT_IN_ROLLOUT":
		return refuse(exitConflict, "No fleet rollout covers this device's ring and operating system, so there is no access point to check the request against.",
			"See the device with: aiplex fleet devices get <device id>   Create a rollout with: aiplex fleet rollouts create <id> -f rollout.yaml")
	case "FLEET_RECEIPT_CONFLICT":
		return refuse(exitConflict, "A receipt ID was reused with a different body. Run the report again: each run makes a new receipt ID.")
	case "FLEET_RECEIPT_INVALID":
		hints := []string{}
		if f := apiErr.Field(); f != "" {
			hints = append(hints, "Field: "+f)
		}
		return refuse(exitUsage, append(hints, "Nothing was recorded.")...)
	case "FLEET_RECEIPT_CLOCK_SKEW":
		return refuse(exitUsage, "The device clock is more than five minutes ahead of the server. Correct the device's time, then run the report again.")
	case "FLEET_RECEIPT_TOO_OLD":
		return refuse(exitUsage, "The observation is more than 30 days old. Run the report again.")
	case "FLEET_EVIDENCE_BUSY":
		hint := "Concurrent receipts for this device kept colliding. Run the report again in a moment."
		if apiErr.RetryAfter > 0 {
			hint = fmt.Sprintf("Concurrent receipts for this device kept colliding. Retry after %s.", apiErr.RetryAfter.Round(1e9))
		}
		return refuse(exitError, hint, "Nothing was recorded.")
	case "USAGE_LEDGER_UNAVAILABLE":
		return refuse(exitError, "The usage ledger is not configured or not readable, so the request could not be checked. Nothing was recorded.",
			"Ask the operator to check the usage ledger, then run the report again.")
	case "FLEET_DEVICE_ALREADY_ENROLLED":
		return refuse(exitConflict, "This principal is already enrolled. See it with: aiplex fleet devices list",
			"To move it to another ring: aiplex fleet devices update <device id> --ring <ring>")
	case "FLEET_ROLLOUT_IMMUTABLE":
		return refuse(exitConflict, "access_point, bundles and rings cannot change after creation. Create a new rollout for a new bundle.",
			"Nothing was changed.")
	case "FLEET_ROLLOUT_OVERLAP":
		return refuse(exitConflict, "Complete or roll back the other rollout first.",
			"See the rollouts with: aiplex fleet rollouts list")
	case "FLEET_ROLLOUT_ACTIVE":
		return refuse(exitConflict, "Complete or roll back the rollout first: aiplex fleet rollouts rollback "+id+" --reason <why>",
			"Then delete it.")
	case "FLEET_RING_IN_USE":
		return refuse(exitConflict, "A rollout that is not completed or rolled back lists this ring. Complete or roll back that rollout first.",
			"See the rollouts with: aiplex fleet rollouts list")
	case "FLEET_TRANSITION_INVALID":
		return refuse(exitConflict, "That action does not apply to the rollout's current state. See its state with: aiplex fleet rollouts get "+id,
			"Completed and rolled-back rollouts accept no decisions.")
	case "FLEET_GATE_UNMET":
		return explainGateUnmet(apiErr, what)
	case "FLEET_ROLLBACK_UNAVAILABLE":
		return refuse(exitConflict, "Every bundle needs a previous_digest before a rollback. A rollout's bundles cannot change, so create a new rollout that names the previous digests.")
	case "FLEET_DECISION_INVALID":
		hints := []string{}
		if f := apiErr.Field(); f != "" {
			hints = append(hints, "Field: "+f)
		}
		return refuse(exitUsage, append(hints, "Give --reason a short explanation. Nothing was changed.")...)
	case "FLEET_UNAVAILABLE":
		return refuse(exitError, "The fleet resource store failed. The change may not have been made: check with get before running it again.")
	}
	return nil
}

func explainGateUnmet(apiErr *aiplex.Error, what func(string) string) *cliError {
	hints := []string{}
	var gate fleet.GateResult
	if raw, err := json.Marshal(apiErr.Details["gate"]); err == nil && apiErr.Details["gate"] != nil {
		_ = json.Unmarshal(raw, &gate)
	}
	for _, r := range gate.Rings {
		c := r.Counts
		state := "gate unknown"
		if r.GateMet != nil {
			state = "gate not met"
			if *r.GateMet {
				state = "gate met"
			}
		}
		line := fmt.Sprintf("Ring %s: %s; %d device(s): %d verified, %d pending, %d conflict, %d failed, %d stale, %d offline, %d unknown",
			r.Ring, state, c.Devices, c.Verified, c.Pending, c.Conflict, c.Failed, c.Stale, c.Offline, c.Unknown)
		if r.Gate != nil {
			line += "; needs " + fleetGateText(*r.Gate)
		}
		hints = append(hints, line)
	}
	hints = append(hints,
		"To proceed anyway, run the command again with --override-gate and a --reason that explains the override. The override and these counts are recorded with the decision.",
		"Nothing was changed.")
	msg := apiErr.Message
	if msg == "" {
		msg = "a ring's gate is not met"
	}
	return &cliError{msg: what(msg), hints: hints, code: exitConflict, err: apiErr}
}
