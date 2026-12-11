package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// surfacePreset is what `llm surfaces create --provider X` fills in.
type surfacePreset struct {
	providerID string
	protocol   string
	origin     string
	operations []string
	provider   map[string]any
	auth       func(secretRef string) map[string]any
}

var surfacePresets = map[string]surfacePreset{
	"openai": {
		providerID: "openai", protocol: "openai-chat", origin: "https://api.openai.com",
		operations: []string{"openai.v1.chat-completions", "openai.v1.responses", "openai.v1.embeddings"},
		provider:   map[string]any{"id": "openai", "stream_usage": "inject"},
		auth: func(ref string) map[string]any {
			return map[string]any{"type": "bearer", "secret_ref": ref}
		},
	},
	"anthropic": {
		providerID: "anthropic", protocol: "anthropic-messages", origin: "https://api.anthropic.com",
		operations: []string{"anthropic.messages", "anthropic.messages-count-tokens"},
		provider:   map[string]any{"id": "anthropic", "anthropic_version": "2023-06-01"},
		auth: func(ref string) map[string]any {
			return map[string]any{"type": "api_key", "in": "header", "name": "x-api-key", "secret_ref": ref}
		},
	},
	"gemini": {
		providerID: "gemini-developer", protocol: "google-genai", origin: "https://generativelanguage.googleapis.com",
		operations: []string{"gemini.models.generateContent", "gemini.models.streamGenerateContent", "gemini.models.countTokens"},
		provider:   map[string]any{"id": "gemini-developer"},
		auth: func(ref string) map[string]any {
			return map[string]any{"type": "api_key", "in": "header", "name": "x-goog-api-key", "secret_ref": ref}
		},
	},
	"google-businessaicode": {
		providerID: "google-businessaicode", protocol: "google-businessaicode",
		operations: []string{modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation},
	},
	"openai-compatible": {
		providerID: "openai-compatible", protocol: "openai-chat",
		operations: []string{"compat.chat-completions"},
		provider:   map[string]any{"id": "openai-compatible", "usage_semantics": "openai", "stream_usage": "inject"},
		auth: func(ref string) map[string]any {
			if ref == "" {
				return map[string]any{"type": "none"}
			}
			return map[string]any{"type": "bearer", "secret_ref": ref}
		},
	},
}

var surfaceProviderAliases = map[string]string{
	"gemini-developer": "gemini",
	"google-genai":     "gemini",
	"businessaicode":   "google-businessaicode",
	"compat":           "openai-compatible",
	"ollama":           "openai-compatible",
	"vllm":             "openai-compatible",
}

func surfacePresetNames() string {
	return "openai, anthropic, gemini, google-businessaicode or openai-compatible"
}

type surfaceAddFlags struct {
	provider, origin, secretRef, identityRef string
	anthropicVersion, userTier               string
	project, location                        string
	promptCacheInjection, defaultTier        string
	inputTokenLimit, outputTokenLimit        int64
	thinkingSupported                        bool
	models, operations, modelLabels          []string
	update                                   bool
}

