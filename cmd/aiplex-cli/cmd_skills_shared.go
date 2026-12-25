package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func addSharedSkillSubcommands(cmd *cobra.Command) {
	cmd.AddCommand(
		skillsCreateCmd(),
		skillsListCmd(),
		skillsGetCmd(),
		skillsPullCmd(),
		skillsPublishCmd(),
		skillsShareCmd(),
		skillsForkCmd(),
		skillsTrustCmd(),
		skillsAttestCmd(),
		quarantineCmd("skill", "skills", "go-review", true, (*aiplex.Client).QuarantineSharedSkill, (*aiplex.Client).ClearSharedSkillQuarantine),
	)
}

func formatTrustRatio(v *float64) string {
	if v == nil {
		return spUnknown
	}
	return fmt.Sprintf("%.1f%%", *v*100)
}

func formatTrustScore(v *float64) string {
	if v == nil {
		return spUnknown
	}
	return fmt.Sprintf("%.3f", *v)
}

func formatTrustInt64(v *int64) string {
	if v == nil {
		return spUnknown
	}
	return strconv.FormatInt(*v, 10)
}

func formatResourceOwner(o aiplex.ResourceOwner) string {
	parts := []string{}
	if o.PrincipalID != "" {
		parts = append(parts, o.PrincipalID)
	}
	if o.Group != "" {
		parts = append(parts, "group:"+o.Group)
	}
	if o.AgentID != "" {
		parts = append(parts, "agent:"+o.AgentID)
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

func writeTrustSummary(w io.Writer, indent string, s aiplex.TrustSummary) {
	tier := spDash(s.Tier)
	if s.Quarantined {
		tier = "quarantined"
	}
	fmt.Fprintf(w, "%sTier:                  %s\n", indent, tier)
	fmt.Fprintf(w, "%sDigest:                %s\n", indent, spDash(s.Digest))
	if s.Attested {
		by := s.AttestedBy
		if by == "" {
			by = "admin"
		}
		fmt.Fprintf(w, "%sAttested:              yes (by %s)\n", indent, by)
	} else {
		fmt.Fprintf(w, "%sAttested:              no\n", indent)
	}
	if s.Quarantined {
		fmt.Fprintf(w, "%sQuarantined:           yes (%s)\n", indent, spDash(s.QuarantineReason))
	} else {
		fmt.Fprintf(w, "%sQuarantined:           no\n", indent)
	}
	fmt.Fprintf(w, "%sManaged uses:          %d (deduplicated: %d, self: %d)\n", indent, s.TotalManagedUses, s.DeduplicatedUses, s.SelfUses)
	fmt.Fprintf(w, "%sDistinct principals:   %d (non-owner: %d, workforce: %d)\n", indent, s.DistinctPrincipals, s.DistinctNonOwnerPrincipals, s.DistinctWorkforceUsers)
	fmt.Fprintf(w, "%sDistinct groups:       %s\n", indent, formatTrustInt64(s.DistinctGroups))
	fmt.Fprintf(w, "%sErrors / denied:       %d / %d (consecutive errors: %d)\n", indent, s.Errors, s.Denied, s.ConsecutiveErrors)
	fmt.Fprintf(w, "%sSuccess rate:          %s\n", indent, formatTrustRatio(s.SuccessRate))
	fmt.Fprintf(w, "%sWilson 95%% lower:      %s\n", indent, formatTrustRatio(s.WilsonLowerBound))
	fmt.Fprintf(w, "%sTrust score:           %s\n", indent, formatTrustScore(s.TrustScore))
	fmt.Fprintf(w, "%sFeedback principals:   +%d / -%d\n", indent, s.PositiveFeedbackPrincipals, s.NegativeFeedbackPrincipals)
	if s.PriorLineageUses > 0 || s.ReportedUsesAdvisory > 0 {
		fmt.Fprintf(w, "%sAdvisory / lineage:    prior_lineage=%d reported_advisory=%d\n", indent, s.PriorLineageUses, s.ReportedUsesAdvisory)
	}
}

func parseShareGrants(specs []string) ([]aiplex.ResourceGrant, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	out := make([]aiplex.ResourceGrant, 0, len(specs))
	for _, raw := range specs {
		parts := strings.SplitN(strings.TrimSpace(raw), ":", 3)
		if len(parts) != 3 {
			return nil, usageError(fmt.Sprintf("invalid --grant %q: expected <kind>:<subject>:<verb1,verb2>", raw),
				"Examples: --grant group:eng-platform:read,use  --grant principal:user-bob:read,use,fork")
		}
		var kind sharing.SubjectKind
		switch strings.ToLower(strings.TrimSpace(parts[0])) {
		case "principal", "user":
			kind = sharing.SubjectPrincipal
		case "group":
			kind = sharing.SubjectGroup
		case "agent":
			kind = sharing.SubjectAgent
		case "client":
			kind = sharing.SubjectClient
		default:
			return nil, usageError(fmt.Sprintf("invalid grant subject kind %q: must be principal, group, agent or client", parts[0]))
		}
		subject := strings.TrimSpace(parts[1])
		if subject == "" {
			return nil, usageError(fmt.Sprintf("invalid --grant %q: subject must not be empty", raw))
		}
		var verbs []sharing.Verb
		for _, v := range strings.Split(parts[2], ",") {
			verb := sharing.Verb(strings.ToLower(strings.TrimSpace(v)))
			switch verb {
			case sharing.VerbRead, sharing.VerbUse, sharing.VerbInvoke, sharing.VerbFork, sharing.VerbManage:
				verbs = append(verbs, verb)
			default:
				return nil, usageError(fmt.Sprintf("invalid grant verb %q: must be read, use, invoke, fork or manage", v))
			}
		}
		if len(verbs) == 0 {
			return nil, usageError(fmt.Sprintf("invalid --grant %q: specify at least one verb", raw))
		}
		out = append(out, aiplex.ResourceGrant{SubjectKind: kind, Subject: subject, Verbs: verbs})
	}
	return out, nil
}

func parseShareVisibility(v string) (sharing.Visibility, error) {
	v = strings.TrimSpace(v)
	switch sharing.Visibility(v) {
	case "":
		return "", nil
	case sharing.VisibilityPrivate, sharing.VisibilityShared, sharing.VisibilityTenant:
		return sharing.Visibility(v), nil
	default:
		return "", usageError(fmt.Sprintf("invalid --visibility %q: must be private, shared or tenant", v))
	}
}

func parseKeyValueTags(pairs []string) (map[string]string, error) {
	if len(pairs) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(pairs))
	for _, p := range pairs {
		k, v, ok := strings.Cut(p, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			return nil, usageError(fmt.Sprintf("invalid --tag %q: expected key=value", p))
		}
		out[k] = v
	}
	return out, nil
}

func readSkillBundleDir(dir string) ([]aiplex.SkillFile, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, usageError("cannot read bundle directory " + dir + ": " + shortIOError(err))
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return nil, usageError("bundle path must be a regular directory, not a symlink or file")
	}
	var files []aiplex.SkillFile
	var total int
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return usageError("bundle directory must not contain symlinks: " + path)
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return usageError("bundle directory contains non-regular file: " + path)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == skillBundleReceiptFile {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		total += len(raw)
		if total > skillsplex.MaxBundleBytes {
			return usageError(fmt.Sprintf("skill bundle exceeds maximum size (%d bytes)", skillsplex.MaxBundleBytes))
		}
		if !utf8.Valid(raw) {
			return usageError("skill bundle file is not valid UTF-8: " + rel)
		}
		files = append(files, aiplex.SkillFile{Path: rel, Content: string(raw)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	norm, _, _, err := skillsplex.ValidateBundle(files)
	if err != nil {
		return nil, usageError(err.Error())
	}
	return norm, nil
}

const skillBundleReceiptFile = ".aiplex-skill-bundle.json"

type skillBundleReceipt struct {
	ManagedBy string `json:"managed_by"`
	ID        string `json:"id"`
	Version   string `json:"version"`
	Digest    string `json:"digest"`
}

func isManagedSkillBundleDir(absOut string) bool {
	receiptPath := filepath.Join(absOut, skillBundleReceiptFile)
	st, err := os.Lstat(receiptPath)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > 8192 {
		return false
	}
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		return false
	}
	var receipt skillBundleReceipt
	if json.Unmarshal(raw, &receipt) != nil {
		return false
	}
	return receipt.ManagedBy == "aiplex-skills-pull" && sharing.ValidDigest(receipt.Digest)
}

func preflightSkillPullDestination(outDir string, force bool) (string, error) {
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return "", fmt.Errorf("resolve output directory: %w", err)
	}
	parentDir := filepath.Dir(absOut)
	if parentDir == absOut {
		return "", fmt.Errorf("refusing to write skill bundle to filesystem root %s", absOut)
	}
	if err := rejectSymlinkAncestors(absOut); err != nil {
		return "", err
	}
	st, err := os.Lstat(absOut)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return absOut, nil
		}
		return "", fmt.Errorf("inspect output directory: %w", err)
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("output directory %s must not be a symlink", outDir)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("output path %s exists and is not a directory", outDir)
	}
	entries, err := os.ReadDir(absOut)
	if err != nil {
		return "", fmt.Errorf("read output directory %s: %w", outDir, err)
	}
	if len(entries) > 0 && !force && !isManagedSkillBundleDir(absOut) {
		return "", fmt.Errorf("refusing to replace non-empty directory %s that was not created by 'aiplex skills pull' (pass --force to replace its contents)", outDir)
	}
	return absOut, nil
}

