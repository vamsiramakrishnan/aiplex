package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/fleet"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func fleetCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "fleet",
		Short: "Fleet rollouts: stage an enrollment bundle across developer devices and see the evidence",
		Long: `A fleet rollout moves one approved enrollment bundle per operating system
through an ordered list of rings, and records the evidence each enrolled device
returns. Your MDM product delivers the files; AIPlex records which devices
received the bundle, which developers signed in, which harness made a managed
model turn and which devices need attention. It does not run commands on
devices or change network policy.

  aiplex fleet rings create canary -f ring.yaml
  aiplex fleet rollouts create q1-policy -f rollout.yaml
  aiplex fleet devices enroll --agent fleet-devices --binding laptop-17 --ring canary --os macos
  aiplex fleet rollouts status q1-policy
  aiplex fleet rollouts promote q1-policy --reason "canary met its gate"

Devices and developers send device receipts with aiplex fleet report. See
docs/fleet-rollouts.md.`,
		Example:     "  aiplex fleet rollouts list\n  aiplex fleet rollouts status q1-policy",
		Annotations: map[string]string{"kind": "fleet"},
	}
	cmd.AddCommand(fleetRingsCmd(), fleetRolloutsCmd(), fleetDevicesCmd(), fleetReportCmd())
	registerLister("fleet rings", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		list, err := c.ListFleetRings(ctx)
		return idsOf(list, err, func(r aiplex.FleetRingRecord) string { return r.ID })
	})
	registerLister("fleet rollouts", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		list, err := c.ListFleetRollouts(ctx)
		return idsOf(list, err, func(r aiplex.FleetRolloutRecord) string { return r.ID })
	})
	registerLister("fleet devices", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		list, err := c.ListFleetDevices(ctx)
		return idsOf(list, err, func(r aiplex.FleetDeviceRecord) string { return r.ID })
	})
	return cmd
}

// ---- shared pieces ---------------------------------------------------------

func fleetRev(r uint64) string { return strconv.FormatUint(r, 10) }

// fleetOps describes one revisioned fleet resource for the shared create,
// update and delete commands.
type fleetOps[S any, R any] struct {
	noun        string // "ring"
	cmdPath     string // "aiplex fleet rings"
	specID      func(S) string
	fromRecord  func(*S) // adjusts a specification that came from a record file
	get         func(context.Context, *aiplex.Client, string) (*R, error)
	put         func(context.Context, *aiplex.Client, S, uint64) (*R, error)
	del         func(context.Context, *aiplex.Client, string, uint64) error
	recordID    func(*R) string
	recordRev   func(*R) uint64
	createEx    string
	updateEx    string
	deleteEx    string
	deleteQuery string
	// resumable reports a stored record that a repeated create finishes
	// instead of refusing (a rollout that is still preparing).
	resumable func(*R) bool
	// resumeNote is printed before a resumed create is sent.
	resumeNote string
	// createLong is the create command's long help, when it has one.
	createLong string
}

// decode reads a resource file: a bare specification or the record that
// "get -o yaml" prints. It returns the record's revision when it has one.
func (o fleetOps[S, R]) decode(raw []byte, id string) (S, *uint64, error) {
	var spec S
	file, err := spSplitRecord(raw)
	if err == nil {
		err = spStrictDecode(file.spec, &spec)
	}
	if err != nil {
		return spec, nil, fmt.Errorf("invalid fleet %s: %w", o.noun, err)
	}
	if file.record {
		if file.id != o.specID(spec) {
			return spec, nil, usageError(fmt.Sprintf("the record's id %q differs from its specification's id %q", file.id, o.specID(spec)))
		}
		if o.fromRecord != nil {
			o.fromRecord(&spec)
		}
	}
	if o.specID(spec) != id {
		return spec, nil, usageError(fmt.Sprintf("the file's id %q differs from %q", o.specID(spec), id))
	}
	return spec, file.revision, nil
}

