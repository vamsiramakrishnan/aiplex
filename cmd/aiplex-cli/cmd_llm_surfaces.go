package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Model surfaces, provider descriptors, capacity and batches. Helpers carry
// the llmx prefix so they cannot collide with other files in package main.

const llmxUnknown = "unknown"

// llmxPrint writes v as JSON, or as YAML with the JSON field names.
func llmxPrint(v any) {
	if output != "yaml" {
		printJSON(v)
		return
	}
	raw, err := json.Marshal(v)
	if err != nil {
		printJSON(v)
		return
	}
	var generic any
	if json.Unmarshal(raw, &generic) != nil {
		printJSON(v)
		return
	}
	printYAML(generic)
}

func llmxMachine() bool { return output == "json" || output == "yaml" }

// llmxOperationCatalog returns the server's operations for a provider ("" is
// a Google Cloud surface).
type llmxOperationCatalog func(provider string) ([]aiplex.ModelOperation, error)

func llmxOperationIDList(ops []aiplex.ModelOperation) []string {
	ids := make([]string, 0, len(ops))
	for _, op := range ops {
		ids = append(ids, op.ID)
	}
	return ids
}

func llmxGoogleOperations() []aiplex.ModelOperation {
	all := modelapi.Operations()
	out := make([]aiplex.ModelOperation, 0, len(all))
	for _, op := range all {
		if !strings.HasPrefix(op.ID, "businessaicode.") {
			out = append(out, op)
		}
	}
	return out
}

// llmxExpandOperationIDs replaces operation IDs given as plain strings with
// the catalog's operation objects, so a surface file can say
// `operations: [openai.v1.chat-completions]` instead of copying each object.
func llmxExpandOperationIDs(generic map[string]any, catalog llmxOperationCatalog) error {
	surface, _ := generic["surface"].(map[string]any)
	if surface == nil || catalog == nil {
		return nil
	}
	ops, _ := surface["operations"].([]any)
	needs := false
	for _, op := range ops {
		if _, ok := op.(string); ok {
			needs = true
		}
	}
	if !needs {
		return nil
	}
	provider := ""
	if p, ok := surface["provider"].(map[string]any); ok {
		provider, _ = p["id"].(string)
	}
	known, err := catalog(provider)
	if err != nil {
		return fmt.Errorf("resolve operation IDs: %w", err)
	}
	byID := map[string]aiplex.ModelOperation{}
	for _, op := range known {
		byID[op.ID] = op
	}
	for i, op := range ops {
		id, ok := op.(string)
		if !ok {
			continue
		}
		resolved, found := byID[id]
		if !found {
			if provider != "" {
				return fmt.Errorf("operation %q is not in the %s catalog; list valid IDs with: aiplex llm providers %s", id, provider, provider)
			}
			protocol, _ := surface["protocol"].(string)
			if protocol == "google-businessaicode" || surface["business_ai_code"] != nil {
				valid := llmxOperationIDList(modelapi.BusinessAICodeOperations())
				return fmt.Errorf("operation %q is not in the google-businessaicode catalog; valid IDs: %s (or run: aiplex llm providers google-businessaicode)", id, strings.Join(valid, ", "))
			}
			valid := llmxOperationIDList(llmxGoogleOperations())
			if protocol != "" {
				return fmt.Errorf("operation %q is not in the google catalog (protocol %s); valid IDs: %s", id, protocol, strings.Join(valid, ", "))
			}
			return fmt.Errorf("operation %q is not in the google catalog; valid IDs: %s", id, strings.Join(valid, ", "))
		}
		raw, err := json.Marshal(resolved)
		if err != nil {
			return err
		}
		var object map[string]any
		if err := json.Unmarshal(raw, &object); err != nil {
			return err
		}
		ops[i] = object
	}
	surface["operations"] = ops
	return nil
}

// llmxClientCatalog resolves operation IDs from the server's catalog.
func llmxClientCatalog(ctx context.Context, c *aiplex.Client) llmxOperationCatalog {
	return func(provider string) ([]aiplex.ModelOperation, error) {
		if provider == "" {
			return c.ListGoogleModelOperations(ctx)
		}
		d, err := c.ListModelOperations(ctx, provider)
		if err != nil {
			return nil, err
		}
		return d.Operations, nil
	}
}

const maxYAMLNodes = 10_000

func decodeSingleYAMLDoc(raw []byte) (any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, fmt.Errorf("multiple YAML documents are not supported")
	} else if !errors.Is(err, io.EOF) {
		return nil, err
	}
	return yamlNodeToValue(&doc, 0)
}

func yamlNodeToValue(n *yaml.Node, depth int) (any, error) {
	visited := 0
	return yamlNodeToValueCounted(n, depth, &visited)
}

