package cliconfig

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestConfigRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Contexts) != 0 {
		t.Errorf("expected empty contexts, got %d", len(cfg.Contexts))
	}

	cfg.SetContext("dev", "http://localhost:8080", "my-project", "us-central1", "dev.example.com")
	cfg.SetContext("prod", "https://aiplex.example.com", "prod-project", "europe-west1", "aiplex.example.com")

	if cfg.CurrentContext != "prod" {
		t.Errorf("expected current=prod, got %s", cfg.CurrentContext)
	}

	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(tmp, ".aiplex", "config.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Errorf("expected 0600 permissions, got %o", info.Mode().Perm())
	}

	cfg2, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.CurrentContext != "prod" {
		t.Errorf("expected prod, got %s", cfg2.CurrentContext)
	}
	if len(cfg2.Contexts) != 2 {
		t.Errorf("expected 2 contexts, got %d", len(cfg2.Contexts))
	}
	if cfg2.Contexts["dev"].URL != "http://localhost:8080" {
		t.Errorf("dev URL mismatch: %s", cfg2.Contexts["dev"].URL)
	}
}

func TestConfigCurrent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	_, err = cfg.Current()
	if err != ErrNoContext {
		t.Errorf("expected ErrNoContext, got %v", err)
	}

	cfg.SetContext("test", "http://localhost", "", "", "")
	ctx, err := cfg.Current()
	if err != nil {
		t.Fatal(err)
	}
	if ctx.Name != "test" {
		t.Errorf("expected test, got %s", ctx.Name)
	}
}

func TestCredentialsRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)

	if _, err := Dir(); err != nil {
		t.Fatal(err)
	}

	creds, err := LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}

	creds.SetToken("dev", &TokenEntry{
		AccessToken: "test-token-123",
		TokenType:   "bearer",
	})

	if err := creds.Save(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(tmp, ".aiplex", "credentials.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Errorf("expected 0600, got %o", info.Mode().Perm())
	}

	creds2, err := LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	entry := creds2.GetToken("dev")
	if entry == nil {
		t.Fatal("expected token for dev")
	}
	if entry.AccessToken != "test-token-123" {
		t.Errorf("token mismatch: %s", entry.AccessToken)
	}

	if creds2.GetToken("nonexistent") != nil {
		t.Error("expected nil for nonexistent context")
	}
}

func TestEnterpriseConfigFallback(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	entPath := filepath.Join(tmp, "enterprise-config.json")
	if err := os.WriteFile(entPath, []byte(`{"current_context":"corp","contexts":{"corp":{"name":"corp","url":"https://ai.corp.example.com"}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvEnterpriseConfig, entPath)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CurrentContext != "corp" || cfg.Contexts["corp"] == nil || cfg.Contexts["corp"].URL != "https://ai.corp.example.com" {
		t.Fatalf("expected enterprise context fallback, got %+v", cfg)
	}

	cfg.SetContext("local", "http://127.0.0.1:8080", "", "", "")
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	cfg2, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.CurrentContext != "local" || cfg2.Contexts["corp"] == nil {
		t.Fatalf("expected user current=local while keeping enterprise corp context, got %+v", cfg2)
	}
}

func TestContextChangesUnderOneCommandOverride(t *testing.T) {
	for _, tt := range []struct{ name, remove, want string }{
		{"remove temporary", "temp", "saved"},
		{"remove saved", "saved", ""},
		{"remove other", "other", "saved"},
		{"activate temporary", "", "temp"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv(EnvEnterpriseConfig, filepath.Join(home, "missing"))
			original := ContextOverride()
			t.Cleanup(func() { SetContextOverride(original) })
			c := &Config{Contexts: map[string]*Context{}}
			for _, name := range []string{"other", "temp", "saved"} {
				c.SetContext(name, "https://"+name+".example", "", "", "")
			}
			if err := c.Save(); err != nil {
				t.Fatal(err)
			}
			SetContextOverride("temp")
			c, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if tt.remove == "" {
				c.SetContext("temp", "https://temp.example", "new-project", "", "")
			} else {
				c.DeleteContext(tt.remove)
			}
			if err := c.Save(); err != nil {
				t.Fatal(err)
			}
			SetContextOverride("")
			c, err = Load()
			if err != nil {
				t.Fatal(err)
			}
			if c.CurrentContext != tt.want || c.Contexts[tt.remove] != nil {
				t.Fatalf("saved settings: %+v", c)
			}
		})
	}
}

func TestConfigNullContextRejected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"current_context":"dev","contexts":{"dev":null}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("accepted null context")
	}
}

func TestReplacePrivateFileRepairsPermissionsAndCleansFailedWrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(path, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(dir, "credentials.json", []byte("new")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	if err := os.Mkdir(filepath.Join(dir, "blocked"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(dir, "blocked", []byte("temporary")); err == nil {
		t.Fatal("replaced a directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("failed save left temporary files: %v %v", entries, err)
	}
}
