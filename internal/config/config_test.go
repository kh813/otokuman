package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadOrInitAndPreserveExisting(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	cfg, created, err := LoadOrInit(cfgPath)
	if err != nil {
		t.Fatalf("LoadOrInit initial failed: %v", err)
	}
	if !created {
		t.Fatal("expected created=true on first call")
	}
	if cfg.Server.Listen != "0.0.0.0:8080" || cfg.Auth.Mode != "none" || cfg.Timezone != "Asia/Tokyo" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	// Customize config file and ensure second LoadOrInit does NOT overwrite it
	custom := strings.ReplaceAll(string(mustRead(t, cfgPath)), "0.0.0.0:8080", "127.0.0.1:9090")
	if err := os.WriteFile(cfgPath, []byte(custom), 0o600); err != nil {
		t.Fatalf("write custom failed: %v", err)
	}

	cfg2, created2, err := LoadOrInit(cfgPath)
	if err != nil {
		t.Fatalf("LoadOrInit second failed: %v", err)
	}
	if created2 {
		t.Fatal("expected created=false when config already exists")
	}
	if cfg2.Server.Listen != "127.0.0.1:9090" {
		t.Fatalf("existing config was overwritten: got listen=%q", cfg2.Server.Listen)
	}
}

func TestConfigValidationGuards(t *testing.T) {
	t.Run("reject public internet IP listen", func(t *testing.T) {
		c := Default()
		c.Server.Listen = "8.8.8.8:8080"
		if err := c.Validate(ValidateOptions{}); err == nil {
			t.Fatal("expected error for public IP listen")
		}
	})

	t.Run("allow 0.0.0.0 and private LAN IP listen", func(t *testing.T) {
		for _, addr := range []string{"0.0.0.0:8080", "127.0.0.1:8080", "192.168.1.50:8080", "10.0.0.5:8080"} {
			c := Default()
			c.Server.Listen = addr
			if err := c.Validate(ValidateOptions{RequireServeAuth: true}); err != nil {
				t.Errorf("expected listen %q to succeed with default auth.mode=none, got: %v", addr, err)
			}
		}
	})

	t.Run("reject external OCR base_url", func(t *testing.T) {
		c := Default()
		c.OCR.BaseURL = "https://api.openai.com/v1"
		if err := c.Validate(ValidateOptions{}); err == nil {
			t.Fatal("expected error for external OCR URL")
		}
	})

	t.Run("cf_access requires team_domain and audience on serve", func(t *testing.T) {
		c := Default()
		c.Auth.Mode = "cf_access"
		if err := c.Validate(ValidateOptions{RequireServeAuth: true}); err == nil {
			t.Fatal("expected error for cf_access without configured team_domain/audience")
		}
		c.Auth.TeamDomain = "myteam.cloudflareaccess.com"
		c.Auth.Audience = "aud-123"
		if err := c.Validate(ValidateOptions{RequireServeAuth: true}); err != nil {
			t.Fatalf("expected valid cf_access config to succeed, got: %v", err)
		}
	})

	t.Run("reject raw webhook URL in destination env", func(t *testing.T) {
		c := Default()
		c.Notify.Destinations[0].Env = "https://chat.googleapis.com/v1/spaces/xxx"
		if err := c.Validate(ValidateOptions{}); err == nil {
			t.Fatal("expected error when raw URL is placed in env field")
		}
	})

	t.Run("reject prerelease apply_channel", func(t *testing.T) {
		c := Default()
		c.Update.ApplyChannel = "prerelease"
		if err := c.Validate(ValidateOptions{}); err == nil {
			t.Fatal("expected error when update.apply_channel is prerelease")
		}
	})

	t.Run("reject non-JST timezone", func(t *testing.T) {
		c := Default()
		c.Timezone = "UTC"
		if err := c.Validate(ValidateOptions{}); err == nil {
			t.Fatal("expected error for non-JST timezone")
		}
	})

	t.Run("reject unsupported webhook destination type", func(t *testing.T) {
		c := Default()
		c.Notify.Destinations[0].Type = "discord"
		if err := c.Validate(ValidateOptions{}); err == nil {
			t.Fatal("expected error for unsupported destination type discord")
		}
	})
}

func TestConfigExampleFileIsValid(t *testing.T) {
	examplePath := filepath.Join("..", "..", "config.yaml.example")
	cfg, created, err := LoadOrInit(examplePath)
	if err != nil {
		t.Fatalf("config.yaml.example failed LoadOrInit/Validate: %v", err)
	}
	if created {
		t.Fatal("expected config.yaml.example to already exist")
	}
	if cfg.Server.Listen != "0.0.0.0:8080" || cfg.Auth.Mode != "none" || cfg.Timezone != "Asia/Tokyo" {
		t.Fatalf("unexpected values in config.yaml.example: %+v", cfg)
	}
}

func TestSaveUsesTwoSpaceIndentAndLoadsFourSpaceYAML(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")

	cfg := Default()
	cfg.OCR.Provider = "rapidocr"
	cfg.OCR.Model = "qwen2.5:3b"
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	raw := string(mustRead(t, cfgPath))
	if !strings.Contains(raw, "\n  provider: rapidocr\n") {
		t.Fatalf("expected 2-space indent in saved config.yaml, got:\n%s", raw)
	}

	// Also ensure legacy 4-space indented YAML continues to load cleanly
	fourSpace := strings.Join([]string{
		"server:",
		"    listen: 0.0.0.0:8080",
		"auth:",
		"    mode: none",
		"ocr:",
		"    provider: rapidocr",
		"    base_url: http://127.0.0.1:11434",
		"    model: qwen2.5:3b",
		"    python_bin: '/tmp/venv/bin/python3'",
		"timezone: Asia/Tokyo",
		"",
	}, "\n")
	legacyPath := filepath.Join(dir, "legacy4.yaml")
	if err := os.WriteFile(legacyPath, []byte(fourSpace), 0o600); err != nil {
		t.Fatalf("write legacy4.yaml: %v", err)
	}
	loaded, _, err := LoadOrInit(legacyPath)
	if err != nil {
		t.Fatalf("LoadOrInit 4-space YAML failed: %v", err)
	}
	if loaded.OCR.Provider != "rapidocr" || loaded.OCR.PythonBin != "/tmp/venv/bin/python3" {
		t.Fatalf("unexpected loaded OCR config: %+v", loaded.OCR)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return b
}