func yamlNodeToValueCounted(n *yaml.Node, depth int, visited *int) (any, error) {
	if n == nil || n.Kind == 0 {
		return nil, nil
	}
	*visited++
	if *visited > maxYAMLNodes {
		return nil, fmt.Errorf("YAML document exceeds maximum expanded node limit (%d)", maxYAMLNodes)
	}
	if depth > 64 {
		return nil, fmt.Errorf("YAML nesting or alias depth exceeds limit")
	}
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil, nil
		}
		return yamlNodeToValueCounted(n.Content[0], depth+1, visited)
	case yaml.AliasNode:
		return yamlNodeToValueCounted(n.Alias, depth+1, visited)
	case yaml.MappingNode:
		out := make(map[string]any, len(n.Content)/2)
		var merges []map[string]any
		sawMerge := false
		for i := 0; i+1 < len(n.Content); i += 2 {
			kNode, vNode := n.Content[i], n.Content[i+1]
			if kNode.Kind == yaml.ScalarNode && kNode.ShortTag() == "!!merge" {
				if sawMerge {
					return nil, fmt.Errorf("duplicate YAML merge key \"<<\"")
				}
				sawMerge = true
				val, err := yamlNodeToValueCounted(vNode, depth+1, visited)
				if err != nil {
					return nil, err
				}
				switch mv := val.(type) {
				case map[string]any:
					merges = append(merges, mv)
				case []any:
					for _, elem := range mv {
						em, ok := elem.(map[string]any)
						if !ok {
							return nil, fmt.Errorf("YAML merge sequence element must be a mapping")
						}
						merges = append(merges, em)
					}
				default:
					return nil, fmt.Errorf("YAML merge value must be a mapping or sequence of mappings")
				}
				continue
			}
			if kNode.Kind != yaml.ScalarNode {
				return nil, fmt.Errorf("YAML mapping key must be a scalar")
			}
			if kNode.ShortTag() != "!!str" {
				return nil, fmt.Errorf("YAML mapping key %q must be a string", kNode.Value)
			}
			if _, exists := out[kNode.Value]; exists {
				return nil, fmt.Errorf("duplicate YAML mapping key %q", kNode.Value)
			}
			val, err := yamlNodeToValueCounted(vNode, depth+1, visited)
			if err != nil {
				return nil, err
			}
			out[kNode.Value] = val
		}
		for _, m := range merges {
			for k, v := range m {
				if _, exists := out[k]; !exists {
					out[k] = v
				}
			}
		}
		return out, nil
	case yaml.SequenceNode:
		out := make([]any, len(n.Content))
		for i, elem := range n.Content {
			val, err := yamlNodeToValueCounted(elem, depth+1, visited)
			if err != nil {
				return nil, err
			}
			out[i] = val
		}
		return out, nil
	case yaml.ScalarNode:
		if n.ShortTag() == "!!timestamp" {
			return n.Value, nil
		}
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	default:
		return nil, fmt.Errorf("unsupported YAML node kind %v", n.Kind)
	}
}

func llmxParseWrapperRevision(v any) (uint64, bool) {
	switch n := v.(type) {
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case int64:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case uint64:
		return n, true
	case float64:
		if n < 0 || n > float64(math.MaxInt64) || math.Trunc(n) != n {
			return 0, false
		}
		return uint64(n), true
	default:
		return 0, false
	}
}

// llmxReadSpec reads a surface file in JSON or YAML. It accepts the bare spec
// or the record `llm surfaces get -o json` prints ({"id","revision","spec"}).
// Operations may be given as catalog IDs (strings), resolved through catalog.
func llmxReadSpec(r io.Reader, catalog ...llmxOperationCatalog) (aiplex.ModelSurfaceSpec, error) {
	spec, _, err := llmxReadSpecWithRevision(r, catalog...)
	return spec, err
}

