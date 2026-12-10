package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func memoryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "memory",
		Aliases: []string{"mem", "memplex"},
		Short:   "Manage governed MemPlex namespaces, entries, and search",
		Long: `Manage durable, ACL-governed MemPlex memory namespaces and entries.

Namespaces enforce sharing visibility (private, shared, tenant), bounded
entry/value/TTL quotas, optimistic-concurrency revisions (If-Match), and
pre-write secret/PII hooks.`,
		Example: `  aiplex memory namespaces list
  aiplex memory namespaces create team-notes --visibility tenant
  aiplex memory entries put team-notes runbook/deploy --text "Use canary ring first"
  aiplex memory entries get team-notes runbook/deploy
  aiplex memory search team-notes --query "canary ring"`,
		Annotations: map[string]string{"kind": "memory-namespace"},
	}
	cmd.AddCommand(memoryNamespacesCmd(), memoryEntriesCmd(), memorySearchCmd())
	return cmd
}

func memoryNamespacesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "namespaces",
		Aliases: []string{"ns"},
		Short:   "Manage MemPlex namespaces and sharing ACLs",
		Example: "  aiplex memory namespaces list\n  aiplex memory namespaces create team-notes --visibility tenant",
	}
	cmd.AddCommand(
		memoryNamespacesListCmd(),
		memoryNamespacesCreateCmd(),
		memoryNamespacesGetCmd(),
		memoryNamespacesUpdateCmd(),
		memoryNamespacesShareCmd(),
		memoryNamespacesDeleteCmd(),
	)
	return cmd
}

func memoryNamespacesListCmd() *cobra.Command {
	var (
		ownerPrincipal, ownerGroup, visibility, query string
		tags                                          []string
	)
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List MemPlex namespaces visible to the caller",
		Example: "  aiplex memory namespaces list\n  aiplex memory namespaces list --visibility tenant -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			tagMap, err := parseExactLabelFlags(tags)
			if err != nil {
				return usageError(strings.ReplaceAll(err.Error(), "--label", "--tag"))
			}
			list, err := newClient().ListMemoryNamespaces(cmd.Context(), &aiplex.ListMemoryNamespacesOptions{
				OwnerPrincipalID: strings.TrimSpace(ownerPrincipal),
				OwnerGroup:       strings.TrimSpace(ownerGroup),
				Visibility:       strings.TrimSpace(visibility),
				Tags:             tagMap,
				Query:            strings.TrimSpace(query),
			})
			if err != nil {
				return fmt.Errorf("list memory namespaces: %w", err)
			}
			if list == nil {
				list = []aiplex.MemoryNamespace{}
			}
			if spStructured(cmd, map[string]any{"namespaces": list}) {
				return nil
			}
			renderMemoryNamespacesTable(cmd.OutOrStdout(), list)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&ownerPrincipal, "owner-principal", "", "Filter by owner principal ID")
	fl.StringVar(&ownerGroup, "owner-group", "", "Filter by owner group")
	fl.StringVar(&visibility, "visibility", "", "Filter by visibility: private, shared, or tenant")
	fl.StringSliceVar(&tags, "tag", nil, "Filter by tag in key=value form, repeatable")
	fl.StringVar(&query, "query", "", "Substring search across namespace ID, display name, and description")
	return cmd
}

func renderMemoryNamespacesTable(out io.Writer, list []aiplex.MemoryNamespace) {
	if len(list) == 0 {
		_, _ = fmt.Fprintln(out, "No MemPlex namespaces match.")
		return
	}
	t := newTable(
		keyCol("ID"),
		col("VISIBILITY"),
		col("MAX ENTRIES"),
		col("MAX BYTES"),
		col("MAX TTL"),
		col("HOOKS"),
		col("REVISION"),
		wideCol("OWNER"),
		wideCol("DESCRIPTION"),
	)
	for _, ns := range list {
		hooks := spUnknown
		if ns.EnableHooks != nil {
			hooks = fmt.Sprintf("%t", *ns.EnableHooks)
		}
		owner := spDash(ns.Owner.PrincipalID)
		if ns.Owner.Group != "" {
			owner = "group:" + ns.Owner.Group
		}
		t.add(
			ns.ID,
			string(ns.Visibility),
			fmt.Sprintf("%d", ns.MaxEntries),
			fmt.Sprintf("%d", ns.MaxValueBytes),
			fmt.Sprintf("%ds", ns.MaxTTLSeconds),
			hooks,
			fmt.Sprintf("%d", ns.Revision),
			owner,
			spDash(ns.Description),
		)
	}
	t.render(out)
	_, _ = fmt.Fprintf(out, "\n%d memory namespace(s)\n", len(list))
}

