// Package cliconfig manages persistent CLI configuration in ~/.aiplex/.
//
// It supports multiple named contexts (dev, staging, prod) and stores
// credentials separately from config for security.
package cliconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gofrs/flock"
)

// EnvEnterpriseConfig overrides the OS-managed enterprise config path for
// testing or custom MDM staging locations.
const EnvEnterpriseConfig = "AIPLEX_ENTERPRISE_CONFIG"

// EnterpriseConfigPath returns the read-only OS-managed CLI config path
// deployed by MDM (Jamf, Kandji, Intune, FleetDM, Ansible).
func EnterpriseConfigPath() string {
	if custom := strings.TrimSpace(os.Getenv(EnvEnterpriseConfig)); custom != "" {
		return custom
	}
	switch runtime.GOOS {
	case "darwin":
		return "/Library/Application Support/aiplex/config.json"
	case "windows":
		if pd := os.Getenv("ProgramData"); pd != "" {
			return filepath.Join(pd, "aiplex", "config.json")
		}
		return `C:\ProgramData\aiplex\config.json`
	default:
		return "/etc/aiplex/config.json"
	}
}

func loadEnterpriseConfig() *Config {
	path := EnterpriseConfigPath()
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil
	}
	if cfg.Contexts == nil {
		cfg.Contexts = make(map[string]*Context)
	}
	return &cfg
}

// Config is the top-level CLI configuration stored in ~/.aiplex/config.json.
type Config struct {
	CurrentContext string              `json:"current_context"`
	Contexts       map[string]*Context `json:"contexts"`

	// persisted is the current context stored on disk when an override is in
	// effect, so Save never persists a one-command override.
	persisted        string
	overridden       bool
	inherited        map[string]Context
	inheritedDefault string
}

// contextOverride selects the context for this process only (the --context
// flag or AIPLEX_CONTEXT); it is never written to config.json.
var contextOverride string

// SetContextOverride makes name the current context for this process without
// changing the stored current context. An empty name clears the override.
func SetContextOverride(name string) { contextOverride = name }

// ContextOverride returns the per-process context override, if any.
func ContextOverride() string { return contextOverride }

// Context holds connection settings for a single AIPlex environment.
type Context struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Project string `json:"project,omitempty"` // GCP project ID
	Region  string `json:"region,omitempty"`  // GCP region
	Domain  string `json:"domain,omitempty"`  // Custom domain
	// AccessPoint is the access point commands that need one default to,
	// such as `aiplex envoylite render`. Never a tenant: the API takes the
	// tenant from the caller's verified token.
	AccessPoint string `json:"access_point,omitempty"`
}

// Credentials stores auth tokens separately from config.
type Credentials struct {
	Tokens map[string]*TokenEntry `json:"tokens"` // keyed by context name
}

// TokenEntry holds a single context's auth credentials.
type TokenEntry struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	// Renewal is where the refresh token is used. Releases up to 2.5.3 did
	// not record it: nil means that it has to be looked up.
	Renewal *Renewal `json:"renewal,omitempty"`
}

// Renewal is the OAuth client and token endpoint that issued a refresh token.
// Sending the token anywhere else discloses it, and cannot renew it.
type Renewal struct {
	TokenEndpoint string `json:"token_endpoint"`
	ClientID      string `json:"client_id"`
	TokenUse      string `json:"token_use,omitempty"`   // "id_token" or the access token
	ProviderID    string `json:"provider_id,omitempty"` // empty for AIPlex's own token endpoint
}

var (
	ErrNoContext = errors.New("no context set — run: aiplex config set-context <name>")
	ErrNotFound  = errors.New("context not found")
)

var noCreateDir atomic.Bool

// SetReadOnly makes Dir stop creating ~/.aiplex, for callers that must not
// touch the disk (shell completion). It returns a function that undoes it.
func SetReadOnly() (restore func()) {
	was := noCreateDir.Swap(true)
	return func() { noCreateDir.Store(was) }
}

// Dir returns the ~/.aiplex directory path, creating it if needed (unless
// SetReadOnly is in effect).
func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("home dir: %w", err)
	}
	dir := filepath.Join(home, ".aiplex")
	if noCreateDir.Load() {
		return dir, nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", fmt.Errorf("create config dir: %w", err)
	}
	return dir, nil
}

// Load reads the config from ~/.aiplex/config.json, merging any missing
// contexts or default current_context from the read-only MDM enterprise config.
func Load() (*Config, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "config.json")
	data, err := os.ReadFile(path)
	var cfg Config
	if errors.Is(err, os.ErrNotExist) {
		cfg = Config{Contexts: make(map[string]*Context)}
	} else if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	} else {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("parse config: %w", err)
		}
		if cfg.Contexts == nil {
			cfg.Contexts = make(map[string]*Context)
		}
	}
	for name, ctx := range cfg.Contexts {
		if ctx == nil {
			return nil, fmt.Errorf("parse config: context %q is null; replace it with a context object in config.json", name)
		}
	}
	if ent := loadEnterpriseConfig(); ent != nil {
		cfg.inherited = make(map[string]Context)
		for name, ctx := range ent.Contexts {
			if _, exists := cfg.Contexts[name]; !exists && ctx != nil {
				cfg.inherited[name] = *ctx
				cp := *ctx
				cfg.Contexts[name] = &cp
			}
		}
		if cfg.CurrentContext == "" && ent.CurrentContext != "" {
			cfg.inheritedDefault = ent.CurrentContext
			cfg.CurrentContext = ent.CurrentContext
		}
	}
	cfg.applyOverride()
	return &cfg, nil
}