func llmxReadSpecWithRevision(r io.Reader, catalog ...llmxOperationCatalog) (aiplex.ModelSurfaceSpec, uint64, error) {
	var spec aiplex.ModelSurfaceSpec
	raw, err := io.ReadAll(io.LimitReader(r, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return spec, 0, fmt.Errorf("surface file exceeds 1MiB")
	}
	decoded, err := decodeSingleYAMLDoc(raw)
	if err != nil {
		return spec, 0, fmt.Errorf("surface file is neither JSON nor YAML: %w", err)
	}
	if decoded == nil {
		return spec, 0, fmt.Errorf("surface file is empty")
	}
	generic, ok := decoded.(map[string]any)
	if !ok {
		return spec, 0, fmt.Errorf("surface file is neither JSON nor YAML: expected a mapping")
	}
	var wrapperRevision uint64
	if inner, ok := generic["spec"].(map[string]any); ok && generic["surface"] == nil {
		if revVal, hasRev := generic["revision"]; hasRev && revVal != nil {
			rev, valid := llmxParseWrapperRevision(revVal)
			if !valid {
				return spec, 0, fmt.Errorf("surface file: invalid revision %v", revVal)
			}
			wrapperRevision = rev
		}
		generic = inner
	}
	if generic == nil {
		return spec, 0, fmt.Errorf("surface file is empty")
	}
	if len(catalog) == 1 {
		if err := llmxExpandOperationIDs(generic, catalog[0]); err != nil {
			return spec, 0, err
		}
	}
	encoded, err := json.Marshal(generic)
	if err != nil {
		return spec, 0, fmt.Errorf("surface file is not representable as JSON: %w", err)
	}
	if err := json.Unmarshal(encoded, &spec); err != nil {
		return spec, 0, fmt.Errorf("surface file: %w", err)
	}
	if spec.Surface.ID == "" {
		return spec, 0, fmt.Errorf("surface.id is required")
	}
	return spec, wrapperRevision, nil
}

func llmxAuthCell(s aiplex.ModelSurfaceSpec) string {
	switch {
	case s.Auth != nil && s.Auth.SecretRef != "":
		return "secret-ref:" + s.Auth.SecretRef
	case s.Auth != nil:
		return "auth:" + s.Auth.Type
	case s.IdentityRef != "":
		return "identity-ref:" + s.IdentityRef
	}
	return "—"
}

func llmxProviderCell(s aiplex.ModelSurfaceSpec) string {
	if s.Surface.Provider != nil {
		return s.Surface.Provider.ID
	}
	if s.Surface.Protocol == "google-businessaicode" || s.Surface.BusinessAICode != nil {
		return "google-businessaicode"
	}
	return "google"
}

func llmxSurfaceRows(records []aiplex.ModelSurfaceRecord) ([]string, [][]string) {
	rows := make([][]string, 0, len(records))
	for _, r := range records {
		capacity := "off"
		if r.Spec.CapacityPolicy != nil {
			capacity = "on"
		}
		rows = append(rows, []string{r.ID, llmxProviderCell(r.Spec), r.Spec.Surface.Protocol, strconv.Itoa(len(r.Spec.Surface.Operations)), strconv.Itoa(len(r.Spec.Surface.Models)), llmxAuthCell(r.Spec), capacity, strconv.FormatUint(r.Revision, 10)})
	}
	return []string{"ID", "PROVIDER", "PROTOCOL", "OPERATIONS", "MODELS", "AUTH (reference)", "CAPACITY POLICY", "REVISION"}, rows
}

func llmxSurfacesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "surfaces",
		Short: "Manage model surfaces (provider endpoints, operations, auth references)",
		Long: `A model surface binds a provider (OpenAI, Anthropic, Azure OpenAI, Bedrock,
OpenAI-compatible, Gemini Developer) or a Google Cloud endpoint to the operations
and models callers may use. Credentials are references (a secret reference or an
identity reference), never values. Surfaces are revisioned: replace and delete
check the revision so concurrent edits are never silently overwritten.`,
	}
	cmd.Annotations = map[string]string{"kind": "model surface"}
	cmd.Example = "  aiplex llm surfaces list\n  aiplex llm surfaces add openai --provider openai --models gpt-4o-mini --secret-ref openai-key"
	cmd.AddCommand(llmxSurfacesListCmd(), llmxSurfacesGetCmd(), llmxSurfacesCreateCmd(), llmxSurfacesApplyCmd(), llmxSurfacesDeleteCmd())
	registerLister("llm surfaces", func(ctx context.Context, c *aiplex.Client) ([]string, error) {
		return resourceIDs(ctx, c, aiplex.ModelSurfaces)
	})
	return cmd
}

func llmxSurfacesListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "List model surfaces", Example: "  aiplex llm surfaces list", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			records, err := newClient().ListModelSurfaces(cmd.Context())
			if err != nil {
				return fmt.Errorf("list surfaces: %w", err)
			}
			if llmxMachine() {
				if records == nil {
					records = []aiplex.ModelSurfaceRecord{}
				}
				llmxPrint(llmxRecordsJSON(records))
				return nil
			}
			if len(records) == 0 {
				fmt.Println("No model surfaces. Connect a provider with: aiplex llm surfaces add <id> --provider openai --models gpt-4o-mini --secret-ref <name>")
				return nil
			}
			headers, rows := llmxSurfaceRows(records)
			printTable(headers, rows)
			return nil
		},
	}
}