func memoryNamespacesCreateCmd() *cobra.Command {
	var (
		displayName, description, visibility, ownerPrincipal, ownerGroup string
		maxEntries, maxValueBytes, defaultTTL, maxTTL                    int
		tags, grants                                                     []string
		enableHooks                                                      bool
	)
	cmd := &cobra.Command{
		Use:     "create <id>",
		Short:   "Create a MemPlex namespace",
		Example: "  aiplex memory namespaces create team-notes --visibility tenant --display-name \"Team Notes\"",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tagMap, err := parseExactLabelFlags(tags)
			if err != nil {
				return usageError(strings.ReplaceAll(err.Error(), "--label", "--tag"))
			}
			parsedGrants, err := parseMemoryGrantFlags(grants)
			if err != nil {
				return usageError(err.Error())
			}
			req := aiplex.CreateMemoryNamespaceRequest{
				ID:                strings.TrimSpace(args[0]),
				DisplayName:       strings.TrimSpace(displayName),
				Description:       strings.TrimSpace(description),
				Visibility:        sharing.Visibility(strings.TrimSpace(visibility)),
				Owner:             sharing.Owner{PrincipalID: strings.TrimSpace(ownerPrincipal), Group: strings.TrimSpace(ownerGroup)},
				Grants:            parsedGrants,
				MaxEntries:        maxEntries,
				MaxValueBytes:     maxValueBytes,
				DefaultTTLSeconds: defaultTTL,
				MaxTTLSeconds:     maxTTL,
				Tags:              tagMap,
			}
			if cmd.Flags().Changed("enable-hooks") {
				v := enableHooks
				req.EnableHooks = &v
			}
			created, err := newClient().CreateMemoryNamespace(cmd.Context(), req)
			if err != nil {
				return fmt.Errorf("create memory namespace: %w", err)
			}
			if spStructured(cmd, created) {
				return nil
			}
			renderMemoryNamespaceDetail(cmd.OutOrStdout(), created)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&displayName, "display-name", "", "Human-readable display name")
	fl.StringVar(&description, "description", "", "Namespace description")
	fl.StringVar(&visibility, "visibility", string(sharing.VisibilityPrivate), "Visibility: private, shared, or tenant")
	fl.StringVar(&ownerPrincipal, "owner-principal", "", "Owner principal override")
	fl.StringVar(&ownerGroup, "owner-group", "", "Owner group override")
	fl.StringSliceVar(&grants, "grant", nil, "Sharing grant in kind:subject=verb1,verb2 form, repeatable")
	fl.IntVar(&maxEntries, "max-entries", 0, "Maximum entries quota")
	fl.IntVar(&maxValueBytes, "max-value-bytes", 0, "Maximum value/text size in bytes")
	fl.IntVar(&defaultTTL, "default-ttl-seconds", 0, "Default entry TTL in seconds")
	fl.IntVar(&maxTTL, "max-ttl-seconds", 0, "Maximum entry TTL in seconds")
	fl.StringSliceVar(&tags, "tag", nil, "Tag in key=value form, repeatable")
	fl.BoolVar(&enableHooks, "enable-hooks", true, "Run secret/PII redaction hooks before storing entries")
	return cmd
}

func memoryNamespacesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Inspect a MemPlex namespace",
		Example: "  aiplex memory namespaces get team-notes",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ns, err := newClient().GetMemoryNamespace(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get memory namespace: %w", err)
			}
			if spStructured(cmd, ns) {
				return nil
			}
			renderMemoryNamespaceDetail(cmd.OutOrStdout(), ns)
			return nil
		},
	}
}