func (o fleetOps[S, R]) createCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:     "create <id>",
		Short:   "Create a fleet " + o.noun + " from a file",
		Long:    o.createLong,
		Example: o.createEx,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			raw, err := spReadSpec(file, cmd.InOrStdin())
			if err != nil {
				return err
			}
			spec, fileRevision, err := o.decode(raw, id)
			if err != nil {
				return err
			}
			if fileRevision != nil && *fileRevision > 0 {
				return usageError(fmt.Sprintf("the file is the record of fleet %s %q at revision %d, and create only creates", o.noun, id, *fileRevision),
					"To replace that revision, run: "+o.cmdPath+" update "+id+" -f <file>",
					"To create it new (for example in another deployment), remove the revision from the file")
			}
			c := newClient()
			existing, err := o.get(cmd.Context(), c, id)
			resuming := false
			switch {
			case err == nil && o.resumable != nil && o.resumable(existing):
				resuming = true
				fmt.Fprintln(cmd.ErrOrStderr(), o.resumeNote)
			case err == nil:
				return newCLIError(exitConflict, fmt.Sprintf("fleet %s %q already exists (revision %d)", o.noun, id, o.recordRev(existing)),
					"Change it with: "+o.cmdPath+" update "+id+" -f <file>")
			case spIsNotFound(err):
			default:
				return fmt.Errorf("read fleet %s: %w", o.noun, err)
			}
			saved, err := o.put(cmd.Context(), c, spec, 0)
			if err != nil {
				return fmt.Errorf("save fleet %s: %w", o.noun, err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			if resuming {
				fmt.Fprintf(cmd.OutOrStdout(), "Finished fleet %s %s (revision %d)\n", o.noun, o.recordID(saved), o.recordRev(saved))
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created fleet %s %s (revision %d)\n", o.noun, o.recordID(saved), o.recordRev(saved))
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "JSON or YAML specification, or - for stdin")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func (o fleetOps[S, R]) updateCmd(long string) *cobra.Command {
	var file string
	var expected uint64
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Replace a fleet " + o.noun + " from a file",
		Long: long + `

The file replaces the whole specification. It may be a bare specification or the
record printed by '` + o.cmdPath + ` get -o yaml'. A record's revision is pinned: the
write is refused (exit 5) if the ` + o.noun + ` has changed since the record was read.
--expected-revision pins a revision explicitly. A bare specification is written
at the revision read just before the write.`,
		Example: o.updateEx,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			raw, err := spReadSpec(file, cmd.InOrStdin())
			if err != nil {
				return err
			}
			spec, fileRevision, err := o.decode(raw, id)
			if err != nil {
				return err
			}
			rev, err := spPinRevision(cmd, expected, fileRevision)
			if err != nil {
				return err
			}
			if rev.pinned && rev.value == 0 {
				return usageError("update changes an existing fleet "+o.noun+", so its expected revision must be positive",
					"To create one, run: "+o.cmdPath+" create "+id+" -f <file>")
			}
			c := newClient()
			if !rev.pinned {
				cur, err := o.get(cmd.Context(), c, id)
				if err != nil {
					return fmt.Errorf("read fleet %s: %w", o.noun, err)
				}
				rev.read(o.recordRev(cur))
			}
			saved, err := o.put(cmd.Context(), c, spec, rev.value)
			if err != nil {
				return fmt.Errorf("save fleet %s: %w", o.noun, err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Updated fleet %s %s (revision %d)\n", o.noun, o.recordID(saved), o.recordRev(saved))
			rev.print(cmd.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "JSON or YAML specification or record, or - for stdin")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Revision the "+o.noun+" must be at (pinned, not read for you). Default: the revision of a record file, else the current one")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func (o fleetOps[S, R]) deleteCmd(long string) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete a fleet " + o.noun,
		Long:    long,
		Example: o.deleteEx,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			cur, err := o.get(cmd.Context(), c, args[0])
			if err != nil {
				return fmt.Errorf("read fleet %s: %w", o.noun, err)
			}
			if err := confirm(cmd, yes, o.deleteQuery+" "+args[0]+"?"); err != nil {
				return err
			}
			if err = o.del(cmd.Context(), c, args[0], o.recordRev(cur)); err != nil {
				return spExplain("delete fleet "+o.noun, err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted fleet %s %s\n", o.noun, args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	return cmd
}

// ---- rings ----------------------------------------------------------------

var fleetRingOps = fleetOps[fleet.Ring, aiplex.FleetRingRecord]{
	noun:    "ring",
	cmdPath: "aiplex fleet rings",
	specID:  func(r fleet.Ring) string { return r.ID },
	get: func(ctx context.Context, c *aiplex.Client, id string) (*aiplex.FleetRingRecord, error) {
		return c.GetFleetRing(ctx, id)
	},
	put: func(ctx context.Context, c *aiplex.Client, s fleet.Ring, rev uint64) (*aiplex.FleetRingRecord, error) {
		return c.PutFleetRing(ctx, s, rev)
	},
	del: func(ctx context.Context, c *aiplex.Client, id string, rev uint64) error {
		return c.DeleteFleetRing(ctx, id, rev)
	},
	recordID:    func(r *aiplex.FleetRingRecord) string { return r.ID },
	recordRev:   func(r *aiplex.FleetRingRecord) uint64 { return r.Revision },
	createEx:    "  aiplex fleet rings create canary -f ring.yaml",
	updateEx:    "  aiplex fleet rings update canary -f ring.yaml\n  aiplex fleet rings get canary -o yaml > ring.yaml   # edit, then:\n  aiplex fleet rings update canary -f ring.yaml",
	deleteEx:    "  aiplex fleet rings delete canary --yes",
	deleteQuery: "Delete fleet ring",
}

func fleetRingsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rings",
		Short: "Rings: cohorts of enrolled devices and the gate a rollout must meet",
		Long: `A ring is a named cohort of enrolled devices with a gate. A fleet rollout moves
past a ring only when the ring's gate is met: a share of its devices verified,
a least number of verified devices, and at most so many failed or in conflict.

  aiplex fleet rings create canary -f ring.yaml

where ring.yaml is:

  id: canary
  display_name: Canary laptops
  gate: {min_verified_percent: 100, min_verified_devices: 1, max_failed_devices: 0}

A ring is removed in two steps. 'retire' refuses new references to it (rollout
creates, device enrollments and device moves) while existing devices and rollouts
keep resolving it. 'delete' then removes a retired ring that no device and no
rollout, in any state, still lists.

  aiplex fleet rings retire canary
  aiplex fleet rings delete canary --yes`,
		Example: "  aiplex fleet rings list\n  aiplex fleet rings get canary",
	}
	cmd.AddCommand(fleetRingsListCmd(), fleetRingsGetCmd(),
		fleetRingOps.createCmd(),
		fleetRingOps.updateCmd("Replaces a ring's gate, names and retired flag. A specification file without retired reinstates a retired ring, so start from 'get -o yaml'."),
		fleetRingRetireCmd(true), fleetRingRetireCmd(false),
		fleetRingOps.deleteCmd("Deletes a ring that is retired and that no device and no rollout lists, in any state (completed and rolled-back rollouts included). Retire the ring first, then delete or move the devices and rollouts that still list it. Enrolled devices keep their ring name until you change them."))
	return cmd
}

// fleetRingRetireCmd retires or reinstates a ring: it reads the ring, sets
// retired and writes it back at the revision read, or at --expected-revision.
func fleetRingRetireCmd(retire bool) *cobra.Command {
	var expected uint64
	verb, past, short, long := "reinstate", "reinstated", "Allow new references to a retired ring again", `Clears the ring's retired flag, so rollout creates, device enrollments and device moves may name it again.`
	if retire {
		verb, past, short = "retire", "retired", "Refuse new references to a ring so it can be deleted"
		long = `Marks the ring retired. A retired ring is refused by rollout create, device
enroll and device move (FLEET_RING_RETIRED). Devices and rollouts that already
list it keep resolving it and its gate still applies. This is the step before
'aiplex fleet rings delete', which also needs every device and rollout that lists
the ring to be gone. 'aiplex fleet rings reinstate' undoes it.`
	}
	cmd := &cobra.Command{
		Use:   verb + " <id>",
		Short: short,
		Long: long + `

The write is made at the ring's current revision, read just before it, or at
--expected-revision; a ring that changed since is refused (exit 5).`,
		Example: "  aiplex fleet rings " + verb + " canary",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			rev, err := spPinRevision(cmd, expected, nil)
			if err != nil {
				return err
			}
			if rev.pinned && rev.value == 0 {
				return usageError(verb + " changes an existing fleet ring, so its expected revision must be positive")
			}
			c := newClient()
			cur, err := c.GetFleetRing(cmd.Context(), id)
			if err != nil {
				return fmt.Errorf("read fleet ring: %w", err)
			}
			if cur.Spec.Retired == retire {
				fmt.Fprintf(cmd.OutOrStdout(), "Fleet ring %s is already %s (revision %d); nothing was changed\n", id, past, cur.Revision)
				return nil
			}
			if !rev.pinned {
				rev.read(cur.Revision)
			}
			spec := cur.Spec
			spec.Retired = retire
			saved, err := c.PutFleetRing(cmd.Context(), spec, rev.value)
			if err != nil {
				return fmt.Errorf("%s fleet ring: %w", verb, err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Fleet ring %s %s (revision %d)\n", saved.ID, past, saved.Revision)
			rev.print(cmd.OutOrStdout())
			if retire {
				fmt.Fprintf(cmd.OutOrStdout(), "Next: aiplex fleet rings delete %s, once no device or rollout lists it\n", saved.ID)
			}
			return nil
		},
	}
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Revision the ring must be at (pinned, not read for you). Default: the current revision, read just before the write")
	return cmd
}

// fleetRingState says whether a ring accepts new references.
func fleetRingState(r fleet.Ring) string {
	if r.Retired {
		return "retired"
	}
	return "active"
}

func fleetGateText(g fleet.Gate) string {
	return fmt.Sprintf("%d%% verified, at least %d device(s), at most %d failed", g.MinVerifiedPercent, g.MinVerifiedDevices, g.MaxFailedDevices)
}

func fleetRingsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List rings",
		Example: "  aiplex fleet rings list\n  aiplex fleet rings list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			list, err := newClient().ListFleetRings(cmd.Context())
			if err != nil {
				return fmt.Errorf("list fleet rings: %w", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No fleet rings. Create one with: aiplex fleet rings create <id> -f ring.yaml")
				return nil
			}
			t := newTable(keyCol("ID"), col("NAME"), col("STATE"), col("GATE"), col("REV"))
			for _, r := range list {
				t.add(r.ID, spDash(r.Spec.DisplayName), fleetRingState(r.Spec), fleetGateText(r.Spec.Gate), fleetRev(r.Revision))
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
}

func fleetRingsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one ring",
		Example: "  aiplex fleet rings get canary\n  aiplex fleet rings get canary -o yaml > ring.yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := newClient().GetFleetRing(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get fleet ring: %w", err)
			}
			if spStructured(cmd, r) {
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Fleet ring %s (revision %d)\n", r.ID, r.Revision)
			if r.Spec.DisplayName != "" {
				fmt.Fprintf(out, "  Name:        %s\n", r.Spec.DisplayName)
			}
			if r.Spec.Description != "" {
				fmt.Fprintf(out, "  Description: %s\n", r.Spec.Description)
			}
			fmt.Fprintf(out, "  Gate:        %s\n", fleetGateText(r.Spec.Gate))
			if r.Spec.Retired {
				fmt.Fprintln(out, "  State:       retired: new rollouts, enrollments and device moves are refused; existing references still resolve")
				fmt.Fprintf(out, "Next: aiplex fleet rings delete %s, once no device or rollout lists it, or aiplex fleet rings reinstate %s\n", r.ID, r.ID)
			} else {
				fmt.Fprintln(out, "  State:       active")
			}
			return nil
		},
	}
}

// ---- rollouts --------------------------------------------------------------

var fleetRolloutOps = fleetOps[fleet.Rollout, aiplex.FleetRolloutRecord]{
	noun:    "rollout",
	cmdPath: "aiplex fleet rollouts",
	specID:  func(r fleet.Rollout) string { return r.ID },
	// A record from "get -o yaml" carries the server-owned status. Only
	// decisions write it, so it is not part of what an update sends.
	fromRecord: func(r *fleet.Rollout) { r.Status = nil },
	get: func(ctx context.Context, c *aiplex.Client, id string) (*aiplex.FleetRolloutRecord, error) {
		return c.GetFleetRollout(ctx, id)
	},
	put: func(ctx context.Context, c *aiplex.Client, s fleet.Rollout, rev uint64) (*aiplex.FleetRolloutRecord, error) {
		return c.PutFleetRollout(ctx, s, rev)
	},
	del: func(ctx context.Context, c *aiplex.Client, id string, rev uint64) error {
		return c.DeleteFleetRollout(ctx, id, rev)
	},
	recordID:    func(r *aiplex.FleetRolloutRecord) string { return r.ID },
	recordRev:   func(r *aiplex.FleetRolloutRecord) uint64 { return r.Revision },
	createEx:    "  aiplex fleet rollouts create q1-policy -f rollout.yaml",
	updateEx:    "  aiplex fleet rollouts update q1-policy -f rollout.yaml\n  aiplex fleet rollouts get q1-policy -o yaml > rollout.yaml   # edit, then:\n  aiplex fleet rollouts update q1-policy -f rollout.yaml",
	deleteEx:    "  aiplex fleet rollouts delete q1-policy --yes",
	deleteQuery: "Delete fleet rollout",
	resumable: func(r *aiplex.FleetRolloutRecord) bool {
		return r.Spec.Status != nil && r.Spec.Status.State == fleet.StatePreparing
	},
	createLong: `Creates the rollout from a specification file. The create records the rollout as
preparing, takes one claim per ring and operating system, verifies them and then
activates the rollout in one revision-checked write. If it is interrupted, run
the same create again: it finishes the same rollout. A different specification
for the same ID is refused (FLEET_ROLLOUT_EXISTS).

The specification may name the rule a content-policy rehearsal must show:

  content_policy: {hook: policy/hook, policy_revision: 3, phase: request, rule: sdp_match}

hook is the usage-ledger hook ID, policy_revision the hook policy's current
revision, phase request or response. AIPlex checks them against the tenant's hook
policies (FLEET_CONTENT_POLICY_UNKNOWN). For Model Armor sensitive-data
protection the positive rule is sdp_match. Without content_policy the rehearsal is
generic and shows only that a managed hook denied the exchange. content_policy
cannot change after create.`,
	resumeNote: "The rollout is still preparing from an earlier attempt. If this file has the same specification, this create resumes it: it takes any claims it is missing and then activates the rollout.",
}

const (
	fleetHookDeniedText = "a managed hook denied the exchange"
	fleetPreparingText  = "preparing: the rollout's ring claims are not all verified yet. No device targets it and no gate is evaluated."
)

// fleetContentPolicyText says what the rollout's content-policy rehearsal
// must show.
func fleetContentPolicyText(cp *fleet.ContentPolicyRule) string {
	if cp == nil {
		return "generic rehearsal: " + fleetHookDeniedText
	}
	return fmt.Sprintf("named content-policy rule: %s from hook %s, policy revision %d, %s phase", cp.Rule, cp.Hook, cp.PolicyRevision, cp.Phase)
}

// fleetPreparingNext says how to leave the preparing state.
func fleetPreparingNext(id string) string {
	return "Repeat the same create to finish it: aiplex fleet rollouts create " + id + " -f rollout.yaml   Or delete it: aiplex fleet rollouts delete " + id
}

func fleetRolloutsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rollouts",
		Short: "Rollouts: move an approved bundle through rings and decide when to go on",
		Long: `A fleet rollout names one approved enrollment bundle digest per operating system
(the digest 'aiplex mdm plan' prints), the rings it moves through in order, the
access point whose managed model turns count as evidence, and the evidence a
device needs before it counts as verified.

  aiplex fleet rollouts create q1-policy -f rollout.yaml
  aiplex fleet rollouts status q1-policy
  aiplex fleet rollouts promote q1-policy --reason "canary met its gate"

Each decision (promote, pause, resume, rollback, complete) needs a reason and is
recorded with the revision it was made against. A decision that would move past
a ring whose gate is not met is refused unless you add --override-gate; the
override is recorded. access_point, bundles, rings and content_policy cannot
change after creation: create a new rollout for a new bundle.

A create first records the rollout as preparing, takes one claim per ring and
operating system, then activates it in one revision-checked write. While it is
preparing no device targets it and no gate is evaluated. If a create is
interrupted, repeating the same create finishes it; a different specification
for the same ID is refused (FLEET_ROLLOUT_EXISTS), and so is any change to a
preparing rollout. Delete a preparing rollout to give up on it.

A rollout names the evidence its content-policy rehearsal must show. Without
content_policy the rehearsal is generic: it shows that a managed hook denied the
exchange, not which hook or why. To name the rule, add to the specification:

  content_policy: {hook: policy/hook, policy_revision: 3, phase: request, rule: sdp_match}

AIPlex checks the hook, revision and phase against the tenant's hook policies at
create. For Model Armor sensitive-data protection the positive rule is sdp_match.`,
		Example: "  aiplex fleet rollouts list\n  aiplex fleet rollouts status q1-policy",
	}
	cmd.AddCommand(fleetRolloutsListCmd(), fleetRolloutsGetCmd(),
		fleetRolloutOps.createCmd(),
		fleetRolloutOps.updateCmd("Changes a rollout's name, required evidence or freshness. A file that carries status is sent as it is and the server refuses it; a record printed by get has its status removed."),
		fleetRolloutOps.deleteCmd("Deletes a rollout that is preparing, completed or rolled back. An active, paused or rolling-back rollout cannot be deleted. Deleting a preparing rollout releases the ring claims it took."),
		fleetRolloutsStatusCmd(), fleetRolloutsDriftCmd(),
		fleetDecisionCmd(fleet.ActionPromote, "Move the rollout to the next ring", "Promotes the rollout so the next ring receives the desired bundle. Every ring that already receives it must meet its gate, or the decision is refused (exit 5) unless you add --override-gate with a reason that explains the override."),
		fleetDecisionCmd(fleet.ActionPause, "Pause an active rollout", "Pauses the rollout. Rings that already received the bundle keep their expected bundle."),
		fleetDecisionCmd(fleet.ActionResume, "Resume a paused rollout", "Resumes a paused rollout at the stage it stopped at."),
		fleetDecisionCmd(fleet.ActionRollback, "Roll back to the previous bundle", "Moves every promoted ring's expected bundle back to its previous_digest. Deliver the rollback through your MDM with the bundles reversed; devices then report the previous bundle. "+fleet.RollbackNotice),
		fleetDecisionCmd(fleet.ActionComplete, "Complete the rollout, or finish its rollback", "Completes an active rollout on its last ring when every ring meets its gate, or marks a rolling-back rollout as rolled back when every promoted ring's devices report the previous bundle."),
	)
	return cmd
}