type llmxRecordJSON struct {
	ID       string                  `json:"id"`
	Revision uint64                  `json:"revision"`
	Spec     aiplex.ModelSurfaceSpec `json:"spec"`
}

func llmxRecordsJSON(records []aiplex.ModelSurfaceRecord) []llmxRecordJSON {
	out := make([]llmxRecordJSON, 0, len(records))
	for _, r := range records {
		out = append(out, llmxRecordJSON{r.ID, r.Revision, r.Spec})
	}
	return out
}

func llmxSurfacesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use: "get <id>", Short: "Show one surface and its revision (-o json or -o yaml for the full specification)", Example: "  aiplex llm surfaces get openai-prod\n  aiplex llm surfaces get openai-prod -o yaml > openai-prod.yaml", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r, err := newClient().GetModelSurface(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("get surface: %w", err)
			}
			if output == "yaml" || output == "json" {
				llmxPrint(llmxRecordJSON{r.ID, r.Revision, r.Spec})
				return nil
			}
			llmxRenderSurface(cmd.OutOrStdout(), r.ID, r.Revision, r.Spec)
			return nil
		},
	}
}

// llmxRenderSurface prints a surface as a readable summary; -o json or -o yaml
// give the full specification.
func llmxRenderSurface(out io.Writer, id string, revision uint64, c aiplex.ModelSurfaceSpec) {
	s := c.Surface
	fmt.Fprintf(out, "Model surface %s (revision %d)\n", id, revision)
	provider := s.Publisher
	if s.Provider != nil {
		provider = s.Provider.ID
	} else if s.Protocol == "google-businessaicode" || s.BusinessAICode != nil {
		provider = "google-businessaicode"
	}
	if provider == "" {
		provider = "google"
	}
	fmt.Fprintf(out, "  Provider:    %s (protocol %s)\n", provider, s.Protocol)
	fmt.Fprintf(out, "  Origin:      %s\n", usageDash(s.Origin))
	fmt.Fprintf(out, "  Models:      %s\n", usageDash(strings.Join(s.Models, ", ")))
	if len(s.ModelLabels) > 0 {
		mNames := make([]string, 0, len(s.ModelLabels))
		for m := range s.ModelLabels {
			mNames = append(mNames, m)
		}
		sort.Strings(mNames)
		var labelParts []string
		for _, m := range mNames {
			keys := make([]string, 0, len(s.ModelLabels[m]))
			for k := range s.ModelLabels[m] {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var pairs []string
			for _, k := range keys {
				pairs = append(pairs, k+"="+s.ModelLabels[m][k])
			}
			labelParts = append(labelParts, m+"("+strings.Join(pairs, ",")+")")
		}
		fmt.Fprintf(out, "  Labels:      %s\n", strings.Join(labelParts, "; "))
	}
	if s.PromptCacheInjection != "" {
		_, _ = fmt.Fprintf(out, "  Prompt cache: %s\n", s.PromptCacheInjection)
	}
	if len(s.ModelCapabilities) > 0 {
		mNames := make([]string, 0, len(s.ModelCapabilities))
		for m := range s.ModelCapabilities {
			mNames = append(mNames, m)
		}
		sort.Strings(mNames)
		_, _ = fmt.Fprintf(out, "  Capabilities: %s\n", strings.Join(mNames, ", "))
	}
	ops := make([]string, 0, len(s.Operations))
	for _, o := range s.Operations {
		ops = append(ops, o.ID)
	}
	fmt.Fprintf(out, "  Operations:  %s\n", usageDash(strings.Join(ops, ", ")))
	if s.BusinessAICode != nil {
		if s.BusinessAICode.UserTier != "" {
			fmt.Fprintf(out, "  User tier:   %s\n", s.BusinessAICode.UserTier)
		}
		if len(s.BusinessAICode.AllowedUserTiers) > 0 {
			fmt.Fprintf(out, "  Allowed tiers: %s\n", strings.Join(s.BusinessAICode.AllowedUserTiers, ", "))
		}
	}
	switch {
	case c.Auth != nil && c.Auth.SecretRef != "":
		fmt.Fprintf(out, "  Credential:  %s (secret reference %s)\n", c.Auth.Type, c.Auth.SecretRef)
	case c.Auth != nil:
		fmt.Fprintf(out, "  Credential:  %s\n", c.Auth.Type)
	case c.IdentityRef != "":
		fmt.Fprintf(out, "  Credential:  identity %s\n", c.IdentityRef)
	default:
		fmt.Fprintln(out, "  Credential:  none")
	}
	if c.NetworkProfileRef != "" {
		fmt.Fprintf(out, "  Network:     profile %s\n", c.NetworkProfileRef)
	}
	if c.CapacityPolicy != nil {
		fmt.Fprintln(out, "  Capacity:    advisory policy on (aiplex llm capacity "+id+")")
	}
	fmt.Fprintf(out, "Full specification: aiplex llm surfaces get %s -o json\n", id)
}

func llmxSurfacesApplyCmd() *cobra.Command {
	var file string
	var revision uint64
	var haveRevision bool
	cmd := &cobra.Command{
		Use:   "apply -f <surface.yaml|json>",
		Short: "Create a surface, or replace it with the file's content",
		Long: `Reads a surface specification (JSON or YAML) and writes it under surface.id.
When the surface exists it is replaced at the revision read just before the
write; a revision in a "surfaces get -o json" wrapper or --revision requires
that specific revision instead. A stale revision
fails with a conflict and changes nothing. The server validates the whole
specification (provider block, operations, websocket and capacity_policy).
Operations may be listed by ID (for example "openai.v1.chat-completions"); the
CLI fills each one in from the server's catalog (aiplex llm providers <id>).
"-f -" reads standard input.`,
		Example: "  aiplex llm surfaces apply -f openai-prod.yaml\n  aiplex llm surfaces apply -f openai-prod.yaml --revision 3",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return fmt.Errorf("-f/--file is required")
			}
			var in io.Reader = os.Stdin
			if file != "-" {
				f, err := os.Open(file)
				if err != nil {
					return err
				}
				defer f.Close()
				in = f
			}
			client := newClient()
			spec, wrapperRevision, err := llmxReadSpecWithRevision(in, llmxClientCatalog(cmd.Context(), client))
			if err != nil {
				return err
			}
			haveRevision = cmd.Flags().Changed("revision")
			if !haveRevision && wrapperRevision > 0 {
				revision = wrapperRevision
				haveRevision = true
			}
			saved, err := llmxApply(cmd.Context(), client, spec, revision, haveRevision)
			if err != nil {
				return err
			}
			if llmxMachine() {
				llmxPrint(llmxRecordJSON{saved.ID, saved.Revision, saved.Spec})
				return nil
			}
			fmt.Printf("Applied model surface %s (revision %d).\n", saved.ID, saved.Revision)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Surface specification file (JSON or YAML)")
	cmd.Flags().Uint64Var(&revision, "revision", 0, "Require this current revision (0 requires that the surface does not exist)")
	return cmd
}

func llmxIsNotFound(err error) bool {
	var apiErr *aiplex.Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == 404
}

func llmxApply(ctx context.Context, c *aiplex.Client, spec aiplex.ModelSurfaceSpec, revision uint64, explicit bool) (*aiplex.ModelSurfaceRecord, error) {
	id := spec.Surface.ID
	if !explicit {
		current, err := c.GetModelSurface(ctx, id)
		switch {
		case err == nil:
			revision = current.Revision
		case llmxIsNotFound(err):
			revision = 0
		default:
			return nil, fmt.Errorf("apply surface: %w", err)
		}
	}
	saved, err := c.PutModelSurface(ctx, id, spec, revision)
	if err != nil {
		if aiplex.IsRevisionConflict(err) {
			return nil, fmt.Errorf("apply surface: %q changed (or already exists) since revision %d; run `aiplex llm surfaces get %s` and retry: %w", id, revision, id, err)
		}
		return nil, fmt.Errorf("apply surface: %w", err)
	}
	return saved, nil
}

func llmxSurfacesDeleteCmd() *cobra.Command {
	var revision uint64
	var yes bool
	cmd := &cobra.Command{
		Use: "delete <id>", Short: "Delete a surface (at its current revision unless --revision is given)", Example: "  aiplex llm surfaces delete openai-prod --yes", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			if revision == 0 {
				current, err := c.GetModelSurface(cmd.Context(), args[0])
				if err != nil {
					return fmt.Errorf("delete surface: %w", err)
				}
				revision = current.Revision
			}
			if err := confirm(cmd, yes, "Delete model surface "+args[0]+"? Access points that use it stop serving its models."); err != nil {
				return err
			}
			if err := c.DeleteModelSurface(cmd.Context(), args[0], revision); err != nil {
				if aiplex.IsRevisionConflict(err) {
					return fmt.Errorf("delete surface: %q changed since revision %d; run `aiplex llm surfaces get %s` and retry: %w", args[0], revision, args[0], err)
				}
				return fmt.Errorf("delete surface: %w", err)
			}
			fmt.Printf("Deleted model surface %s (revision %d).\n", args[0], revision)
			return nil
		},
	}
	cmd.Flags().Uint64Var(&revision, "revision", 0, "Expected revision")
	addYesFlag(cmd, &yes)
	return cmd
}