func memoryNamespacesUpdateCmd() *cobra.Command {
	var (
		displayName, description                      string
		maxEntries, maxValueBytes, defaultTTL, maxTTL int
		tags                                          []string
		clearTags, enableHooks                        bool
		revision                                      uint64
	)
	cmd := &cobra.Command{
		Use:     "update <id>",
		Short:   "Update MemPlex namespace metadata or quotas",
		Example: "  aiplex memory namespaces update team-notes --max-entries 500 --revision 1",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fl := cmd.Flags()
			var req aiplex.UpdateMemoryNamespaceInput
			if fl.Changed("display-name") {
				req.DisplayName = &displayName
			}
			if fl.Changed("description") {
				req.Description = &description
			}
			if fl.Changed("max-entries") {
				req.MaxEntries = &maxEntries
			}
			if fl.Changed("max-value-bytes") {
				req.MaxValueBytes = &maxValueBytes
			}
			if fl.Changed("default-ttl-seconds") {
				req.DefaultTTLSeconds = &defaultTTL
			}
			if fl.Changed("max-ttl-seconds") {
				req.MaxTTLSeconds = &maxTTL
			}
			if fl.Changed("tag") {
				tagMap, err := parseExactLabelFlags(tags)
				if err != nil {
					return usageError(strings.ReplaceAll(err.Error(), "--label", "--tag"))
				}
				req.Tags = tagMap
			}
			if clearTags {
				req.ClearTags = true
			}
			if fl.Changed("enable-hooks") {
				req.EnableHooks = &enableHooks
			}
			req.ExpectedRevision = revision
			updated, err := newClient().UpdateMemoryNamespace(cmd.Context(), args[0], req, revision)
			if err != nil {
				return fmt.Errorf("update memory namespace: %w", err)
			}
			if spStructured(cmd, updated) {
				return nil
			}
			renderMemoryNamespaceDetail(cmd.OutOrStdout(), updated)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&displayName, "display-name", "", "Updated display name")
	fl.StringVar(&description, "description", "", "Updated description")
	fl.IntVar(&maxEntries, "max-entries", 0, "Updated maximum entries")
	fl.IntVar(&maxValueBytes, "max-value-bytes", 0, "Updated maximum value bytes")
	fl.IntVar(&defaultTTL, "default-ttl-seconds", 0, "Updated default TTL in seconds")
	fl.IntVar(&maxTTL, "max-ttl-seconds", 0, "Updated maximum TTL in seconds")
	fl.StringSliceVar(&tags, "tag", nil, "Replacement tag in key=value form, repeatable")
	fl.BoolVar(&clearTags, "clear-tags", false, "Remove all tags")
	fl.BoolVar(&enableHooks, "enable-hooks", true, "Enable pre-write secret/PII hooks")
	fl.Uint64Var(&revision, "revision", 0, "Expected current revision for optimistic concurrency")
	return cmd
}

func memoryNamespacesShareCmd() *cobra.Command {
	var (
		visibility, ownerPrincipal, ownerGroup string
		grants                                 []string
		revision                               uint64
	)
	cmd := &cobra.Command{
		Use:     "share <id>",
		Short:   "Update visibility and sharing grants on a MemPlex namespace",
		Example: "  aiplex memory namespaces share team-notes --visibility shared --grant group:eng=read,use",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			vis := strings.TrimSpace(visibility)
			if vis == "" {
				return usageError("--visibility is required (private, shared, or tenant)")
			}
			parsedGrants, err := parseMemoryGrantFlags(grants)
			if err != nil {
				return usageError(err.Error())
			}
			req := aiplex.UpdateMemorySharesRequest{
				ExpectedRevision: revision,
				Visibility:       sharing.Visibility(vis),
				Grants:           parsedGrants,
			}
			if cmd.Flags().Changed("owner-principal") || cmd.Flags().Changed("owner-group") {
				req.Owner = &sharing.Owner{
					PrincipalID: strings.TrimSpace(ownerPrincipal),
					Group:       strings.TrimSpace(ownerGroup),
				}
			}
			updated, err := newClient().UpdateMemoryNamespaceShares(cmd.Context(), args[0], req, revision)
			if err != nil {
				return fmt.Errorf("share memory namespace: %w", err)
			}
			if spStructured(cmd, updated) {
				return nil
			}
			renderMemoryNamespaceDetail(cmd.OutOrStdout(), updated)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&visibility, "visibility", "", "Visibility: private, shared, or tenant (required)")
	fl.StringSliceVar(&grants, "grant", nil, "Grant in kind:subject=verb1,verb2 form (e.g. group:eng=read,use)")
	fl.StringVar(&ownerPrincipal, "owner-principal", "", "Updated owner principal ID")
	fl.StringVar(&ownerGroup, "owner-group", "", "Updated owner group")
	fl.Uint64Var(&revision, "revision", 0, "Expected current revision")
	return cmd
}