func llmxSurfacesCreateCmd() *cobra.Command {
	var f surfaceAddFlags
	cmd := &cobra.Command{
		Use:     "create <id> --provider <provider> --models <a,b> [--secret-ref <name>]",
		Aliases: []string{"add"},
		Short:   "Connect a model provider from flags (or use apply -f for a full spec)",
		Long: `Creates a model surface: one provider endpoint, the models callers may use on
it, the operations (API calls) it allows and a secret REFERENCE for its key.

--provider fills in the endpoint, protocol, credential header and a sensible
set of operations from the server's provider catalog:
  openai                 chat completions, responses, embeddings (bearer key)
  anthropic              messages, count tokens (x-api-key)
  gemini                 generateContent, streamGenerateContent, countTokens (x-goog-api-key)
  google-businessaicode  Google Cloud Business AI Code (--project, --identity-ref, optional --location / --user-tier)
  openai-compatible      chat completions on --origin (Ollama, vLLM, LM Studio, ...)
Override them with --operations (IDs from: aiplex llm providers <provider>).

--secret-ref names the secret holding the provider key; the key itself is
never passed to the CLI. With aiplex dev, a reference NAME resolves from the
environment variable AIPLEX_TOOL_SECRET_<NAME> (upper case, '-' as '_') of
the shell that started aiplex dev, and the provider's origin must be allowed:
aiplex dev --allow-origin https://api.openai.com.

An existing surface is refused unless --update is given. --update replaces its
whole specification at the current revision (the CLI reads it for you): models,
a capacity policy and any other setting you do not give again are removed, and
the operations return to the provider's defaults unless --operations is given.
The output says Replaced.

Then expose the models on an access point:
  aiplex access-points create team --model gpt-4o-mini=openai --allow-groups eng`,
		Example: `  aiplex llm surfaces add openai --provider openai --models gpt-4o-mini,gpt-4o --secret-ref openai-key
  aiplex llm surfaces add claude --provider anthropic --models claude-sonnet-4-5 --secret-ref anthropic-key
  aiplex llm surfaces add ge --provider google-businessaicode --project my-gcp-project --location global --user-tier gcp-ge-standard-tier --models gemini-2.5-pro --identity-ref gcp-wif
  aiplex llm surfaces add local-ollama --provider openai-compatible --origin http://127.0.0.1:11434 --models llama3.2
  aiplex llm surfaces add openai --provider openai --models gpt-4o-mini --operations openai.v1.chat-completions --secret-ref openai-key --update`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			name := strings.ToLower(f.provider)
			if a, ok := surfaceProviderAliases[name]; ok {
				name = a
			}
			preset, ok := surfacePresets[name]
			if !ok {
				hints := []string{"Providers: " + surfacePresetNames()}
				keys := make([]string, 0, len(surfacePresets))
				for k := range surfacePresets {
					keys = append(keys, k)
				}
				for k := range surfaceProviderAliases {
					keys = append(keys, k)
				}
				if near := nearest(f.provider, keys); len(near) > 0 {
					hints = append([]string{"Did you mean: --provider " + near[0]}, hints...)
				}
				hints = append(hints, "Azure OpenAI, Bedrock and Vertex AI surfaces need more settings: write a spec and use aiplex llm surfaces apply -f")
				if f.provider == "" {
					return usageError("--provider is required", hints...)
				}
				return usageError(fmt.Sprintf("--provider %q is not one this command sets up", f.provider), hints...)
			}
			models := nonEmpty(f.models)
			if len(models) == 0 {
				return usageError("--models is required: the model names callers may use, comma separated", "Example: --models gpt-4o-mini,gpt-4o")
			}
			if f.anthropicVersion != "" && name != "anthropic" {
				return usageError("--anthropic-version only applies to --provider anthropic")
			}
			if (f.userTier != "" || f.project != "" || f.location != "" || f.identityRef != "") && name != "google-businessaicode" {
				return usageError("--project, --location, --user-tier and --identity-ref only apply to --provider google-businessaicode")
			}
			ops := preset.operations
			if len(f.operations) > 0 {
				ops = nonEmpty(f.operations)
			}
			opsAny := make([]any, len(ops))
			for i, o := range ops {
				opsAny[i] = o
			}

			var generic map[string]any
			var origin string
			if name == "google-businessaicode" {
				if f.secretRef != "" {
					return usageError("--secret-ref does not apply to --provider google-businessaicode; Google Cloud surfaces use --identity-ref")
				}
				if strings.TrimSpace(f.project) == "" {
					return usageError("--project is required for --provider google-businessaicode")
				}
				if strings.TrimSpace(f.identityRef) == "" {
					return usageError("--identity-ref is required for --provider google-businessaicode")
				}
				loc := strings.TrimSpace(f.location)
				if loc == "" {
					loc = "global"
				}
				origin = strings.TrimRight(f.origin, "/")
				if origin == "" {
					origin = "https://" + modelapi.BusinessAICodeHost(loc)
				}
				tier := strings.TrimSpace(f.userTier)
				if tier == "" {
					tier = "gcp-ge-standard-tier"
				}
				generic = map[string]any{
					"surface": map[string]any{
						"id":               id,
						"protocol":         preset.protocol,
						"origin":           origin,
						"api_version":      "v1beta",
						"project":          strings.TrimSpace(f.project),
						"location":         loc,
						"models":           models,
						"operations":       opsAny,
						"business_ai_code": map[string]any{"user_tier": tier},
					},
					"identity_ref": strings.TrimSpace(f.identityRef),
				}
			} else {
				origin = strings.TrimRight(f.origin, "/")
				if origin == "" {
					origin = preset.origin
				}
				if origin == "" {
					return usageError("--origin is required for --provider "+name, "Example: --origin http://127.0.0.1:11434")
				}
				if preset.origin != "" && name != "openai-compatible" && f.secretRef == "" {
					return usageError("--secret-ref is required for --provider "+name+": the NAME of the secret that holds the API key (never the key)",
						"With aiplex dev: export AIPLEX_TOOL_SECRET_OPENAI_KEY=... before starting it, then pass --secret-ref openai-key")
				}
				if f.secretRef != "" && !aiplex.ValidToolSecretRef(f.secretRef) {
					return usageError("--secret-ref takes a secret reference NAME (letters, digits, '-' or '_'), never a key")
				}
				providerBlock := map[string]any{}
				for k, v := range preset.provider {
					providerBlock[k] = v
				}
				if f.anthropicVersion != "" {
					providerBlock["anthropic_version"] = strings.TrimSpace(f.anthropicVersion)
				}
				generic = map[string]any{
					"surface": map[string]any{"id": id, "protocol": preset.protocol, "origin": origin, "models": models, "operations": opsAny, "provider": providerBlock},
					"auth":    preset.auth(f.secretRef),
				}
			}
			if len(f.modelLabels) > 0 {
				parsedLabels, err := parseSurfaceModelLabelFlags(f.modelLabels)
				if err != nil {
					return usageError(err.Error())
				}
				if surf, ok := generic["surface"].(map[string]any); ok {
					surf["model_labels"] = parsedLabels
				}
			}
			if surf, ok := generic["surface"].(map[string]any); ok {
				if err := applySurfaceEnterpriseFlags(cmd, surf, models, f); err != nil {
					return err
				}
			}
			c := newClient()
			if err := llmxExpandOperationIDs(generic, llmxClientCatalog(cmd.Context(), c)); err != nil {
				return usageError(err.Error())
			}
			raw, err := json.Marshal(generic)
			if err != nil {
				return err
			}
			spec, err := llmxReadSpec(bytes.NewReader(raw))
			if err != nil {
				return err
			}
			var revision uint64
			current, err := c.GetModelSurface(cmd.Context(), id)
			switch {
			case err == nil:
				if !f.update {
					return newCLIError(exitConflict, fmt.Sprintf("model surface %q already exists (revision %d)", id, current.Revision),
						"Replace its whole specification with the same command and --update (settings you omit are removed)",
						"Or edit it: aiplex llm surfaces get "+id+" -o yaml > s.yaml; aiplex llm surfaces apply -f s.yaml")
				}
				revision = current.Revision
			case llmxIsNotFound(err):
			default:
				return fmt.Errorf("read surface: %w", err)
			}
			saved, err := llmxApply(context.WithoutCancel(cmd.Context()), c, spec, revision, true)
			if err != nil {
				return err
			}
			if llmxMachine() {
				llmxPrint(llmxRecordJSON{saved.ID, saved.Revision, saved.Spec})
				return nil
			}
			// A write at a positive revision replaced the whole specification.
			verb := "Created"
			if revision > 0 {
				verb = "Replaced"
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s model surface %s (revision %d): %s at %s, models %s, %d operations.\n", verb, saved.ID, saved.Revision, preset.providerID, origin, strings.Join(models, ", "), len(ops))
			fmt.Fprintf(out, "\nNext: expose a model on an access point:\n  aiplex access-points create <id> --model %s=%s --allow-users <email>\n", models[0], saved.ID)
			return nil
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.provider, "provider", "", "Provider: "+surfacePresetNames())
	fl.StringSliceVar(&f.models, "models", nil, "Model names callers may use (comma separated)")
	fl.StringSliceVar(&f.modelLabels, "model-label", nil, "Per-model metadata label in model:key=value form (repeatable)")
	fl.StringVar(&f.secretRef, "secret-ref", "", "Secret REFERENCE name holding the provider API key (never the key)")
	fl.StringVar(&f.identityRef, "identity-ref", "", "Cloud identity binding ID (required for google-businessaicode)")
	fl.StringVar(&f.origin, "origin", "", "Provider base URL (default: the provider's public API; required for openai-compatible)")
	fl.StringVar(&f.anthropicVersion, "anthropic-version", "", "Anthropic API version header override (for --provider anthropic, default 2023-06-01)")
	fl.StringVar(&f.project, "project", "", "Google Cloud project ID (required for --provider google-businessaicode)")
	fl.StringVar(&f.location, "location", "", "Google Cloud location (for --provider google-businessaicode, default global)")
	fl.StringVar(&f.userTier, "user-tier", "", "Pinned Business AI Code entitlement user tier (for --provider google-businessaicode, default gcp-ge-standard-tier)")
	fl.StringSliceVar(&f.operations, "operations", nil, "Operation IDs to allow instead of the defaults (see: aiplex llm providers <provider>)")
	fl.StringVar(&f.promptCacheInjection, "prompt-cache-injection", "", "Prompt cache breakpoint injection mode: auto or off")
	fl.Int64Var(&f.inputTokenLimit, "input-token-limit", 0, "Per-model input token limit capability")
	fl.Int64Var(&f.outputTokenLimit, "output-token-limit", 0, "Per-model output token limit capability")
	fl.BoolVar(&f.thinkingSupported, "thinking-supported", false, "Whether surface models support extended thinking")
	fl.StringVar(&f.defaultTier, "default-tier", "", "Default billing tier capability label for surface models")
	fl.BoolVar(&f.update, "update", false, "If the surface exists, replace its whole specification at the current revision (settings you omit are removed)")
	return cmd
}

func applySurfaceEnterpriseFlags(cmd *cobra.Command, surf map[string]any, models []string, f surfaceAddFlags) error {
	fl := cmd.Flags()
	if v := strings.TrimSpace(f.promptCacheInjection); v != "" {
		switch v {
		case modelapi.PromptCacheInjectionAuto, modelapi.PromptCacheInjectionOff:
			surf["prompt_cache_injection"] = v
		default:
			return usageError("--prompt-cache-injection must be auto or off")
		}
	}
	if !fl.Changed("input-token-limit") && !fl.Changed("output-token-limit") && !fl.Changed("thinking-supported") && !fl.Changed("default-tier") {
		return nil
	}
	caps := modelapi.ModelCapabilities{}
	if fl.Changed("input-token-limit") {
		if f.inputTokenLimit <= 0 {
			return usageError("--input-token-limit must be positive")
		}
		v := f.inputTokenLimit
		caps.InputTokenLimit = &v
	}
	if fl.Changed("output-token-limit") {
		if f.outputTokenLimit <= 0 {
			return usageError("--output-token-limit must be positive")
		}
		v := f.outputTokenLimit
		caps.OutputTokenLimit = &v
	}
	if fl.Changed("thinking-supported") {
		v := f.thinkingSupported
		caps.ThinkingSupported = &v
	}
	if fl.Changed("default-tier") {
		caps.DefaultTier = strings.TrimSpace(f.defaultTier)
	}
	byModel := make(map[string]modelapi.ModelCapabilities, len(models))
	for _, m := range models {
		byModel[m] = caps
	}
	surf["model_capabilities"] = byModel
	return nil
}

func parseSurfaceModelLabelFlags(flags []string) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string)
	for _, raw := range flags {
		model, kv, ok := strings.Cut(raw, ":")
		model = strings.TrimSpace(model)
		k, v, hasEq := strings.Cut(kv, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || !hasEq || model == "" || k == "" || v == "" {
			return nil, fmt.Errorf("--model-label %q must be model:key=value", raw)
		}
		if out[model] == nil {
			out[model] = map[string]string{}
		}
		out[model][k] = v
	}
	return out, nil
}