// ---- provider descriptors ---------------------------------------------------

func llmxBuiltinGoogleDescriptor(ctx context.Context, c *aiplex.Client, id string) (*aiplex.ModelProviderDescriptor, bool) {
	switch id {
	case "google-businessaicode":
		ops := modelapi.BusinessAICodeOperations()
		if serverOps, err := c.ListGoogleModelOperations(ctx); err == nil {
			var filtered []aiplex.ModelOperation
			for _, op := range serverOps {
				if strings.HasPrefix(op.ID, "businessaicode.") {
					filtered = append(filtered, op)
				}
			}
			if len(filtered) > 0 {
				ops = filtered
			}
		}
		return &aiplex.ModelProviderDescriptor{
			ID:         "google-businessaicode",
			Protocols:  []string{"google-businessaicode"},
			Operations: ops,
		}, true
	case "google", "google-vertex", "google-genai":
		ops := llmxGoogleOperations()
		if serverOps, err := c.ListGoogleModelOperations(ctx); err == nil {
			var filtered []aiplex.ModelOperation
			for _, op := range serverOps {
				if !strings.HasPrefix(op.ID, "businessaicode.") {
					filtered = append(filtered, op)
				}
			}
			if len(filtered) > 0 {
				ops = filtered
			}
		}
		protocols := []string{"google-genai", "vertex-anthropic", "openai-chat"}
		if id == "google-genai" {
			protocols = []string{"google-genai"}
		}
		return &aiplex.ModelProviderDescriptor{
			ID:         id,
			Protocols:  protocols,
			Operations: ops,
		}, true
	default:
		return nil, false
	}
}