func memoryNamespacesDeleteCmd() *cobra.Command {
	var revision uint64
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete a MemPlex namespace",
		Example: "  aiplex memory namespaces delete team-notes --revision 1",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := newClient().DeleteMemoryNamespace(cmd.Context(), args[0], revision); err != nil {
				return fmt.Errorf("delete memory namespace: %w", err)
			}
			if spStructured(cmd, map[string]any{"deleted": true, "id": args[0]}) {
				return nil
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted memory namespace %s.\n", args[0])
			return nil
		},
	}
	cmd.Flags().Uint64Var(&revision, "revision", 0, "Expected current revision")
	return cmd
}

func memoryEntriesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "entries",
		Aliases: []string{"entry"},
		Short:   "Read, write, list, and delete MemPlex entries",
		Example: "  aiplex memory entries list team-notes\n  aiplex memory entries put team-notes runbook/deploy --text \"Use canary ring\"",
	}
	cmd.AddCommand(
		memoryEntriesListCmd(),
		memoryEntriesGetCmd(),
		memoryEntriesPutCmd(),
		memoryEntriesDeleteCmd(),
	)
	return cmd
}

func memoryEntriesListCmd() *cobra.Command {
	var (
		prefix, tag, cursor string
		tags                []string
		limit               int
	)
	cmd := &cobra.Command{
		Use:     "list <namespace>",
		Short:   "List live entries in a MemPlex namespace",
		Example: "  aiplex memory entries list team-notes --prefix runbook/",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tagMap, err := parseExactLabelFlags(tags)
			if err != nil {
				return usageError(strings.ReplaceAll(err.Error(), "--label", "--tags"))
			}
			page, err := newClient().ListMemoryEntries(cmd.Context(), args[0], &aiplex.ListMemoryEntriesOptions{
				Prefix: strings.TrimSpace(prefix),
				Tag:    strings.TrimSpace(tag),
				Tags:   tagMap,
				Limit:  limit,
				Cursor: strings.TrimSpace(cursor),
			})
			if err != nil {
				return fmt.Errorf("list memory entries: %w", err)
			}
			if spStructured(cmd, page) {
				return nil
			}
			out := cmd.OutOrStdout()
			if len(page.Entries) == 0 {
				_, _ = fmt.Fprintln(out, "No live memory entries match.")
				return nil
			}
			t := newTable(keyCol("KEY"), col("REV"), col("WRITER"), col("EXPIRES"), wideCol("TEXT"))
			for _, e := range page.Entries {
				exp := spDash("")
				if e.ExpiresAt != nil {
					exp = runsTime(*e.ExpiresAt)
				}
				t.add(e.Key, fmt.Sprintf("%d", e.Revision), spDash(e.WrittenByPrincipal), exp, spDash(truncateRule(e.Text, 80)))
			}
			t.render(out)
			if page.NextCursor != "" {
				_, _ = fmt.Fprintf(out, "\nContinue with --cursor %s\n", page.NextCursor)
			}
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&prefix, "prefix", "", "Filter by key prefix")
	fl.StringVar(&tag, "tag", "", "Filter by tag presence or key=value")
	fl.StringSliceVar(&tags, "tags", nil, "Filter by key=value tag pairs, repeatable")
	fl.IntVar(&limit, "limit", 0, "Page size (1 to 1000)")
	fl.StringVar(&cursor, "cursor", "", "Pagination cursor")
	return cmd
}

func memoryEntriesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <namespace> <key>",
		Short:   "Get a single memory entry by namespace and key",
		Example: "  aiplex memory entries get team-notes runbook/deploy",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			entry, err := newClient().GetMemoryEntry(cmd.Context(), args[0], args[1])
			if err != nil {
				return fmt.Errorf("get memory entry: %w", err)
			}
			if spStructured(cmd, entry) {
				return nil
			}
			renderMemoryEntryDetail(cmd.OutOrStdout(), entry)
			return nil
		},
	}
}

