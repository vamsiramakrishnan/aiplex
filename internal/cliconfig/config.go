// Package cliconfig re-exports pkg/cliconfig for existing internal/ and cmd/
// callers. New code should import pkg/cliconfig directly.
package cliconfig

import pkgcliconfig "github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"

// EnvEnterpriseConfig overrides the OS-managed enterprise config path.
const EnvEnterpriseConfig = pkgcliconfig.EnvEnterpriseConfig

type (
	Config      = pkgcliconfig.Config
	Context     = pkgcliconfig.Context
	Credentials = pkgcliconfig.Credentials
	TokenEntry  = pkgcliconfig.TokenEntry
)

var (
	ErrNoContext = pkgcliconfig.ErrNoContext
	ErrNotFound  = pkgcliconfig.ErrNotFound
)

func EnterpriseConfigPath() string           { return pkgcliconfig.EnterpriseConfigPath() }
func SetContextOverride(name string)         { pkgcliconfig.SetContextOverride(name) }
func ContextOverride() string                { return pkgcliconfig.ContextOverride() }
func SetReadOnly() (restore func())          { return pkgcliconfig.SetReadOnly() }
func Dir() (string, error)                   { return pkgcliconfig.Dir() }
func Load() (*Config, error)                 { return pkgcliconfig.Load() }
func LoadCredentials() (*Credentials, error) { return pkgcliconfig.LoadCredentials() }