// fleetStageText renders the stage as "ring (n of m)".
func fleetStageText(rings []string, stage int) string {
	if stage < 0 || stage >= len(rings) {
		return "stage " + strconv.Itoa(stage)
	}
	return fmt.Sprintf("%s (%d of %d)", rings[stage], stage+1, len(rings))
}

func fleetBundleOSList(bs []fleet.Bundle) string {
	parts := make([]string, 0, len(bs))
	for _, b := range bs {
		parts = append(parts, b.OS)
	}
	return spJoin(parts)
}

func fleetRolloutsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List fleet rollouts",
		Example: "  aiplex fleet rollouts list\n  aiplex fleet rollouts list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			list, err := newClient().ListFleetRollouts(cmd.Context())
			if err != nil {
				return fmt.Errorf("list fleet rollouts: %w", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No fleet rollouts. Create one with: aiplex fleet rollouts create <id> -f rollout.yaml")
				return nil
			}
			t := newTable(keyCol("ID"), col("NAME"), col("STATE"), col("STAGE"), idCol("ACCESS POINT"), col("BUNDLES"), col("REV"))
			for _, r := range list {
				s := r.Spec
				state, stage := "-", "-"
				if s.Status != nil {
					state, stage = string(s.Status.State), fleetStageText(s.Rings, s.Status.Stage)
				}
				t.add(r.ID, spDash(s.DisplayName), state, stage, spDash(s.AccessPoint), fleetBundleOSList(s.Bundles), fleetRev(r.Revision))
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
}

func fleetRolloutsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one fleet rollout and its decisions",
		Example: "  aiplex fleet rollouts get q1-policy\n  aiplex fleet rollouts get q1-policy -o yaml > rollout.yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := newClient().GetFleetRollout(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get fleet rollout: %w", err)
			}
			if spStructured(cmd, r) {
				return nil
			}
			out, s := cmd.OutOrStdout(), r.Spec
			fmt.Fprintf(out, "Fleet rollout %s (revision %d)\n", r.ID, r.Revision)
			if s.DisplayName != "" {
				fmt.Fprintf(out, "  Name:         %s\n", s.DisplayName)
			}
			if s.Status != nil {
				fmt.Fprintf(out, "  State:        %s, %s\n", s.Status.State, fleetStageText(s.Rings, s.Status.Stage))
				if s.Status.State == fleet.StatePreparing {
					fmt.Fprintf(out, "                %s\n", fleetPreparingText)
				}
			}
			fmt.Fprintf(out, "  Access point: %s\n", spDash(s.AccessPoint))
			fmt.Fprintf(out, "  Rings:        %s\n", spJoin(s.Rings))
			for _, b := range s.Bundles {
				prev := "none (rollback unavailable)"
				if b.PreviousDigest != "" {
					prev = b.PreviousDigest
				}
				fmt.Fprintf(out, "  Bundle %s: %s\n    previous: %s\n", b.OS, b.Digest, prev)
			}
			kinds := make([]string, len(s.RequiredEvidence))
			for i, k := range s.RequiredEvidence {
				kinds[i] = string(k)
			}
			fmt.Fprintf(out, "  Evidence:     %s\n", spJoin(kinds))
			fmt.Fprintf(out, "  Rehearsal:    %s\n", fleetContentPolicyText(s.ContentPolicy))
			fmt.Fprintf(out, "  Freshness:    stale after %s, offline after %s\n",
				time.Duration(s.Freshness.StaleAfterSeconds)*time.Second, time.Duration(s.Freshness.OfflineAfterSeconds)*time.Second)
			if s.Status != nil && len(s.Status.Decisions) > 0 {
				const shown = 10
				ds := s.Status.Decisions
				fmt.Fprintln(out, "\nDecisions")
				if len(ds) > shown {
					fmt.Fprintf(out, "  (%d earlier decisions not shown; see -o json)\n", len(ds)-shown)
					ds = ds[len(ds)-shown:]
				}
				t := newTable(col("WHEN"), col("ACTION"), col("FROM"), col("TO"), col("BY"), col("REASON"))
				for _, d := range ds {
					by := d.PrincipalID
					if d.ActorID != "" {
						by += " via " + d.ActorID
					}
					action := string(d.Action)
					if d.GateOverridden {
						action += " (gate overridden)"
					}
					t.add(relTime(d.At), action, string(d.FromState)+" "+strconv.Itoa(d.FromStage), string(d.ToState)+" "+strconv.Itoa(d.ToStage), spDash(by), d.Reason)
				}
				t.render(out)
			}
			if s.Status != nil && s.Status.State == fleet.StatePreparing {
				fmt.Fprintf(out, "Next: %s\n", fleetPreparingNext(r.ID))
				return nil
			}
			fmt.Fprintf(out, "Next: aiplex fleet rollouts status %s\n", r.ID)
			return nil
		},
	}
}

