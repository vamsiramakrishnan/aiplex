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
		return refuse(exitAuth, "A device receipt must carry the verified credential of the agent identity binding the device was enrolled with, not a signed-in user, a workforce login or another kind of credential.",
			"See the device's agent and binding with: aiplex fleet devices get <device id>",
			"Run: aiplex fleet report files --bundle <enrollment.json> --presence-user <user> --token-file <device token>")
	case "FLEET_DEVICE_BINDING_MISMATCH":
		return refuse(exitAuth, "The credential is a verified agent identity binding, but not the one this device was enrolled with. Use the device's own binding credential.",
			"See the agent and binding the device is pinned to with: aiplex fleet devices get <device id>",
			"To pin a different binding, enroll it as a new device: aiplex fleet devices enroll --agent <agent> --binding <binding> --ring <ring> --os <os>",
			"Nothing was recorded.")
	case "FLEET_BINDING_NOT_FOUND":
		return refuse(exitUsage, "No agent identity binding with that agent and binding ID exists for this tenant. Nothing was enrolled.",
			"See an agent's bindings with: aiplex agents identity list <agent>",
			"Create one with: aiplex agents identity bind <agent> <binding> ...")
	case "FLEET_BINDING_DISABLED":
		return refuse(exitConflict, "The agent identity binding is disabled, so no device can be pinned to it. Nothing was enrolled.",
			"Enable the binding, or enroll a different one. See: aiplex agents identity list <agent>")
	case "FLEET_BINDING_UNSUITABLE":
		return refuse(exitConflict, "The binding does not name one workload principal (it needs an issuer and a subject), so a device principal cannot be derived from it. Nothing was enrolled.",
			"Bind a workload identity for the device: aiplex agents identity bind <agent> <binding> ...")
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
		return refuse(exitConflict, "No active fleet rollout covers this device's ring and operating system, so there is no access point to check the request against. A rollout that is still preparing covers nothing yet.",
			"See the device with: aiplex fleet devices get <device id>   Create a rollout with: aiplex fleet rollouts create <id> -f rollout.yaml",
			"A preparing rollout is finished by repeating its create.")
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
		return refuse(exitConflict, "This agent identity binding is already enrolled as a device (one binding is one device). See it with: aiplex fleet devices list",
			"To move it to another ring: aiplex fleet devices update <device id> --ring <ring>",
			"To enroll it again, delete the device first: aiplex fleet devices delete <device id>. The new enrollment starts with no evidence.")
	case "FLEET_ROLLOUT_IMMUTABLE":
		return refuse(exitConflict, "access_point, bundles, rings and content_policy cannot change after creation. Create a new rollout for a new bundle.",
			"Nothing was changed.")
	case "FLEET_ROLLOUT_OVERLAP":
		return refuse(exitConflict, "Complete or roll back the other rollout first.",
			"See the rollouts with: aiplex fleet rollouts list",
			"If this create had started, it was abandoned and its claims were released.")
	case "FLEET_ROLLOUT_EXISTS":
		state, _ := apiErr.Details["state"].(string)
		if state == "" {
			state = "unknown"
		}
		return refuse(exitConflict, "A rollout with this ID already exists with a different specification, or has moved on since the same create finished (it is "+state+"). A repeated create finishes a rollout only when the specification is the same and the rollout is still preparing.",
			"See it with: aiplex fleet rollouts get "+id,
			"To change it, use update. For a new bundle, create a new rollout with another ID.")
	case "FLEET_ROLLOUT_PREPARING":
		return refuse(exitConflict, "The rollout is still preparing: its ring claims are not all verified, so it cannot be updated. Nothing was changed.",
			"Repeat the same create to finish it: aiplex fleet rollouts create "+id+" -f rollout.yaml",
			"Or delete it: aiplex fleet rollouts delete "+id)
	case "FLEET_ROLLOUT_INTERRUPTED":
		return refuse(exitConflict, "The create could not finish activating the rollout, for example because a claim was lost while it was verified. The rollout stays preparing and holds the claims it took.",
			"Repeat the same create to resume it: aiplex fleet rollouts create "+id+" -f rollout.yaml",
			"Or delete it to release its claims: aiplex fleet rollouts delete "+id)
	case "FLEET_CONTENT_POLICY_UNKNOWN":
		reason, _ := apiErr.Details["reason"].(string)
		return refuse(exitConflict, fleetContentPolicyUnknownText(reason),
			"The rollout names a content-policy rule: hook (policy/hook), policy_revision, phase (request or response) and rule. See the policies with: aiplex hooks policies list",
			"Nothing new was created. If an earlier attempt left this rollout preparing, it still holds its ring claims: fix the rule and repeat the create, or delete it with: aiplex fleet rollouts delete "+id)
	case "FLEET_RING_RETIRED":
		ring, _ := apiErr.Details["ring"].(string)
		if ring == "" {
			ring = "<ring>"
		}
		return refuse(exitConflict, "Ring "+ring+" is retired, so it takes no new rollouts, enrollments or device moves. Devices and rollouts that already use it are unaffected. A create that found it retired after taking its claims was abandoned and released them.",
			"Use another ring, or bring this one back with: aiplex fleet rings reinstate "+ring,
			"If an earlier attempt left a rollout preparing on this ring, it still holds its claims: repeat its create once the ring is back, or delete it with: aiplex fleet rollouts delete <rollout id>")
	case "FLEET_RING_NOT_RETIRED":
		ring, _ := apiErr.Details["ring"].(string)
		if ring == "" {
			ring = id
		}
		return refuse(exitConflict, "A ring is retired before it is deleted, so that what still names it keeps resolving. Nothing was deleted.",
			"Run: aiplex fleet rings retire "+ring,
			"Then delete it: aiplex fleet rings delete "+ring+" --yes")
	case "FLEET_ROLLOUT_ACTIVE":
		return refuse(exitConflict, "Only a preparing, completed or rolled-back rollout can be deleted. Complete or roll back this one first: aiplex fleet rollouts rollback "+id+" --reason <why>",
			"Then delete it.")
	case "FLEET_RING_IN_USE":
		return refuse(exitConflict, "A device, or a rollout in any state (completed and rolled-back ones included), still lists this ring, or the lists could not be read in full. Nothing was deleted.",
			"See the rollouts with: aiplex fleet rollouts list   and the devices with: aiplex fleet devices list",
			"Delete the rollouts that list it and move or delete the devices in it, then delete the ring.")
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

// fleetContentPolicyUnknownText says what a content_policy rejection's
// details.reason means.
func fleetContentPolicyUnknownText(reason string) string {
	switch reason {
	case "policy_not_found":
		return "The rollout's content_policy names a hook policy that is not stored for this tenant."
	case "revision_mismatch":
		return "The policy_revision in the rollout's content_policy is not the hook policy's current revision. Read the current revision and name it."
	case "hook_not_found":
		return "The hook in the rollout's content_policy is not in the stored hook policy."
	case "phase_not_configured":
		return "The hook in the rollout's content_policy does not run on the named phase."
	}
	return "The rollout's content_policy does not match a stored hook policy, its current revision, a hook in it and a phase that hook runs on."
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