func llmxProviderDescriptorsCmd() *cobra.Command {
	var configured bool
	cmd := &cobra.Command{
		Use:   "providers [provider]",
		Short: "List model providers and their operations (from the server's catalog)",
		Long: `Shows each supported provider with its protocols, credential schemes and
operations, as the server defines them. Surfaces must list operations exactly as
this catalog does. With a provider id, lists that provider's operations.
--configured lists the legacy provider route configuration instead.`,
		Example: "  aiplex llm providers\n  aiplex llm providers bedrock",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c := newClient()
			if configured {
				return llmxConfiguredProviders(cmd, c)
			}
			ids := aiplex.ModelProviderIDs
			if len(args) == 1 {
				ids = []string{args[0]}
			}
			var descriptors []aiplex.ModelProviderDescriptor
			for _, id := range ids {
				d, err := c.ListModelOperations(cmd.Context(), id)
				if err != nil {
					if llmxIsNotFound(err) {
						if gd, ok := llmxBuiltinGoogleDescriptor(cmd.Context(), c, id); ok {
							descriptors = append(descriptors, *gd)
							continue
						}
					}
					return fmt.Errorf("provider %s: %w", id, err)
				}
				descriptors = append(descriptors, *d)
			}
			if llmxMachine() {
				if len(args) == 1 {
					llmxPrint(descriptors[0])
				} else {
					llmxPrint(descriptors)
				}
				return nil
			}
			if len(args) == 1 {
				d := descriptors[0]
				fmt.Printf("%s\n  protocols:           %s\n  credential schemes:  %s\n", d.ID, strings.Join(d.Protocols, ", "), llmxSchemes(d))
				if d.DefaultStreamUsage != "" {
					fmt.Printf("  default stream_usage: %s\n", d.DefaultStreamUsage)
				}
				fmt.Println()
				rows := make([][]string, 0, len(d.Operations))
				for _, o := range d.Operations {
					rows = append(rows, []string{o.ID, o.Method, o.Path, string(o.Transport), string(o.Action)})
				}
				printTable([]string{"OPERATION", "METHOD", "PATH", "TRANSPORT", "ACTION"}, rows)
				return nil
			}
			rows := make([][]string, 0, len(descriptors))
			for _, d := range descriptors {
				rows = append(rows, []string{d.ID, strings.Join(d.Protocols, ","), llmxSchemes(d), strconv.Itoa(len(d.Operations))})
			}
			printTable([]string{"PROVIDER", "PROTOCOLS", "CREDENTIAL SCHEMES", "OPERATIONS"}, rows)
			fmt.Println("\nList a provider's operations: aiplex llm providers <provider>")
			return nil
		},
	}
	cmd.Flags().BoolVar(&configured, "configured", false, "List the legacy provider route configuration instead of the catalog")
	return cmd
}