func fleetGateCell(met *bool) string {
	switch {
	case met == nil:
		return "-"
	case *met:
		return "met"
	}
	return "not met"
}

// fleetEvidenceCell is one evidence kind's state on a device, for tables.
func fleetEvidenceCell(d fleet.DeviceReport, kind fleet.EvidenceKind) string {
	var parts []string
	n := 0
	for _, e := range d.Evidence {
		if e.Kind == kind {
			n++
		}
	}
	for _, e := range d.Evidence {
		if e.Kind != kind {
			continue
		}
		if n > 1 && e.Provider != "" {
			parts = append(parts, e.Provider+":"+string(e.State))
		} else {
			parts = append(parts, string(e.State))
		}
	}
	return spJoin(parts)
}

// fleetStatusCmdOutput prints a rollout report. cp is the rollout's
// content-policy rule, nil for a generic rehearsal.
// fleetEvidenceDetail explains one evidence record beyond its state: the
// claim an enforced content-policy rehearsal supports, and the plain meaning
// of its reason code. It returns nothing for evidence with neither.
func fleetEvidenceDetail(e fleet.EvidenceStatus, cp *fleet.ContentPolicyRule) []string {
	var lines []string
	if e.Kind == fleet.EvidenceContentPolicy {
		switch e.Claim {
		case fleet.ClaimHookDenied:
			line := fleetHookDeniedText
			if e.Hook != "" {
				line += " (hook " + e.Hook + ")"
			}
			lines = append(lines, line+"; it does not say which policy, rule or reason")
		case fleet.ClaimRuleMatched:
			if cp != nil {
				lines = append(lines, "the named rule matched: "+fleetContentPolicyText(cp))
			} else {
				lines = append(lines, "the rollout's named content-policy rule matched (hook "+spDash(e.Hook)+")")
			}
		}
	}
	if e.Reason != "" {
		if text := fleetReasonText(e.Reason); text != "" {
			lines = append(lines, e.Reason+": "+text)
		}
	}
	return lines
}