func rejectSymlinkAncestors(absPath string) error {
	clean := filepath.Clean(absPath)
	vol := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, vol)
	tempClean := filepath.Clean(os.TempDir())
	cur := vol + string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(rest, string(filepath.Separator)), string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		// Allow OS-level temp root symlinks (e.g. macOS /var -> /private/var) when cur is a strict prefix of os.TempDir().
		if strings.HasPrefix(tempClean, cur+string(filepath.Separator)) {
			continue
		}
		st, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return fmt.Errorf("inspect %s: %w", cur, err)
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("refusing to write through symlink %s", cur)
		}
		if cur != clean && !st.IsDir() {
			return fmt.Errorf("ancestor %s is not a directory", cur)
		}
	}
	return nil
}

// writeVerifiedSkillBundle verifies the canonical SHA-256 bundle digest and path
// safety BEFORE creating directories or writing any file to disk, then stages
// into a sibling temporary directory and atomically swaps outDir when outDir is
// empty or previously managed by aiplex skills pull.
func writeVerifiedSkillBundle(outDir string, bundle *aiplex.SharedSkillBundle, expectedDigest string) error {
	return writeVerifiedSkillBundleWithOptions(outDir, bundle, expectedDigest, false)
}

func writeVerifiedSkillBundleWithOptions(outDir string, bundle *aiplex.SharedSkillBundle, expectedDigest string, force bool) error {
	if bundle == nil {
		return fmt.Errorf("empty skill bundle response")
	}
	if _, _, _, err := skillsplex.ValidateBundle(bundle.Files); err != nil {
		return fmt.Errorf("refusing invalid skill bundle: %w", err)
	}
	computed, err := skillsplex.CanonicalDigest(bundle.Files)
	if err != nil {
		return fmt.Errorf("compute skill bundle digest: %w", err)
	}
	if bundle.Digest == "" || computed != bundle.Digest {
		return fmt.Errorf("bundle digest verification failed: server declared %q but files hash to %q; refusing to write files", bundle.Digest, computed)
	}
	if want := strings.TrimSpace(expectedDigest); want != "" && computed != want {
		return fmt.Errorf("bundle digest verification failed: pinned %q does not match %q; refusing to write files", want, computed)
	}
	absOut, err := preflightSkillPullDestination(outDir, force)
	if err != nil {
		return err
	}
	parentDir := filepath.Dir(absOut)

	type stagedFile struct {
		relPath string
		content []byte
	}
	staged := make([]stagedFile, 0, len(bundle.Files))
	for _, f := range bundle.Files {
		cleanRel := filepath.FromSlash(f.Path)
		probe := filepath.Join(absOut, cleanRel)
		rel, err := filepath.Rel(absOut, probe)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("bundle file %q escapes output directory", f.Path)
		}
		if filepath.ToSlash(rel) == skillBundleReceiptFile {
			return fmt.Errorf("bundle file %q is reserved for pull metadata", f.Path)
		}
		// Also reject symlinked intermediate components if outDir already exists.
		cur := absOut
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			cur = filepath.Join(cur, part)
			if st, lerr := os.Lstat(cur); lerr == nil && st.Mode()&fs.ModeSymlink != 0 {
				return fmt.Errorf("refusing to write through symlink %s", cur)
			}
		}
		staged = append(staged, stagedFile{relPath: rel, content: []byte(f.Content)})
	}

	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return fmt.Errorf("create parent directory: %w", err)
	}
	if _, err := preflightSkillPullDestination(outDir, force); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(parentDir, ".aiplex-skill-stage-*")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()
	if err := os.Chmod(stageDir, 0o755); err != nil {
		return fmt.Errorf("chmod staging directory: %w", err)
	}

	for _, sf := range staged {
		target := filepath.Join(stageDir, sf.relPath)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("create bundle subdirectory: %w", err)
		}
		if err := os.WriteFile(target, sf.content, 0o644); err != nil {
			return fmt.Errorf("write %s: %w", sf.relPath, err)
		}
	}
	receiptBytes, err := json.MarshalIndent(skillBundleReceipt{
		ManagedBy: "aiplex-skills-pull",
		ID:        bundle.ID,
		Version:   bundle.Version,
		Digest:    computed,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode bundle receipt: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, skillBundleReceiptFile), append(receiptBytes, '\n'), 0o644); err != nil {
		return fmt.Errorf("write bundle receipt: %w", err)
	}

	if _, statErr := os.Lstat(absOut); errors.Is(statErr, os.ErrNotExist) {
		if err := os.Rename(stageDir, absOut); err != nil {
			return fmt.Errorf("activate output directory: %w", err)
		}
		cleanupStage = false
		return nil
	} else if statErr != nil {
		return fmt.Errorf("inspect output directory: %w", statErr)
	}

	backupDir := stageDir + ".prev"
	_ = os.RemoveAll(backupDir)
	if err := os.Rename(absOut, backupDir); err != nil {
		return fmt.Errorf("replace existing output directory: %w", err)
	}
	if err := os.Rename(stageDir, absOut); err != nil {
		_ = os.Rename(backupDir, absOut)
		return fmt.Errorf("activate updated output directory: %w", err)
	}
	cleanupStage = false
	_ = os.RemoveAll(backupDir)
	return nil
}