func (c *Config) applyOverride() {
	if contextOverride == "" {
		return
	}
	c.persisted, c.overridden = c.CurrentContext, true
	c.CurrentContext = contextOverride
}

// Save writes the config to ~/.aiplex/config.json.
func (c *Config) Save() error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	stored := *c
	if c.overridden && c.CurrentContext == contextOverride {
		// The override applies to this process only.
		stored.CurrentContext = c.persisted
	}
	// A save of unrelated local settings must not pin a copy of an MDM URL.
	stored.Contexts = maps.Clone(c.Contexts)
	for name, source := range c.inherited {
		if current := stored.Contexts[name]; current != nil && *current == source {
			delete(stored.Contexts, name)
		}
	}
	if stored.CurrentContext == c.inheritedDefault {
		stored.CurrentContext = ""
	}
	data, err := json.MarshalIndent(&stored, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	return writePrivateFile(dir, "config.json", data)
}

// Current returns the active context, or an error if none is set.
func (c *Config) Current() (*Context, error) {
	if c.CurrentContext == "" {
		return nil, ErrNoContext
	}
	ctx, ok := c.Contexts[c.CurrentContext]
	if !ok || ctx == nil {
		return nil, fmt.Errorf("context %q: %w", c.CurrentContext, ErrNotFound)
	}
	return ctx, nil
}

// UseContext records an explicit local choice, including the current enterprise
// default, without copying the enterprise endpoint into the local file.
func (c *Config) UseContext(name string) {
	c.inheritedDefault = ""
	c.CurrentContext = name
	c.overridden = false
}

// SetContext creates or updates a named context and makes it current.
func (c *Config) SetContext(name, url, project, region, domain string) {
	delete(c.inherited, name)
	c.Contexts[name] = &Context{
		Name:    name,
		URL:     url,
		Project: project,
		Region:  region,
		Domain:  domain,
	}
	c.UseContext(name)
}

// IsInherited reports whether the settings for name came from the managed
// configuration and have no local copy.
func (c *Config) IsInherited(name string) bool {
	_, ok := c.inherited[name]
	return ok
}

// DeleteContext removes local settings without persisting a one-command
// override or clearing an unrelated saved selection.
func (c *Config) DeleteContext(name string) {
	delete(c.Contexts, name)
	if c.overridden {
		c.CurrentContext = c.persisted
		c.overridden = false
	}
	if c.CurrentContext == name {
		c.CurrentContext = ""
	}
}

// LoadCredentials reads tokens from ~/.aiplex/credentials.json.
// Handles both encrypted and plaintext formats for backward compatibility.
func LoadCredentials() (*Credentials, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "credentials.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Credentials{Tokens: make(map[string]*TokenEntry)}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read credentials: %w", err)
	}

	// Try decrypting first (new format)
	decrypted, err := decrypt(data, credentialKey())
	if err == nil {
		data = decrypted
	}
	// If decryption fails, try parsing as plaintext (backward compat)

	var creds Credentials
	if err := json.Unmarshal(data, &creds); err != nil {
		return nil, fmt.Errorf("parse credentials: %w", err)
	}
	if creds.Tokens == nil {
		creds.Tokens = make(map[string]*TokenEntry)
	}
	return &creds, nil
}

// Save writes credentials to ~/.aiplex/credentials.json, encrypted at rest.
func (c *Credentials) Save() error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal credentials: %w", err)
	}
	encrypted, err := encrypt(data, credentialKey())
	if err != nil {
		return fmt.Errorf("encrypt credentials: %w", err)
	}
	return writePrivateFile(dir, "credentials.json", encrypted)
}

// LockCredentials makes this process the only one that changes the stored
// credentials until unlock is called. It waits for another process until ctx
// ends. A home directory whose file system has no locks is used without one.
func LockCredentials(ctx context.Context) (unlock func(), err error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(dir, "credentials.lock"), flock.SetPermissions(0o600))
	if _, err := lock.TryLockContext(ctx, 20*time.Millisecond); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("another aiplex process is still changing the stored credentials: %w", ctx.Err())
		}
		return func() {}, nil
	}
	return func() { _ = lock.Unlock() }, nil
}

// UpdateCredentials applies change to the stored credentials and saves them,
// without losing what another process saves at the same time.
func UpdateCredentials(ctx context.Context, change func(*Credentials)) error {
	unlock, err := LockCredentials(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	creds, err := LoadCredentials()
	if err != nil {
		return err
	}
	change(creds)
	return creds.Save()
}

// Publish complete files only. A failed write leaves the previous version
// intact, and replacing an old, permissive file resets its mode to 0600.
func writePrivateFile(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, "."+name+"-*")
	if err != nil {
		return err
	}
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		return errors.Join(err, os.Remove(tmp.Name()))
	}
	return nil
}

// GetToken returns the token for the given context, or nil.
func (c *Credentials) GetToken(contextName string) *TokenEntry {
	if c == nil || c.Tokens == nil {
		return nil
	}
	return c.Tokens[contextName]
}

// SetToken stores a token for a context.
func (c *Credentials) SetToken(contextName string, entry *TokenEntry) {
	c.Tokens[contextName] = entry
}