// fleetEvidenceNotes lists, under the devices table, what each device's
// content-policy and inference evidence supports or lacks.
func fleetEvidenceNotes(out io.Writer, rep *fleet.RolloutReport, cp *fleet.ContentPolicyRule) {
	header := false
	for _, d := range rep.Devices {
		for _, e := range d.Evidence {
			if e.Kind != fleet.EvidenceContentPolicy && e.Kind != fleet.EvidenceInference {
				continue
			}
			for _, line := range fleetEvidenceDetail(e, cp) {
				if !header {
					fmt.Fprintln(out, "\nEvidence notes")
					header = true
				}
				fmt.Fprintf(out, "  %s %s: %s\n", d.DeviceID, e.Kind, line)
			}
		}
	}
}

func fleetStatusCmdOutput(out io.Writer, rep *fleet.RolloutReport, cp *fleet.ContentPolicyRule) {
	fmt.Fprintf(out, "Fleet rollout %s (revision %d): %s", rep.RolloutID, rep.Revision, rep.State)
	names := make([]string, len(rep.Rings))
	for i, r := range rep.Rings {
		names[i] = r.Ring
	}
	fmt.Fprintf(out, ", %s\n", fleetStageText(names, rep.Stage))
	fmt.Fprintf(out, "  Access point: %s\n", spDash(rep.AccessPoint))
	fmt.Fprintf(out, "  Rehearsal:    %s\n", fleetContentPolicyText(cp))
	if rep.State == fleet.StatePreparing {
		fmt.Fprintf(out, "  %s\n  %s\n", fleetPreparingText, fleetPreparingNext(rep.RolloutID))
	}
	if !rep.GeneratedAt.IsZero() {
		fmt.Fprintf(out, "  Generated:    %s\n", relTime(rep.GeneratedAt))
	}

	fmt.Fprintln(out, "\nRings")
	rt := newTable(keyCol("RING"), col("TARGETED"), col("GATE"), col("DEVICES"), col("VERIFIED"), col("PENDING"), col("CONFLICT"), col("FAILED"), col("STALE"), col("OFFLINE"), col("UNKNOWN"), col("RECEIVED"))
	for _, r := range rep.Rings {
		targeted := "no"
		if r.Targeted {
			targeted = "yes"
		}
		c := r.Counts
		rt.add(r.Ring, targeted, fleetGateCell(r.GateMet), strconv.Itoa(c.Devices), strconv.Itoa(c.Verified), strconv.Itoa(c.Pending), strconv.Itoa(c.Conflict),
			strconv.Itoa(c.Failed), strconv.Itoa(c.Stale), strconv.Itoa(c.Offline), strconv.Itoa(c.Unknown), strconv.Itoa(c.FilesReported))
	}
	rt.render(out)

	fmt.Fprintln(out, "\nDevices")
	if len(rep.Devices) == 0 {
		fmt.Fprintln(out, "  No enrolled devices are in this rollout's rings.")
	} else {
		dt := newTable(keyCol("DEVICE"), col("RING"), col("OS"), col("STATE"), col("REASON"), col("FILES"), col("SIGN-IN"), col("INFERENCE"),
			wideCol("CONTENT-POLICY"), wideCol("NETWORK"), col("LAST SEEN"))
		for _, d := range rep.Devices {
			seen := "-"
			if d.LastSeenAt != nil {
				seen = relTime(*d.LastSeenAt)
			}
			dt.add(d.DeviceID, d.Ring, d.OS, string(d.State), spDash(d.Reason),
				fleetEvidenceCell(d, fleet.EvidenceFiles), fleetEvidenceCell(d, fleet.EvidenceSignIn), fleetEvidenceCell(d, fleet.EvidenceInference),
				fleetEvidenceCell(d, fleet.EvidenceContentPolicy), fleetEvidenceCell(d, fleet.EvidenceNetwork), seen)
		}
		dt.render(out)
		fleetEvidenceNotes(out, rep, cp)
	}
	if rep.Truncated {
		fmt.Fprintf(out, "\nOnly the first %d devices are shown; counts cover those devices.\n", len(rep.Devices))
	}
	for _, n := range rep.Notices {
		fmt.Fprintf(out, "\n%s\n", n)
	}
}

func fleetRolloutsStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status <id>",
		Short: "Show each ring's gate and each device's evidence",
		Long: `Shows, for one fleet rollout, each ring's counts and whether its gate is met, and
each device's state and the state of each kind of evidence. Offline, stale and
unknown devices are counted separately and never as verified. Add -o wide for
the content-policy and network columns.`,
		Example: "  aiplex fleet rollouts status q1-policy\n  aiplex fleet rollouts status q1-policy -o wide",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rep, err := newClient().FleetRolloutStatus(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("fleet rollout status: %w", err)
			}
			if spStructured(cmd, rep) {
				return nil
			}
			// The report does not carry the rollout's named rule; read it so
			// the rehearsal evidence is described against what it must show.
			var cp *fleet.ContentPolicyRule
			if ro, err := newClient().GetFleetRollout(cmd.Context(), args[0]); err == nil {
				cp = ro.Spec.ContentPolicy
			}
			fleetStatusCmdOutput(cmd.OutOrStdout(), rep, cp)
			return nil
		},
	}
}

// ---- decisions -------------------------------------------------------------

func fleetDecisionCmd(action fleet.Action, short, long string) *cobra.Command {
	var reason string
	var override, yes bool
	var expected uint64
	verb := string(action)
	cmd := &cobra.Command{
		Use:   verb + " <id>",
		Short: short,
		Long: long + `

The decision is made against the rollout's revision: the current one, read just
before the decision, or the one you give with --expected-revision. A rollout that
has changed since is refused (exit 5). The reason is recorded with the decision.`,
		Example: "  aiplex fleet rollouts " + verb + " q1-policy --reason \"canary met its gate\"\n  aiplex fleet rollouts " + verb + " q1-policy --reason \"canary met its gate\" --expected-revision 4 --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if strings.TrimSpace(reason) == "" {
				return usageError("--reason is required", "Say why, for example: --reason \"canary met its gate\"")
			}
			if len(reason) > fleet.MaxReasonLength {
				return usageError(fmt.Sprintf("--reason is longer than %d characters", fleet.MaxReasonLength))
			}
			rev, err := spPinRevision(cmd, expected, nil)
			if err != nil {
				return err
			}
			if rev.pinned && rev.value == 0 {
				return usageError("a decision needs the rollout's current revision, so --expected-revision must be positive",
					"See it with: aiplex fleet rollouts get "+id)
			}
			if action == fleet.ActionRollback {
				fmt.Fprintln(cmd.ErrOrStderr(), fleet.RollbackNotice)
			}
			if err := confirmWith(cmd, yes, fleetDecisionQuestion(action, id), "a fleet rollout decision changes what devices are expected to have", "cancelled; the rollout was not changed"); err != nil {
				return err
			}
			c := newClient()
			if !rev.pinned {
				cur, err := c.GetFleetRollout(cmd.Context(), id)
				if err != nil {
					return fmt.Errorf("read fleet rollout: %w", err)
				}
				rev.read(cur.Revision)
			}
			res, err := c.DecideFleetRollout(cmd.Context(), id, rev.value, fleet.DecisionRequest{Action: action, Reason: reason, OverrideGate: override})
			if err != nil {
				return fmt.Errorf("%s fleet rollout: %w", verb, err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			out := cmd.OutOrStdout()
			d := res.Decision
			fmt.Fprintf(out, "Decision %s on fleet rollout %s: %s, %s (revision %d)\n", d.Action, id, d.ToState, fleetStageText(res.Rollout.Rings, d.ToStage), res.Revision)
			if d.GateOverridden {
				fmt.Fprintln(out, "  The gate was overridden; the override and the counts at that moment are recorded with the decision.")
			}
			rev.print(out)
			for _, n := range res.Notices {
				fmt.Fprintf(out, "\n%s\n", n)
			}
			fmt.Fprintf(out, "Next: aiplex fleet rollouts status %s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "Why you are making this decision (recorded with it)")
	cmd.Flags().BoolVar(&override, "override-gate", false, "Proceed although a ring's gate is not met; the override is recorded with the decision")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Revision the rollout must be at (pinned, not read for you). Default: the current revision, read just before the decision")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Do not ask for confirmation (required when there is no terminal)")
	_ = cmd.MarkFlagRequired("reason")
	return cmd
}

func fleetDecisionQuestion(action fleet.Action, id string) string {
	switch action {
	case fleet.ActionPromote:
		return "Promote fleet rollout " + id + " to the next ring?"
	case fleet.ActionPause:
		return "Pause fleet rollout " + id + "?"
	case fleet.ActionResume:
		return "Resume fleet rollout " + id + "?"
	case fleet.ActionRollback:
		return "Roll back fleet rollout " + id + " to the previous bundle?"
	}
	return "Complete fleet rollout " + id + "?"
}

// ---- devices ---------------------------------------------------------------

func fleetDevicesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "devices",
		Short: "Enrolled devices: bind a device credential to a ring and an operating system",
		Long: `An enrolled device pins one agent identity binding (an agent and a binding ID)
to a pseudonymous device ID, a ring and an operating system. The device's
principal is derived from the binding. It holds no hostname, serial number or
user name. Devices are enrolled one binding at a time, and each enrollment has
its own ID that its evidence is kept under, so enrolling a device again starts
with no evidence.

  aiplex fleet devices enroll --agent fleet-devices --binding laptop-17 --ring canary --os macos

The device reports with that binding's credential. A device that reports before
it is enrolled is refused (FLEET_DEVICE_NOT_ENROLLED). A shared service credential
is one identity: any number of machines using it report as one device.`,
		Example: "  aiplex fleet devices list\n  aiplex fleet devices get dev-0123456789abcdef01234567",
	}
	cmd.AddCommand(fleetDevicesListCmd(), fleetDevicesGetCmd(), fleetDevicesEnrollCmd(), fleetDevicesUpdateCmd(), fleetDevicesDeleteCmd())
	return cmd
}

func fleetDevicesListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List enrolled devices",
		Example: "  aiplex fleet devices list\n  aiplex fleet devices list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			list, err := newClient().ListFleetDevices(cmd.Context())
			if err != nil {
				return fmt.Errorf("list fleet devices: %w", err)
			}
			if spStructured(cmd, list) {
				return nil
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No enrolled devices. Enroll one with: aiplex fleet devices enroll --agent <agent> --binding <binding> --ring <ring> --os <os>")
				return nil
			}
			t := newTable(keyCol("ID"), col("AGENT"), col("BINDING"), idCol("ENROLLMENT"), col("RING"), col("OS"), col("ENROLLED"), col("REV"))
			for _, r := range list {
				enrolled := "-"
				if !r.Spec.EnrolledAt.IsZero() {
					enrolled = relTime(r.Spec.EnrolledAt)
				}
				t.add(r.ID, spDash(r.Spec.Agent), spDash(r.Spec.Binding), spDash(r.Spec.EnrollmentID), spDash(r.Spec.Ring), spDash(r.Spec.OS), enrolled, fleetRev(r.Revision))
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
}

// fleetVerificationText says what established an observation.
func fleetVerificationText(kind fleet.EvidenceKind, v fleet.Verification) string {
	switch v {
	case fleet.VerifiedByAIPlex:
		return "checked by AIPlex"
	case fleet.ReportedByCaller:
		if kind == fleet.EvidenceFiles || kind == fleet.EvidenceNetwork {
			return "reported by the device"
		}
		return "reported by the developer"
	}
	return "no verification recorded"
}

func fleetDevicesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show an enrolled device and the state of each kind of evidence",
		Example: "  aiplex fleet devices get dev-0123456789abcdef01234567\n  aiplex fleet devices get dev-0123456789abcdef01234567 -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := newClient().GetFleetDevice(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get fleet device: %w", err)
			}
			if spStructured(cmd, d) {
				return nil
			}
			out, s := cmd.OutOrStdout(), d.Device.Spec
			fmt.Fprintf(out, "Enrolled device %s (revision %d)\n", d.Device.ID, d.Device.Revision)
			fmt.Fprintf(out, "  Agent:      %s\n", spDash(s.Agent))
			fmt.Fprintf(out, "  Binding:    %s\n", spDash(s.Binding))
			fmt.Fprintf(out, "  Enrollment: %s\n", spDash(s.EnrollmentID))
			fmt.Fprintf(out, "  Principal:  %s\n", spDash(s.PrincipalID))
			fmt.Fprintf(out, "  Ring:       %s\n", spDash(s.Ring))
			fmt.Fprintf(out, "  OS:         %s\n", spDash(s.OS))
			if !s.EnrolledAt.IsZero() {
				fmt.Fprintf(out, "  Enrolled:   %s by %s\n", relTime(s.EnrolledAt), spDash(s.EnrolledBy))
			}
			if d.RolloutID == "" {
				fmt.Fprintln(out, "  Rollout:    none covers this device's ring and operating system")
			} else {
				fmt.Fprintf(out, "  Rollout:    %s\n", d.RolloutID)
			}
			rep := d.Report
			state := string(rep.State)
			if rep.Reason != "" {
				state += " (" + rep.Reason + ")"
			}
			fmt.Fprintf(out, "  State:      %s\n", spDash(state))
			if rep.LastSeenAt != nil {
				fmt.Fprintf(out, "  Last seen:  %s\n", relTime(*rep.LastSeenAt))
			} else {
				fmt.Fprintln(out, "  Last seen:  never (no device receipt)")
			}
			var cp *fleet.ContentPolicyRule
			if d.RolloutID != "" {
				for _, e := range rep.Evidence {
					if e.Kind == fleet.EvidenceContentPolicy && e.Claim == fleet.ClaimRuleMatched {
						if ro, err := newClient().GetFleetRollout(cmd.Context(), d.RolloutID); err == nil {
							cp = ro.Spec.ContentPolicy
						}
						break
					}
				}
			}
			fmt.Fprintln(out, "\nEvidence")
			if len(rep.Evidence) == 0 {
				fmt.Fprintln(out, "  None recorded.")
			}
			for _, e := range rep.Evidence {
				kind := string(e.Kind)
				if e.Provider != "" {
					kind += " (" + e.Provider + ")"
				}
				line := fmt.Sprintf("  %-22s %-9s outcome %s", kind, e.State, spDash(e.Outcome))
				if e.Reason != "" {
					line += ", reason " + e.Reason
				}
				if e.ObservedAt != nil {
					line += ", observed " + relTime(*e.ObservedAt) + ", " + fleetVerificationText(e.Kind, e.Verification)
				} else {
					line += ", not observed yet"
				}
				if !e.Required {
					line += " (not required)"
				}
				fmt.Fprintln(out, line)
				for _, detail := range fleetEvidenceDetail(e, cp) {
					fmt.Fprintln(out, "      "+detail)
				}
			}
			return nil
		},
	}
}