func skillsCreateCmd() *cobra.Command {
	var (
		dir, file, name, desc, version, notes, visibility, ownerGroup, accessPoint string
		grants, tags, triggers                                                     []string
	)
	cmd := &cobra.Command{
		Use:   "create [<id>] (--dir <bundle-dir> | -f <manifest>)",
		Short: "Create a shared skill and publish its initial bundle version",
		Example: `  aiplex skills create go-review --dir ./skills/go-review --visibility shared --grant group:eng:read,use
  aiplex skills create -f skill.yaml`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var in aiplex.CreateSharedSkillInput
			switch {
			case file != "" && dir != "":
				return usageError("give --dir <bundle-dir> or -f <manifest>, not both")
			case file != "":
				if err := spReadManifest(file, cmd.InOrStdin(), skillsplex.MaxBundleBytes+(1<<20), &in); err != nil {
					return fmt.Errorf("read skill manifest: %w", err)
				}
				if len(args) == 1 {
					in.ID = args[0]
				}
			case dir != "":
				if len(args) != 1 {
					return usageError("missing <id>", "Example: aiplex skills create my-skill --dir ./my-skill")
				}
				files, err := readSkillBundleDir(dir)
				if err != nil {
					return err
				}
				in.ID = args[0]
				in.Files = files
			default:
				return usageError("give --dir <bundle-dir> (containing SKILL.md) or -f <manifest>")
			}
			if name != "" {
				in.Name = name
			}
			if desc != "" {
				in.Description = desc
			}
			if version != "" {
				in.Version = version
			}
			if notes != "" {
				in.Notes = notes
			}
			if accessPoint != "" {
				in.AccessPoint = accessPoint
			}
			if visibility != "" {
				vis, err := parseShareVisibility(visibility)
				if err != nil {
					return err
				}
				in.Visibility = vis
			}
			if ownerGroup != "" {
				in.Owner.Group = ownerGroup
			}
			if len(grants) > 0 {
				parsed, err := parseShareGrants(grants)
				if err != nil {
					return err
				}
				in.Grants = parsed
			}
			if len(tags) > 0 {
				parsedTags, err := parseKeyValueTags(tags)
				if err != nil {
					return err
				}
				in.Tags = parsedTags
			}
			if len(triggers) > 0 {
				in.Triggers = triggers
			}
			created, err := newClient().CreateSharedSkill(cmd.Context(), in)
			if err != nil {
				return a2aErr("create skill", err)
			}
			if spStructured(cmd, created) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created skill %s (version %s, digest %s, visibility %s, tier %s)\n",
				created.ID, created.LatestVersion, created.LatestDigest, created.Visibility, spDash(created.Trust.Tier))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&dir, "dir", "", "Directory containing SKILL.md and bundle files")
	fl.StringVarP(&file, "file", "f", "", "Skill manifest file (JSON or YAML)")
	fl.StringVar(&name, "name", "", "Display or frontmatter name (defaults to <id>)")
	fl.StringVar(&desc, "description", "", "Short description of the skill")
	fl.StringVar(&version, "version", "", "Initial semantic/immutable version label (default 1.0.0)")
	fl.StringVar(&notes, "notes", "", "Release notes for the initial version")
	fl.StringVar(&visibility, "visibility", "", "Visibility: private, shared or tenant")
	fl.StringVar(&ownerGroup, "owner-group", "", "Owning workforce group")
	fl.StringArrayVar(&grants, "grant", nil, "Share grant as <kind>:<subject>:<verbs> (repeatable)")
	fl.StringArrayVar(&tags, "tag", nil, "Metadata tag key=value (repeatable)")
	fl.StringArrayVar(&triggers, "trigger", nil, "Trigger phrase or pattern (repeatable)")
	fl.StringVar(&accessPoint, "access-point", "", "Publish through an access point (/ap/<id>/skills)")
	return cmd
}

