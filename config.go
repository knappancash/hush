package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// appConfig is what the app remembers between runs.
type appConfig struct {
	Roots             []string `json:"roots"`
	KeyFiles          []string `json:"key_files"`
	YubiKeyDecryptAll bool     `json:"yubikey_decrypt_all"`
	// DisableAutoLock turns off locking after idleLock without input (on by default).
	DisableAutoLock bool `json:"disable_auto_lock"`
}

func configPath() string { return configFile("hush") }

// configFile is the config file in the app's folder under the user's config directory.
func configFile(app string) string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, app, "config.json")
}

func loadConfig() appConfig {
	var c appConfig
	data, err := os.ReadFile(configPath())
	if errors.Is(err, os.ErrNotExist) {
		// Settings from before the app was renamed (from sops-gui) are copied over once.
		if data, err = os.ReadFile(configFile("sops-gui")); err == nil {
			defer func() { saveConfig(c) }()
		}
	}
	if err == nil {
		json.Unmarshal(data, &c)
	}
	if f := defaultKeyFile(); c.KeyFiles == nil && f != "" {
		c.KeyFiles = []string{f}
	}
	return c
}

// saveConfig writes the settings to a temporary file first, so a crash never leaves half a
// config behind.
func saveConfig(c appConfig) error {
	p := configPath()
	if p == "" {
		return errors.New("no config folder")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// A temporary file of its own, so two running copies of the app can't mix their writes.
	f, err := os.CreateTemp(filepath.Dir(p), "config-*.json")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), p)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// defaultKeyFile is where sops looks for age keys.
// Without $SOPS_AGE_KEY_FILE, sops' default is only used if it exists, so a YubiKey-only
// setup isn't offered an Unlock that can only fail.
func defaultKeyFile() string {
	if f := os.Getenv("SOPS_AGE_KEY_FILE"); f != "" {
		return f
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	f := filepath.Join(cfg, "sops", "age", "keys.txt")
	if _, err := os.Stat(f); err != nil {
		return ""
	}
	return f
}