func fleetDevicesEnrollCmd() *cobra.Command {
	var req fleet.EnrollRequest
	cmd := &cobra.Command{
		Use:   "enroll --agent <agent> --binding <binding> --ring <ring> --os <os>",
		Short: "Enroll a device's agent identity binding in a ring",
		Long: `Pins one agent identity binding (an agent and a binding ID, see 'aiplex agents
identity') to a ring and an operating system (macos, linux or windows). The
device's principal is derived from the binding, never supplied, and the device ID
from the tenant and that principal, so enrolling the same binding twice is
refused (FLEET_DEVICE_ALREADY_ENROLLED). The device reports with the binding's
own credential, and a device receipt is refused unless it carries that
binding's verified evidence. An unknown (FLEET_BINDING_NOT_FOUND), disabled
(FLEET_BINDING_DISABLED) or unsuitable (FLEET_BINDING_UNSUITABLE) binding is
refused, and so is a retired ring (FLEET_RING_RETIRED). Each enrollment gets its
own enrollment ID; deleting and enrolling the device again starts with no
evidence and a new presence code.`,
		Example: "  aiplex fleet devices enroll --agent fleet-devices --binding laptop-17 --ring canary --os macos",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			saved, err := newClient().EnrollFleetDevice(cmd.Context(), req)
			if err != nil {
				return fmt.Errorf("enroll fleet device: %w", err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Enrolled device %s in ring %s on %s (revision %d)\n", saved.ID, saved.Spec.Ring, saved.Spec.OS, saved.Revision)
			return nil
		},
	}
	cmd.Flags().StringVar(&req.Agent, "agent", "", "Agent registration (client ID) the binding belongs to")
	cmd.Flags().StringVar(&req.Binding, "binding", "", "Agent identity binding ID")
	cmd.Flags().StringVar(&req.Ring, "ring", "", "Ring ID")
	cmd.Flags().StringVar(&req.OS, "os", "", "Operating system: macos, linux or windows")
	_ = cmd.MarkFlagRequired("agent")
	_ = cmd.MarkFlagRequired("binding")
	_ = cmd.MarkFlagRequired("ring")
	_ = cmd.MarkFlagRequired("os")
	return cmd
}

func fleetDevicesUpdateCmd() *cobra.Command {
	var ring, osName string
	var expected uint64
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Change an enrolled device's ring or operating system",
		Long: `Changes the ring or operating system of an enrolled device. The principal cannot
change: enroll the new credential as another device. The change is made at the
current revision, read just before the write, or at --expected-revision.`,
		Example: "  aiplex fleet devices update dev-0123456789abcdef01234567 --ring broad",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if ring == "" && osName == "" {
				return usageError("give --ring, --os or both")
			}
			rev, err := spPinRevision(cmd, expected, nil)
			if err != nil {
				return err
			}
			if rev.pinned && rev.value == 0 {
				return usageError("update changes an existing device, so its expected revision must be positive")
			}
			c := newClient()
			cur, err := c.GetFleetDevice(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("read fleet device: %w", err)
			}
			if !rev.pinned {
				rev.read(cur.Device.Revision)
			}
			upd := fleet.DeviceUpdate{Ring: cur.Device.Spec.Ring, OS: cur.Device.Spec.OS}
			if ring != "" {
				upd.Ring = ring
			}
			if osName != "" {
				upd.OS = osName
			}
			saved, err := c.UpdateFleetDevice(cmd.Context(), args[0], rev.value, upd)
			if err != nil {
				return fmt.Errorf("update fleet device: %w", err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Updated device %s: ring %s, %s (revision %d)\n", saved.ID, saved.Spec.Ring, saved.Spec.OS, saved.Revision)
			rev.print(cmd.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().StringVar(&ring, "ring", "", "Move the device to this ring")
	cmd.Flags().StringVar(&osName, "os", "", "Operating system: macos, linux or windows")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Revision the device must be at (pinned, not read for you). Default: the current revision, read for you")
	return cmd
}

func fleetDevicesDeleteCmd() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Remove an enrolled device",
		Long:    "Removes the enrollment. The device credential keeps working for everything else; its device receipts are refused until it is enrolled again.",
		Example: "  aiplex fleet devices delete dev-0123456789abcdef01234567 --yes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			cur, err := c.GetFleetDevice(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("read fleet device: %w", err)
			}
			if err := confirm(cmd, yes, "Delete enrolled device "+args[0]+"? Its device receipts are refused until it is enrolled again."); err != nil {
				return err
			}
			if err = c.DeleteFleetDevice(cmd.Context(), args[0], cur.Device.Revision); err != nil {
				return spExplain("delete fleet device", err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted enrolled device %s\n", args[0])
			return nil
		},
	}
	addYesFlag(cmd, &yes)
	return cmd
}

// fleetReasonText is the plain meaning of a reason code on evidence or a
// receipt. It returns "" for a code it does not know, so a new server code is
// shown as the code alone and never as a wrong explanation.
func fleetReasonText(code string) string {
	switch code {
	case fleet.ReasonOSMismatch:
		return "the bundle is for another operating system than this device's"
	case fleet.ReasonBundleInvalid:
		return "the enrollment bundle could not be read or is not valid"
	case fleet.ReasonUntrustedPath:
		return "a managed file is in a location that is not protected from the developer"
	case fleet.ReasonCheckFailed:
		return "the file check could not run"
	case fleet.ReasonProbeFailed:
		return "the network probe could not run"
	case fleet.ReasonDirectEgressOpen:
		return "the provider was reachable directly, not only through AIPlex"
	case fleet.ReasonContextShadowed:
		return "the named context differs from the one the bundle sets"
	case fleet.ReasonContextNotActive:
		return "the effective context or URL differs from the bundle's"
	case fleet.ReasonExchangeNotFound:
		return "no usage record for this request ID is visible yet"
	case fleet.ReasonExchangeNotManaged:
		return "only a client-reported record exists, not one AIPlex made"
	case fleet.ReasonWrongPlane:
		return "the record is a managed call that is not a model call, such as a tool call"
	case fleet.ReasonWrongAccessPoint:
		return "the record is a model call at another access point than the rollout's"
	case fleet.ReasonExchangeNotCompleted:
		return "the managed exchange was refused or failed for a reason other than the checked hook"
	case fleet.ReasonPolicyNotEnforced:
		return "the exchange was not denied by the hook it was supposed to trigger"
	case fleet.ReasonHookResultMissing:
		return "the usage record has no result from the named hook on the named phase, so the named rule cannot be confirmed"
	case fleet.ReasonUnrelatedDeny:
		return "a different hook, phase or rule denied the exchange (a size limit counts), so it does not confirm the claim"
	case fleet.ReasonPolicyRevisionUnknown:
		return "the named hook's result carries no policy revision, so it cannot be tied to the rollout's revision"
	case fleet.ReasonPolicyRevisionMismatch:
		return "the named hook ran at a different policy revision than the rollout names"
	case fleet.ReasonRuleNotRehearsed:
		return "the stored rehearsal was judged against another content-policy rule, or none, than this rollout names; report a new rehearsal"
	case fleet.ReasonHookNotDecided:
		return "the named hook errored or was skipped, so it made no decision"
	case fleet.ReasonMultipleAttempts:
		return "a response-phase denial on an exchange with more than one attempt cannot be attributed to the hook; rehearse again with a single attempt"
	case fleet.ReasonPartialDelivery:
		return "the response was refused after part of it had already reached the caller, so it does not count as enforced"
	case fleet.ReasonExchangeAmbiguous:
		return "more than one managed model record at the access point matches this request ID, so none is chosen"
	case fleet.ReasonDigestPending:
		return "the device converged on the previous bundle and is waiting for delivery"
	case fleet.ReasonUnexpectedDigest:
		return "the device converged on a bundle this rollout does not name"
	case fleet.ReasonStale:
		return "the last observation is older than the rollout's stale window"
	case fleet.ReasonBeforeConvergence:
		return "the exchange happened before the device converged on the expected bundle"
	case fleet.ReasonNoRollout:
		return "no rollout covers the device's ring and operating system"
	case fleet.ReasonDeveloperChanged:
		return "the exchange was made by a developer other than the current sign-in"
	case fleet.ReasonNotTargeted:
		return "the device's ring has not been promoted to yet"
	case fleet.ReasonNoDeviceReceipt:
		return "the device has never reported"
	case fleet.ReasonOffline:
		return "the device's last receipt is older than the offline window"
	}
	return ""
}