func skillsListCmd() *cobra.Command {
	var (
		accessPoint, owner, ownerGroup, createdByKind, visibility, minTrustTier, query string
		tags                                                                           []string
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List shared skills visible to you and their earned trust tiers",
		Example: `  aiplex skills list
  aiplex skills list --access-point local --min-trust-tier emerging -o wide
  aiplex skills list --visibility tenant -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if minTrustTier != "" {
				if r, ok := trust.TierRank(minTrustTier); !ok || r < 0 {
					return usageError("invalid --min-trust-tier: must be unverified, emerging, trusted or verified")
				}
			}
			tagMap, err := parseKeyValueTags(tags)
			if err != nil {
				return err
			}
			skills, err := newClient().ListSharedSkills(cmd.Context(), aiplex.ListSharedSkillsOptions{
				AccessPoint:   accessPoint,
				Owner:         owner,
				OwnerGroup:    ownerGroup,
				CreatedByKind: createdByKind,
				Visibility:    visibility,
				MinTrustTier:  minTrustTier,
				Query:         query,
				Tags:          tagMap,
			})
			if err != nil {
				return a2aErr("list skills", err)
			}
			if spStructured(cmd, skills) {
				return nil
			}
			if len(skills) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No shared skills match.")
				return nil
			}
			t := newTable(
				keyCol("ID"), col("VERSION"), col("VISIBILITY"), idCol("OWNER"),
				col("TRUST TIER"), col("USES"), col("SUCCESS RATE"),
				wideCol("WILSON LB"), wideCol("SCORE"), wideCol("DIGEST").trunc(truncMiddle),
			)
			for _, s := range skills {
				t.add(
					s.ID,
					spDash(s.LatestVersion),
					string(s.Visibility),
					formatResourceOwner(s.Owner),
					spDash(s.Trust.Tier),
					strconv.FormatInt(s.Trust.TotalManagedUses, 10),
					formatTrustRatio(s.Trust.SuccessRate),
					formatTrustRatio(s.Trust.WilsonLowerBound),
					formatTrustScore(s.Trust.TrustScore),
					spDash(s.LatestDigest),
				)
			}
			t.render(cmd.OutOrStdout())
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&accessPoint, "access-point", "", "Discover skills through an access point (/ap/<id>/skills)")
	fl.StringVar(&owner, "owner", "", "Filter by owner principal ID")
	fl.StringVar(&ownerGroup, "owner-group", "", "Filter by owner group")
	fl.StringVar(&createdByKind, "created-by-kind", "", "Filter by creator kind: user, agent or client")
	fl.StringVar(&visibility, "visibility", "", "Filter by visibility: private, shared or tenant")
	fl.StringVar(&minTrustTier, "min-trust-tier", "", "Minimum trust tier: unverified, emerging, trusted or verified")
	fl.StringVar(&query, "query", "", "Substring match on ID, name or description")
	fl.StringArrayVar(&tags, "tag", nil, "Match metadata tag key=value (repeatable)")
	return cmd
}

func skillsGetCmd() *cobra.Command {
	var accessPoint string
	cmd := &cobra.Command{
		Use:     "get <id>",
		Short:   "Show metadata, versions, sharing grants and trust for one shared skill",
		Example: "  aiplex skills get go-review\n  aiplex skills get go-review --access-point local -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			skill, err := newClient().GetSharedSkill(cmd.Context(), args[0], accessPoint)
			if err != nil {
				return a2aErr("get skill", err)
			}
			if spStructured(cmd, skill) {
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Skill %s (revision %d)\n", skill.ID, skill.Revision)
			fmt.Fprintf(out, "  Name:           %s\n", spDash(skill.Name))
			fmt.Fprintf(out, "  Description:    %s\n", spDash(skill.Description))
			fmt.Fprintf(out, "  Owner:          %s\n", formatResourceOwner(skill.Owner))
			fmt.Fprintf(out, "  Visibility:     %s\n", spDash(string(skill.Visibility)))
			fmt.Fprintf(out, "  Latest version: %s (%s)\n", spDash(skill.LatestVersion), spDash(skill.LatestDigest))
			if skill.Provenance.ForkedFrom != nil {
				ff := skill.Provenance.ForkedFrom
				fmt.Fprintf(out, "  Forked from:    %s@%s (%s)\n", ff.ResourceID, ff.Version, ff.Digest)
			}
			if len(skill.Grants) > 0 {
				fmt.Fprintln(out, "  Grants:")
				for _, g := range skill.Grants {
					verbs := make([]string, 0, len(g.Verbs))
					for _, v := range g.Verbs {
						verbs = append(verbs, string(v))
					}
					fmt.Fprintf(out, "    - %s:%s -> %s\n", g.SubjectKind, g.Subject, strings.Join(verbs, ","))
				}
			}
			if len(skill.Versions) > 0 {
				fmt.Fprintln(out, "  Versions:")
				for _, v := range skill.Versions {
					fmt.Fprintf(out, "    - %s  %s  (%d files, %d bytes)\n", v.Version, v.Digest, v.FileCount, v.SizeBytes)
				}
			}
			fmt.Fprintln(out, "  Trust:")
			writeTrustSummary(out, "    ", skill.Trust)
			return nil
		},
	}
	cmd.Flags().StringVar(&accessPoint, "access-point", "", "Inspect through an access point")
	return cmd
}

func skillsPullCmd() *cobra.Command {
	var outDir, accessPoint, version, digest string
	var force bool
	cmd := &cobra.Command{
		Use:   "pull <id> --out <dir> [--access-point <ap>] [--version <ver>] [--digest <sha256:...>] [--force]",
		Short: "Fetch a skill bundle, verify its canonical SHA-256 digest and write it to a directory",
		Example: `  aiplex skills pull go-review --access-point local --out ./skills/go-review
  aiplex skills pull go-review --version 1.0.0 --out ./skills/go-review -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(outDir) == "" {
				return usageError("--out <dir> is required")
			}
			if _, err := preflightSkillPullDestination(outDir, force); err != nil {
				return err
			}
			bundle, err := newClient().GetSharedSkillBundle(cmd.Context(), args[0], aiplex.GetSkillBundleOptions{
				AccessPoint: accessPoint,
				Version:     version,
				Digest:      digest,
			})
			if err != nil {
				return a2aErr("pull skill "+args[0], err)
			}
			if err := writeVerifiedSkillBundleWithOptions(outDir, bundle, digest, force); err != nil {
				return err
			}
			if spStructured(cmd, bundle) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Pulled skill %s@%s (%d file(s)) to %s\n  Digest:     %s (verified)\n  Trust tier: %s\n  Request ID: %s\n",
				bundle.ID, bundle.Version, len(bundle.Files), outDir, bundle.Digest, spDash(bundle.Trust.Tier), spDash(bundle.RequestID))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&outDir, "out", "", "Destination directory for verified bundle files (required)")
	fl.StringVar(&accessPoint, "access-point", "", "Pull through an access point (enforces trust & CEL rules)")
	fl.StringVar(&version, "version", "", "Immutable version to pull (default latest)")
	fl.StringVar(&digest, "digest", "", "Expected canonical sha256:... digest to verify")
	fl.BoolVar(&force, "force", false, "Replace an existing non-empty directory not created by 'aiplex skills pull'")
	_ = cmd.MarkFlagRequired("out")
	return cmd
}