func llmxSchemes(d aiplex.ModelProviderDescriptor) string {
	parts := make([]string, 0, len(d.CredentialSchemes))
	for _, s := range d.CredentialSchemes {
		parts = append(parts, string(s))
	}
	if d.APIKeyHeader != "" {
		parts = append(parts, "header:"+d.APIKeyHeader)
	}
	if len(parts) == 0 && strings.HasPrefix(d.ID, "google") {
		return "identity_ref"
	}
	return strings.Join(parts, ", ")
}

func llmxConfiguredProviders(cmd *cobra.Command, c *aiplex.Client) error {
	providers, err := c.ListProviders(cmd.Context())
	if err != nil {
		return fmt.Errorf("list providers: %w", err)
	}
	if output == "json" {
		printJSON(providers)
		return nil
	}
	var rows [][]string
	for _, p := range providers {
		enabled := "yes"
		if !p.Enabled {
			enabled = "no"
		}
		rows = append(rows, []string{p.Provider, p.DisplayName, enabled, p.Region})
	}
	printTable([]string{"PROVIDER", "NAME", "ENABLED", "REGION"}, rows)
	return nil
}

// ---- capacity ----------------------------------------------------------------

func llmxInt(v *int64) string {
	if v == nil {
		return llmxUnknown
	}
	return strconv.FormatInt(*v, 10)
}

func llmxWindow(w *aiplex.ModelLimitWindow) string {
	if w == nil {
		return "not reported"
	}
	reset := ""
	if w.ResetAt != nil {
		reset = " resets " + w.ResetAt.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("remaining %s of %s%s", llmxInt(w.Remaining), llmxInt(w.Limit), reset)
}

func llmxCapacityCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "capacity <surface>",
		Short: "Show a surface's last observed provider limits and cooldown state (admin)",
		Long: `Shows the last rate-limit observation the server that answered made for this
surface, and the capacity policy and cooldown phase. The observation is advisory
and local to one server replica; the policy is enforced per surface and per
replica. Values the provider did not report are shown as "unknown".`,
		Example: "  aiplex llm capacity openai-prod",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cap, err := newClient().GetSurfaceCapacity(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("surface capacity: %w", err)
			}
			if llmxMachine() {
				llmxPrint(cap)
				return nil
			}
			for _, line := range llmxCapacityLines(cap) {
				fmt.Println(line)
			}
			return nil
		},
	}
}

func llmxCapacityLines(c *aiplex.SurfaceCapacity) []string {
	lines := []string{"surface:   " + c.SurfaceID, "scope:     " + c.Scope}
	if !c.Observed || c.Limits == nil {
		lines = append(lines, "observed:  no provider limit observation on this replica yet")
	} else {
		l := c.Limits
		lines = append(lines, "observed:  "+l.ObservedAt.UTC().Format(time.RFC3339)+" (provider "+l.Provider+")")
		if l.Classification != "" {
			lines = append(lines, "class:     "+l.Classification)
		}
		if l.HTTPStatus != 0 {
			lines = append(lines, "status:    "+strconv.Itoa(l.HTTPStatus))
		}
		if l.RetryAfterMS != nil {
			lines = append(lines, "retry:     after "+(time.Duration(*l.RetryAfterMS)*time.Millisecond).String())
		}
		for _, w := range []struct {
			name string
			win  *aiplex.ModelLimitWindow
		}{{"requests", l.Requests}, {"tokens", l.Tokens}, {"input", l.InputTokens}, {"output", l.OutputTokens}} {
			lines = append(lines, fmt.Sprintf("%-10s %s", w.name+":", llmxWindow(w.win)))
		}
	}
	p := c.CapacityPolicy
	if !p.Enabled || p.Policy == nil {
		return append(lines, "policy:    off (limits are observed but nothing is enforced)")
	}
	pol := p.Policy
	lines = append(lines, fmt.Sprintf("policy:    cooldown=%t max_cooldown=%ds headroom=%g min_weight=%d default_weight=%d signal_max_age=%ds", pol.CooldownEnabled, pol.MaxCooldownSeconds, pol.HeadroomFraction, pol.MinWeight, pol.DefaultWeight, pol.SignalMaxAgeSeconds))
	if p.Cooldown != nil {
		phase := "cooldown: " + p.Cooldown.Phase
		if p.Cooldown.Until != nil {
			phase += " until " + p.Cooldown.Until.UTC().Format(time.RFC3339)
		}
		if p.Cooldown.RetryAfterMS > 0 {
			phase += " (retry after " + (time.Duration(p.Cooldown.RetryAfterMS) * time.Millisecond).String() + ")"
		}
		lines = append(lines, "state:     "+phase)
	}
	return lines
}

// ---- batches -----------------------------------------------------------------

