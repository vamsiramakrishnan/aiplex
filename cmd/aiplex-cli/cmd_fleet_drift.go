package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
)

var driftAdvice = map[string]string{
	fleet.Hold:            "Check the rollout state, ring and report completeness before authorizing delivery.",
	fleet.Reconnect:       "Restore device check-in and collect fresh evidence.",
	fleet.RefreshFiles:    "Run fleet report files with the device credential and approved bundle.",
	fleet.ResolveConflict: "Review the conflicting paths with their owner. Preserve local changes.",
	fleet.ReviewFiles:     "Check the OS, approved digests and file permissions before retrying.",
	fleet.DeployBundle:    "Preview with mdm plan and the approved digest pins. Apply through MDM, then report files.",
	fleet.CheckSignIn:     "Check mdm verify-user in the developer shell, then run fleet report sign-in.",
	fleet.VerifyInference: "Report a new managed model request made after file convergence.",
	fleet.RehearsePolicy:  "Rehearse the configured hook and report its request ID.",
	fleet.CheckNetwork:    "Review egress controls and repeat the managed network probe.",
	fleet.Investigate:     "Check device evidence and server version before taking action.",
}

// Keep automation output free of developer, credential and exchange metadata.
type fleetDriftItem struct {
	DeviceID       string      `json:"device_id"`
	Ring           string      `json:"ring"`
	OS             string      `json:"os"`
	State          fleet.State `json:"state"`
	Reason         string      `json:"reason,omitempty"`
	NextAction     string      `json:"next_action"`
	ExpectedDigest string      `json:"expected_digest,omitempty"`
	BaselineDigest string      `json:"baseline_digest,omitempty"`
}

type fleetDriftPlan struct {
	RolloutID   string             `json:"rollout_id"`
	Revision    uint64             `json:"revision"`
	GeneratedAt time.Time          `json:"generated_at"`
	State       fleet.RolloutState `json:"state"`
	Truncated   bool               `json:"truncated"`
	Targeted    int                `json:"targeted"`
	Verified    int                `json:"verified"`
	Actions     map[string]int     `json:"actions"`
	Devices     []fleetDriftItem   `json:"devices"`
	OK          bool               `json:"ok"`
}