func memoryEntriesPutCmd() *cobra.Command {
	var (
		text, valueJSON, expiresRaw string
		tags                        []string
		ttlSeconds                  int
		revision                    uint64
	)
	cmd := &cobra.Command{
		Use:     "put <namespace> <key>",
		Short:   "Create or update a MemPlex entry",
		Example: "  aiplex memory entries put team-notes runbook/deploy --text \"Roll out via canary\"",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			tagMap, err := parseExactLabelFlags(tags)
			if err != nil {
				return usageError(strings.ReplaceAll(err.Error(), "--label", "--tag"))
			}
			req := aiplex.PutMemoryEntryRequest{
				Text:       text,
				Tags:       tagMap,
				TTLSeconds: ttlSeconds,
			}
			if strings.TrimSpace(valueJSON) != "" {
				if !json.Valid([]byte(valueJSON)) {
					return usageError("--value-json must be valid JSON")
				}
				req.Value = json.RawMessage(valueJSON)
			}
			if strings.TrimSpace(expiresRaw) != "" {
				t, err := time.Parse(time.RFC3339, strings.TrimSpace(expiresRaw))
				if err != nil {
					return usageError(fmt.Sprintf("--expires must be RFC3339: %v", err))
				}
				req.ExpiresAt = &t
			}
			if cmd.Flags().Changed("revision") {
				req.ExpectedRevision = &revision
			}
			entry, err := newClient().PutMemoryEntry(cmd.Context(), args[0], args[1], req, revision)
			if err != nil {
				return fmt.Errorf("put memory entry: %w", err)
			}
			if spStructured(cmd, entry) {
				return nil
			}
			renderMemoryEntryDetail(cmd.OutOrStdout(), entry)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&text, "text", "", "Plaintext memory content (subject to pre-write hooks)")
	fl.StringVar(&valueJSON, "value-json", "", "Structured JSON value payload")
	fl.StringSliceVar(&tags, "tag", nil, "Entry tag in key=value form, repeatable")
	fl.IntVar(&ttlSeconds, "ttl-seconds", 0, "Entry TTL in seconds")
	fl.StringVar(&expiresRaw, "expires", "", "Explicit RFC3339 expiration timestamp")
	fl.Uint64Var(&revision, "revision", 0, "Expected current entry revision")
	return cmd
}

func memoryEntriesDeleteCmd() *cobra.Command {
	var revision uint64
	cmd := &cobra.Command{
		Use:     "delete <namespace> <key>",
		Short:   "Delete a MemPlex entry",
		Example: "  aiplex memory entries delete team-notes runbook/deploy",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := newClient().DeleteMemoryEntry(cmd.Context(), args[0], args[1], revision); err != nil {
				return fmt.Errorf("delete memory entry: %w", err)
			}
			if spStructured(cmd, map[string]any{"deleted": true, "namespace": args[0], "key": args[1]}) {
				return nil
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted %s/%s.\n", args[0], args[1])
			return nil
		},
	}
	cmd.Flags().Uint64Var(&revision, "revision", 0, "Expected current revision")
	return cmd
}

func memorySearchCmd() *cobra.Command {
	var (
		query, prefix, tag string
		tags               []string
		limit              int
	)
	cmd := &cobra.Command{
		Use:     "search <namespace>",
		Short:   "Search entries in a MemPlex namespace",
		Example: "  aiplex memory search team-notes --query \"canary\" --limit 10",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			tagMap, err := parseExactLabelFlags(tags)
			if err != nil {
				return usageError(strings.ReplaceAll(err.Error(), "--label", "--tags"))
			}
			hits, err := newClient().SearchMemory(cmd.Context(), args[0], aiplex.SearchMemoryRequest{
				Query:  query,
				Prefix: strings.TrimSpace(prefix),
				Tag:    strings.TrimSpace(tag),
				Tags:   tagMap,
				Limit:  limit,
			})
			if err != nil {
				return fmt.Errorf("search memory: %w", err)
			}
			if hits == nil {
				hits = []aiplex.MemorySearchResult{}
			}
			if spStructured(cmd, map[string]any{"results": hits}) {
				return nil
			}
			out := cmd.OutOrStdout()
			if len(hits) == 0 {
				_, _ = fmt.Fprintln(out, "No matching memory entries.")
				return nil
			}
			t := newTable(col("SCORE"), keyCol("KEY"), col("REV"), wideCol("TEXT"))
			for _, h := range hits {
				var key, rev, txt string
				if h.Entry != nil {
					key = h.Entry.Key
					rev = fmt.Sprintf("%d", h.Entry.Revision)
					txt = truncateRule(h.Entry.Text, 80)
				}
				t.add(fmt.Sprintf("%.3f", h.Score), spDash(key), spDash(rev), spDash(txt))
			}
			t.render(out)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&query, "query", "", "Search query text")
	fl.StringVar(&prefix, "prefix", "", "Filter results by key prefix")
	fl.StringVar(&tag, "tag", "", "Filter results by tag")
	fl.StringSliceVar(&tags, "tags", nil, "Filter results by key=value tags")
	fl.IntVar(&limit, "limit", 0, "Maximum results to return")
	return cmd
}