func skillsPublishCmd() *cobra.Command {
	var (
		dir, version, notes, desc, accessPoint string
		revision                               uint64
	)
	cmd := &cobra.Command{
		Use:     "publish <id> --dir <bundle-dir> --version <ver>",
		Short:   "Publish a new immutable version of an existing shared skill",
		Example: "  aiplex skills publish go-review --dir ./skills/go-review --version 1.1.0",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(dir) == "" {
				return usageError("--dir <bundle-dir> is required")
			}
			files, err := readSkillBundleDir(dir)
			if err != nil {
				return err
			}
			in := aiplex.PublishSharedSkillVersionInput{
				AccessPoint:      accessPoint,
				ExpectedRevision: revision,
				Version:          version,
				Notes:            notes,
				Files:            files,
			}
			if cmd.Flags().Changed("description") {
				in.Description = &desc
			}
			res, err := newClient().PublishSharedSkillVersion(cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr("publish skill version", err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			ver, dig := res.LatestVersion, res.LatestDigest
			if res.PublishedVersion != nil {
				ver, dig = res.PublishedVersion.Version, res.PublishedVersion.Digest
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Published %s@%s (digest %s, tier %s)\n", res.ID, ver, dig, spDash(res.Trust.Tier))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&dir, "dir", "", "Directory containing SKILL.md and bundle files (required)")
	fl.StringVar(&version, "version", "", "New immutable version label (required)")
	fl.StringVar(&notes, "notes", "", "Release notes for this version")
	fl.StringVar(&desc, "description", "", "Updated skill description")
	fl.Uint64Var(&revision, "revision", 0, "Expected current revision (If-Match)")
	fl.StringVar(&accessPoint, "access-point", "", "Publish through an access point")
	_ = cmd.MarkFlagRequired("dir")
	_ = cmd.MarkFlagRequired("version")
	return cmd
}

func skillsShareCmd() *cobra.Command {
	var (
		visibility, ownerGroup, ownerPrincipal, accessPoint string
		grants                                              []string
		clearGrants                                         bool
		revision                                            uint64
	)
	cmd := &cobra.Command{
		Use:   "share <id> [--visibility private|shared|tenant] [--grant <kind>:<subject>:<verbs> ...]",
		Short: "Update visibility, grants or ownership on a shared skill",
		Example: `  aiplex skills share go-review --visibility shared --grant group:eng-platform:read,use
  aiplex skills share go-review --visibility tenant --clear-grants`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(grants) > 0 && clearGrants {
				return usageError("use --grant or --clear-grants, not both")
			}
			vis, err := parseShareVisibility(visibility)
			if err != nil {
				return err
			}
			parsedGrants, err := parseShareGrants(grants)
			if err != nil {
				return err
			}
			c := newClient()
			current, err := c.GetSharedSkill(cmd.Context(), args[0], accessPoint)
			if err != nil {
				return a2aErr("read skill", err)
			}
			if vis == "" {
				vis = current.Visibility
			}
			nextGrants := current.Grants
			if clearGrants {
				nextGrants = []aiplex.ResourceGrant{}
			} else if len(parsedGrants) > 0 {
				nextGrants = parsedGrants
			}
			rev := revision
			if rev == 0 {
				rev = current.Revision
			}
			in := aiplex.UpdateSharesInput{
				AccessPoint:      accessPoint,
				ExpectedRevision: rev,
				Visibility:       vis,
				Grants:           nextGrants,
			}
			if ownerGroup != "" || ownerPrincipal != "" {
				owner := current.Owner
				if ownerGroup != "" {
					owner.Group = ownerGroup
				}
				if ownerPrincipal != "" {
					owner.PrincipalID = ownerPrincipal
				}
				in.Owner = &owner
			}
			updated, err := c.UpdateSharedSkillShares(cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr("share skill", err)
			}
			if spStructured(cmd, updated) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Updated sharing on %s (revision %d): visibility=%s grants=%d owner=%s\n",
				updated.ID, updated.Revision, updated.Visibility, len(updated.Grants), formatResourceOwner(updated.Owner))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&visibility, "visibility", "", "Visibility: private, shared or tenant")
	fl.StringArrayVar(&grants, "grant", nil, "Replace grants with <kind>:<subject>:<verbs> (repeatable)")
	fl.BoolVar(&clearGrants, "clear-grants", false, "Remove all explicit grants")
	fl.StringVar(&ownerGroup, "owner-group", "", "Set owning workforce group")
	fl.StringVar(&ownerPrincipal, "owner-principal", "", "Transfer owning principal ID (admins or current owner)")
	fl.Uint64Var(&revision, "revision", 0, "Expected revision (defaults to current revision)")
	fl.StringVar(&accessPoint, "access-point", "", "Update through an access point")
	return cmd
}

func skillsForkCmd() *cobra.Command {
	var sourceVer, version, name, desc, visibility, ownerGroup, accessPoint string
	cmd := &cobra.Command{
		Use:     "fork <source-id> <new-id>",
		Short:   "Fork an authorized skill version into your ownership with lineage provenance",
		Example: "  aiplex skills fork go-review my-go-review --visibility private",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			vis, err := parseShareVisibility(visibility)
			if err != nil {
				return err
			}
			in := aiplex.ForkResourceInput{
				AccessPoint:    accessPoint,
				NewID:          args[1],
				NewName:        name,
				Description:    desc,
				SourceVersion:  sourceVer,
				InitialVersion: version,
				Visibility:     vis,
			}
			if ownerGroup != "" {
				in.Owner.Group = ownerGroup
			}
			forked, err := newClient().ForkSharedSkill(cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr("fork skill", err)
			}
			if spStructured(cmd, forked) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Forked %s -> %s@%s (digest %s, tier %s)\n",
				args[0], forked.ID, forked.LatestVersion, forked.LatestDigest, spDash(forked.Trust.Tier))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&sourceVer, "source-version", "", "Source version to fork (default latest)")
	fl.StringVar(&version, "version", "", "Initial version on the fork (default 1.0.0)")
	fl.StringVar(&name, "name", "", "Name for the forked skill")
	fl.StringVar(&desc, "description", "", "Description override for the forked skill")
	fl.StringVar(&visibility, "visibility", "", "Visibility on the fork: private (default), shared or tenant")
	fl.StringVar(&ownerGroup, "owner-group", "", "Owning workforce group for the fork")
	fl.StringVar(&accessPoint, "access-point", "", "Fork through an access point")
	return cmd
}

func skillsTrustCmd() *cobra.Command {
	var version, digest, accessPoint string
	cmd := &cobra.Command{
		Use:     "trust <id>",
		Short:   "Show the earned trust tier, Wilson lower bound and telemetry breakdown for a skill",
		Example: "  aiplex skills trust go-review\n  aiplex skills trust go-review --version 1.0.0 -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			summary, err := newClient().GetSharedSkillTrust(cmd.Context(), args[0], aiplex.TrustTargetQuery{
				AccessPoint: accessPoint,
				Version:     version,
				Digest:      digest,
			})
			if err != nil {
				return a2aErr("get skill trust", err)
			}
			if spStructured(cmd, summary) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Trust for skill %s:\n", args[0])
			writeTrustSummary(cmd.OutOrStdout(), "  ", *summary)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&version, "version", "", "Inspect trust for a specific version")
	fl.StringVar(&digest, "digest", "", "Inspect trust for a specific sha256:... digest")
	fl.StringVar(&accessPoint, "access-point", "", "Inspect through an access point")
	return cmd
}