func fetchModelBatches(ctx context.Context, c *aiplex.Client, state, surface, cursor string, limit int, all bool) ([]aiplex.ModelBatch, pagerState, error) {
	if !all {
		page, err := c.ListModelBatches(ctx, aiplex.ModelBatchQuery{State: state, SurfaceID: surface, Limit: limit, Cursor: cursor})
		if err != nil {
			return nil, pagerState{LastCursor: cursor, NextCursor: cursor}, err
		}
		return page.Batches, pagerState{Pages: 1, LastCursor: cursor, NextCursor: page.NextCursor}, nil
	}
	var batches []aiplex.ModelBatch
	pstate, err := paginateCursor(
		pagerOptions{InitialCursor: cursor},
		func(cur string) (*aiplex.ModelBatchPage, string, error) {
			page, callErr := c.ListModelBatches(ctx, aiplex.ModelBatchQuery{State: state, SurfaceID: surface, Limit: limit, Cursor: cur})
			if callErr != nil {
				return nil, "", callErr
			}
			return page, page.NextCursor, nil
		},
		func(page *aiplex.ModelBatchPage) error {
			batches = append(batches, page.Batches...)
			return nil
		},
	)
	return batches, pstate, err
}

func reportBatchesPartial(w io.Writer, count int, state pagerState) {
	if count == 0 && state.NextCursor == "" {
		return
	}
	_, _ = fmt.Fprintf(w, "Partial progress: fetched %d batch(es) across %d page(s) before stopping.\n", count, state.Pages)
	if state.NextCursor != "" && state.Reason != "repeated_cursor" {
		_, _ = fmt.Fprintf(w, "Resume with: aiplex llm batches list --all --cursor %s\n", shellQuoteArg(state.NextCursor))
	}
}

func llmxBatchesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "batches", Short: "Provider batch jobs created through the gateway"}
	var state, surface, cursor string
	var limit int
	var all bool
	list := &cobra.Command{
		Use:   "list",
		Short: "List batches (admin)",
		Long: `Lists provider batches the gateway created. An OPEN batch holds its admitted
quota exposure and a concurrency slot until its results are fetched through
AIPlex; its usage stays unknown until then.`,
		Example: "  aiplex llm batches list --state open",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c := newClient()
			batches, pstate, err := fetchModelBatches(cmd.Context(), c, state, surface, cursor, limit, all)
			if err != nil {
				if all {
					reportBatchesPartial(cmd.ErrOrStderr(), len(batches), pstate)
				}
				return fmt.Errorf("list batches: %w", err)
			}
			if batches == nil {
				batches = []aiplex.ModelBatch{}
			}
			if llmxMachine() {
				llmxPrint(aiplex.ModelBatchPage{Batches: batches, NextCursor: pstate.NextCursor})
				return nil
			}
			if len(batches) == 0 && pstate.NextCursor != "" {
				fmt.Println("No batches matched in the page scanned so far; more pages exist.")
				fmt.Printf("More batches: --cursor %s\n", pstate.NextCursor)
				return nil
			}
			if len(batches) == 0 {
				fmt.Println("No batches match.")
				return nil
			}
			printTable(llmxBatchRows(batches))
			if pstate.NextCursor != "" {
				fmt.Printf("\nMore batches: --cursor %s\n", pstate.NextCursor)
			}
			if state != "settled" {
				fmt.Println("\nAn open batch holds quota exposure and a concurrency slot until its results are fetched through AIPlex.")
			}
			return nil
		},
	}
	list.Flags().StringVar(&state, "state", "", "open or settled (default all)")
	list.Flags().StringVar(&surface, "surface", "", "Only this surface")
	list.Flags().IntVar(&limit, "limit", 0, "Page size, 1 to 500 (default 100)")
	list.Flags().StringVar(&cursor, "cursor", "", "Continue from a next_cursor value")
	list.Flags().BoolVar(&all, "all", false, "Follow every page")
	cmd.AddCommand(list)
	return cmd
}

func llmxBatchRows(batches []aiplex.ModelBatch) ([]string, [][]string) {
	rows := make([][]string, 0, len(batches))
	for _, b := range batches {
		expected := llmxUnknown
		if b.Expected != nil {
			expected = strconv.FormatInt(*b.Expected, 10)
		}
		status := b.ProviderStatus
		if status == "" {
			status = llmxUnknown
		}
		rows = append(rows, []string{b.SurfaceID, b.Provider, b.BatchID, usageDash(b.AttemptID), b.State, status, expected})
	}
	return []string{"SURFACE", "PROVIDER", "BATCH", "ATTEMPT", "STATE", "PROVIDER STATUS", "ITEMS"}, rows
}
