package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// appConfig is what the app remembers between runs.
type appConfig struct {
	Roots             []string `json:"roots"`
	KeyFiles          []string `json:"key_files"`
	YubiKeyDecryptAll bool     `json:"yubikey_decrypt_all"`
}

func configPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "sops-gui", "config.json")
}

func loadConfig() appConfig {
	var c appConfig
	if data, err := os.ReadFile(configPath()); err == nil {
		json.Unmarshal(data, &c)
	}
	if c.KeyFiles == nil {
		c.KeyFiles = []string{defaultKeyFile()}
	}
	return c
}

func saveConfig(c appConfig) error {
	p := configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o600)
}

// defaultKeyFile is where sops looks for age keys.
func defaultKeyFile() string {
	if f := os.Getenv("SOPS_AGE_KEY_FILE"); f != "" {
		return f
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(cfg, "sops", "age", "keys.txt")
}