func fleetRolloutsDriftCmd() *cobra.Command {
	var ring, osName, action string
	var check bool
	cmd := &cobra.Command{
		Use:   "drift <id>",
		Short: "Group unverified rollout targets by their next safe action",
		Long: `Read one rollout snapshot. List one next step per unverified target, including
offline devices and missing evidence. Filter by ring or OS to scope the check.
--action filters only the displayed devices. Counts cover the entire scope.
Use -o wide or -o json for the approved bundle digests.

No device or rollout is changed. With --check, exit 5 unless the report
is complete and the scope contains at least one target, all verified.`,
		Example: "  aiplex fleet rollouts drift q1-policy --ring canary --check\n  aiplex fleet rollouts drift q1-policy --os linux --action deploy_bundle -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !fleet.ValidID(args[0]) || (ring != "" && !fleet.ValidID(ring)) || (osName != "" && !fleet.ValidOS(osName)) {
				return usageError("use valid rollout and ring IDs and an OS of macos, linux or windows")
			}
			if action != "" && driftAdvice[action] == "" {
				return usageError(fmt.Sprintf("unknown action, choose from %v", slices.Sorted(maps.Keys(driftAdvice))))
			}
			client := newClient()
			rep, err := client.FleetRolloutStatus(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("fleet rollout drift: %w", err)
			}
			if rep.RolloutID != args[0] || rep.Revision == 0 || rep.GeneratedAt.IsZero() || rep.Devices == nil || len(rep.Rings) == 0 {
				return fmt.Errorf("incomplete rollout status, cannot establish device scope")
			}
			p, err := planFleetDrift(rep, ring, osName, action)
			if err != nil {
				return err
			}
			if p.Actions[fleet.DeployBundle] > 0 && (action == "" || action == fleet.DeployBundle) {
				current, err := client.GetFleetRollout(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("confirm deployment pins: %w", err)
				}
				if !p.confirm(current, rep) {
					return newCLIError(exitConflict, "the rollout no longer confirms this deployment plan", "Refresh the rollout and check its revision, target rings and bundle digests.")
				}
			}
			if err := p.write(cmd.OutOrStdout()); err != nil {
				return err
			}
			if check && !p.OK {
				return newCLIError(exitConflict, "fleet drift check failed", "Require a complete report and at least one target, all verified.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&ring, "ring", "", "Limit the scope to this rollout ring")
	cmd.Flags().StringVar(&osName, "os", "", "Limit the scope to macos, linux or windows")
	cmd.Flags().StringVar(&action, "action", "", "Show only this action without narrowing the check")
	cmd.Flags().BoolVar(&check, "check", false, "Exit 5 for incomplete reports, empty scope or any unverified target")
	return cmd
}

// Validate the full snapshot before filtering. A clean ring cannot mask an
// omitted device, an inconsistent denominator or a duplicate elsewhere.
func validateFleetSnapshot(rep *fleet.RolloutReport) (map[string]fleet.RingReport, error) {
	if rep.Stage < 0 || rep.Stage >= len(rep.Rings) {
		return nil, fmt.Errorf("invalid rollout stage")
	}
	rings := map[string]fleet.RingReport{}
	for i, rr := range rep.Rings {
		if _, dup := rings[rr.Ring]; dup || !fleet.ValidID(rr.Ring) || rr.Targeted != (rep.State.Activated() && i <= rep.Stage) {
			return nil, fmt.Errorf("inconsistent rollout rings, refresh the status before planning")
		}
		rings[rr.Ring] = rr
	}
	seen := map[string]bool{}
	for _, d := range rep.Devices {
		rr, exists := rings[d.Ring]
		if !exists || rr.Targeted != d.Targeted || !fleet.ValidDeviceID(d.DeviceID) || seen[d.DeviceID] || !fleet.ValidOS(d.OS) {
			return nil, fmt.Errorf("inconsistent rollout devices, refresh the status before planning")
		}
		seen[d.DeviceID] = true
		rr.Counts.Devices--
		if d.State == fleet.StateVerified {
			rr.Counts.Verified--
		}
		rings[d.Ring] = rr
	}
	for _, rr := range rings {
		if rr.Counts.Devices != 0 || rr.Counts.Verified != 0 {
			return nil, fmt.Errorf("rollout counts differ from the device list, refresh the report")
		}
	}
	return rings, nil
}

func planFleetDrift(rep *fleet.RolloutReport, ring, osName, action string) (fleetDriftPlan, error) {
	p := fleetDriftPlan{RolloutID: rep.RolloutID, State: rep.State, Revision: rep.Revision, GeneratedAt: rep.GeneratedAt,
		Truncated: rep.Truncated, Actions: map[string]int{}, Devices: []fleetDriftItem{}}
	rings, err := validateFleetSnapshot(rep)
	if err != nil {
		return p, err
	}
	if _, ok := rings[ring]; ring != "" && !ok {
		return p, usageError("the selected ring is outside this rollout")
	}
	for _, d := range rep.Devices {
		if !d.Targeted || (ring != "" && ring != d.Ring) || (osName != "" && osName != d.OS) {
			continue
		}
		p.Targeted++
		if d.State == fleet.StateVerified {
			p.Verified++
			continue
		}
		next := d.NextAction
		if driftAdvice[next] == "" {
			next = fleet.Investigate // Servers before v0.8 do not supply advice.
		}
		rr := rings[d.Ring]
		if p.Truncated || rr.Gate == nil || rr.Gate.MinVerifiedDevices < 1 || (rep.State != fleet.StateActive && rep.State != fleet.StateRollingBack) {
			next = fleet.Hold
		}
		p.Actions[next]++
		if action != "" && next != action {
			continue
		}
		item := fleetDriftItem{DeviceID: d.DeviceID, Ring: d.Ring, OS: d.OS, State: d.State, Reason: d.Reason, NextAction: next}
		if next == fleet.DeployBundle {
			if !d.PendingDelivery(d.ExpectedDigest, d.BaselineDigest) {
				return p, fmt.Errorf("inconsistent deployment evidence, refresh the rollout before planning")
			}
			item.ExpectedDigest, item.BaselineDigest = d.ExpectedDigest, d.BaselineDigest
		}
		p.Devices = append(p.Devices, item)
	}
	p.OK = !p.Truncated && p.Targeted > 0 && p.Verified == p.Targeted
	return p, nil
}

// Compare with the current spec once per report, never once per device.
func (p fleetDriftPlan) confirm(rec *fleet.RolloutRecord, rep *fleet.RolloutReport) bool {
	r := rec.Spec
	if rec.ID != p.RolloutID || rec.Revision != p.Revision || r.ID != rec.ID || r.Validate() != nil ||
		r.AccessPoint != rep.AccessPoint || r.Status == nil || r.Status.State != p.State || r.Status.Stage != rep.Stage {
		return false
	}
	for _, d := range p.Devices {
		if d.NextAction == fleet.DeployBundle {
			target, prior, ok := r.DeliveryPins(d.Ring, d.OS)
			if !ok || d.ExpectedDigest != target || d.BaselineDigest != prior {
				return false
			}
		}
	}
	return true
}

func (p fleetDriftPlan) write(w io.Writer) error {
	switch output {
	case "json":
		return json.NewEncoder(w).Encode(p)
	case "yaml":
		return writeYAMLViaJSON(w, p)
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Rollout %s (%s, revision %d) · %s\n", p.RolloutID, p.State, p.Revision, p.GeneratedAt.UTC().Format(time.RFC3339))
	if p.Truncated {
		fmt.Fprintln(&buf, "Incomplete report. Counts cover visible devices only. Hold delivery.")
	}
	fmt.Fprintf(&buf, "%d of %d targets verified. Showing %d of %d unresolved.\n", p.Verified, p.Targeted, len(p.Devices), p.Targeted-p.Verified)
	for _, k := range slices.Sorted(maps.Keys(p.Actions)) {
		fmt.Fprintf(&buf, "  %d %s  %s\n", p.Actions[k], k, driftAdvice[k])
	}
	if len(p.Devices) > 0 {
		tab := newTable(idCol("DEVICE"), col("RING"), col("OS"), col("STATE"), keyCol("NEXT ACTION"), wideCol("REASON"), wideCol("EXPECTED DIGEST"), wideCol("BASELINE DIGEST"))
		for _, d := range p.Devices {
			tab.add(d.DeviceID, d.Ring, d.OS, string(d.State), d.NextAction, spDash(d.Reason), spDash(d.ExpectedDigest), spDash(d.BaselineDigest))
		}
		tab.render(&buf)
	}
	_, err := buf.WriteTo(w)
	return err
}