func skillsAttestCmd() *cobra.Command {
	var version, digest, notes string
	var revoke bool
	cmd := &cobra.Command{
		Use:   "attest <id> [--version <ver>] [--notes <text>] [--revoke]",
		Short: "Attest a skill version to the verified trust tier or revoke an attestation (admins)",
		Example: `  aiplex skills attest go-review --version 1.0.0 --notes 'Reviewed by security'
  aiplex skills attest go-review --version 1.0.0 --revoke`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			if revoke {
				summary, err := c.RevokeSharedSkillAttestation(cmd.Context(), args[0], aiplex.TrustTargetQuery{
					Version: version,
					Digest:  digest,
				})
				if err != nil {
					return a2aErr("revoke skill attestation", err)
				}
				if spStructured(cmd, summary) {
					return nil
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Revoked attestation on skill %s (current tier: %s)\n", args[0], spDash(summary.Tier))
				return nil
			}
			res, err := c.AttestSharedSkill(cmd.Context(), args[0], aiplex.TrustGovernanceInput{
				Version: version,
				Digest:  digest,
				Notes:   notes,
			})
			if err != nil {
				return a2aErr("attest skill", err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Attested skill %s (%s) -> tier %s\n", args[0], res.Trust.Digest, spDash(res.Trust.Tier))
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&version, "version", "", "Skill version to attest or revoke (default latest)")
	fl.StringVar(&digest, "digest", "", "Exact sha256:... digest to attest or revoke")
	fl.StringVar(&notes, "notes", "", "Audit notes for the attestation")
	fl.BoolVar(&revoke, "revoke", false, "Revoke an existing attestation")
	return cmd
}

type quarantineCall func(*aiplex.Client, context.Context, string, aiplex.TrustGovernanceInput) (*aiplex.TrustQuarantineResult, error)

// quarantineCmd is the quarantine command of a kind of resource, below the command parent.
// versions says whether the kind has versions to choose from.
func quarantineCmd(kind, parent, example string, versions bool, start, end quarantineCall) *cobra.Command {
	var in aiplex.TrustGovernanceInput
	var clear bool
	cmd := &cobra.Command{
		Use:   "quarantine <id> [--reason <text>] [--clear]",
		Short: "Refuse all calls until the quarantine is cleared (operators)",
		Example: fmt.Sprintf(`  aiplex %[1]s quarantine %[2]s --reason 'Unexpected tool calls'
  aiplex %[1]s quarantine %[2]s --clear --reason 'Reviewed'`, parent, example),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			call, doing := start, "quarantine "
			if clear {
				call, doing = end, "clear the quarantine of "
			}
			res, err := call(newClient(), cmd.Context(), args[0], in)
			if err != nil {
				return a2aErr(doing+kind, err)
			}
			if spStructured(cmd, res) {
				return nil
			}
			if clear {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "Cleared quarantine on %s %s (current tier: %s)\n", kind, args[0], spDash(res.Trust.Tier))
			} else {
				which := ""
				if versions {
					which = fmt.Sprintf(" (%s)", cmp.Or(res.Quarantine.Digest, "all versions"))
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "Quarantined %s %s%s: %s\n", kind, args[0], which, spDash(res.Quarantine.Reason))
			}
			return err
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&in.Reason, "reason", "", "Reason recorded with the quarantine")
	fl.BoolVar(&clear, "clear", false, "Clear the quarantine, whether an operator or negative feedback caused it")
	if versions {
		fl.StringVar(&in.Version, "version", "", "Version to quarantine or clear (default latest)")
		fl.StringVar(&in.Digest, "digest", "", "Exact sha256:... digest to quarantine or clear")
		fl.BoolVar(&in.AllVersions, "all-versions", false, "Quarantine all versions, or clear all")
	}
	return cmd
}