func renderMemoryNamespaceDetail(out io.Writer, ns *aiplex.MemoryNamespace) {
	if ns == nil {
		return
	}
	hooks := spUnknown
	if ns.EnableHooks != nil {
		hooks = fmt.Sprintf("%t", *ns.EnableHooks)
	}
	_, _ = fmt.Fprintf(out, "ID:           %s\n", ns.ID)
	_, _ = fmt.Fprintf(out, "Display Name: %s\n", spDash(ns.DisplayName))
	_, _ = fmt.Fprintf(out, "Visibility:   %s\n", ns.Visibility)
	_, _ = fmt.Fprintf(out, "Owner:        %s (group=%s agent=%s)\n", spDash(ns.Owner.PrincipalID), spDash(ns.Owner.Group), spDash(ns.Owner.AgentID))
	_, _ = fmt.Fprintf(out, "Quotas:       max_entries=%d max_value_bytes=%d default_ttl=%ds max_ttl=%ds\n",
		ns.MaxEntries, ns.MaxValueBytes, ns.DefaultTTLSeconds, ns.MaxTTLSeconds)
	_, _ = fmt.Fprintf(out, "Hooks:        %s\n", hooks)
	_, _ = fmt.Fprintf(out, "Revision:     %d\n", ns.Revision)
	if ns.Description != "" {
		_, _ = fmt.Fprintf(out, "Description:  %s\n", ns.Description)
	}
}

func renderMemoryEntryDetail(out io.Writer, e *aiplex.MemoryEntry) {
	if e == nil {
		return
	}
	_, _ = fmt.Fprintf(out, "Namespace: %s\n", spDash(e.Namespace))
	_, _ = fmt.Fprintf(out, "Key:       %s\n", e.Key)
	_, _ = fmt.Fprintf(out, "Revision:  %d\n", e.Revision)
	_, _ = fmt.Fprintf(out, "Digest:    %s\n", spDash(e.ContentDigest))
	if e.WrittenByPrincipal != "" || e.WrittenByActor != "" {
		_, _ = fmt.Fprintf(out, "Writer:    principal=%s actor=%s kind=%s\n",
			spDash(e.WrittenByPrincipal), spDash(e.WrittenByActor), spDash(e.WrittenByKind))
	}
	if e.ExpiresAt != nil {
		_, _ = fmt.Fprintf(out, "Expires:   %s\n", runsTime(*e.ExpiresAt))
	}
	if e.Text != "" {
		_, _ = fmt.Fprintf(out, "Text:\n%s\n", e.Text)
	}
	if len(e.Value) > 0 {
		_, _ = fmt.Fprintf(out, "Value:\n%s\n", string(e.Value))
	}
}

func parseMemoryGrantFlags(flags []string) ([]sharing.Grant, error) {
	if len(flags) == 0 {
		return nil, nil
	}
	grants := make([]sharing.Grant, 0, len(flags))
	for _, raw := range flags {
		left, right, ok := strings.Cut(raw, "=")
		if !ok {
			return nil, fmt.Errorf("--grant %q must use kind:subject=verb1,verb2", raw)
		}
		kind, subject, ok := strings.Cut(left, ":")
		if !ok || strings.TrimSpace(kind) == "" || strings.TrimSpace(subject) == "" {
			return nil, fmt.Errorf("--grant %q must use kind:subject=verb1,verb2", raw)
		}
		var verbs []sharing.Verb
		for _, v := range strings.Split(right, ",") {
			v = strings.TrimSpace(v)
			if v != "" {
				verbs = append(verbs, sharing.Verb(v))
			}
		}
		if len(verbs) == 0 {
			return nil, fmt.Errorf("--grant %q must include at least one verb (read, use, manage)", raw)
		}
		grants = append(grants, sharing.Grant{
			SubjectKind: sharing.SubjectKind(strings.TrimSpace(kind)),
			Subject:     strings.TrimSpace(subject),
			Verbs:       verbs,
		})
	}
	return grants, nil
}
