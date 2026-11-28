package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// ShowInFiles shows the file selected in the file manager (freedesktop FileManager1 over
// D-Bus), or opens its folder if no file manager answers.
func ShowInFiles(path string) error {
	err := exec.Command("dbus-send", "--session", "--print-reply",
		"--dest=org.freedesktop.FileManager1", "--type=method_call",
		"/org/freedesktop/FileManager1", "org.freedesktop.FileManager1.ShowItems",
		"array:string:"+fileURI(path), "string:").Run()
	if err == nil {
		return nil
	}
	return spawn([]string{"xdg-open", filepath.Dir(path)}, "")
}

// OpenTerminal opens a terminal in the file's folder.
func OpenTerminal(path string) error {
	cmd, err := terminal()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	return spawn(append(cmd, cwdFlag(cmd[0], dir)...), dir)
}

// SopsEdit runs `sops edit` on the file in a terminal (sops decrypts it into $EDITOR), with
// the app's age key file if that's what sops needs to find it (see sopsKeyFile).
func SopsEdit(path string, keyFiles []string) error {
	if _, err := exec.LookPath("sops"); err != nil {
		return errors.New("the sops command isn't installed")
	}
	cmd, err := terminal()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	cmd = append(cmd, cwdFlag(cmd[0], dir)...)
	cmd = append(cmd, execFlag(cmd[0])...)
	var env []string
	if f := sopsKeyFile(os.Getenv("SOPS_AGE_KEY_FILE"), keyFiles, IsEncrypted); f != "" {
		env = append(os.Environ(), "SOPS_AGE_KEY_FILE="+f)
	}
	return spawnEnv(append(cmd, "sops", "edit", path), dir, env)
}

// sopsKeyFile is the key file to point sops at: the single plain key file set in the app,
// unless $SOPS_AGE_KEY_FILE already names one. With several, or ones encrypted to the
// YubiKey, sops uses its own configuration.
func sopsKeyFile(env string, keyFiles []string, encrypted func(string) bool) string {
	if env != "" {
		return ""
	}
	var plain []string
	for _, f := range keyFiles {
		if !encrypted(f) {
			plain = append(plain, f)
		}
	}
	if len(plain) != 1 {
		return ""
	}
	return plain[0]
}

// terminalEditors run in a terminal (as does emacs -nw); other editors in $VISUAL are taken
// to be graphical.
var terminalEditors = map[string]bool{
	"vi": true, "vim": true, "nvim": true, "nano": true, "micro": true, "hx": true, "helix": true,
	"kak": true, "mg": true, "ne": true, "joe": true, "jed": true, "ed": true,
}

// inTerminal reports whether an editor command needs a terminal.
func inTerminal(editor []string) bool {
	return terminalEditors[filepath.Base(editor[0])] || slices.Contains(editor, "-nw")
}

// OpenInEditor opens the (encrypted) file in $VISUAL (in a terminal if it's a terminal
// editor), else the desktop's default app.
func OpenInEditor(path string) error {
	editor := strings.Fields(os.Getenv("VISUAL"))
	dir := filepath.Dir(path)
	if len(editor) == 0 {
		return spawn([]string{"xdg-open", path}, dir)
	}
	if !inTerminal(editor) {
		return spawn(append(editor, path), dir)
	}
	cmd, err := terminal()
	if err != nil {
		return err
	}
	cmd = append(cmd, cwdFlag(cmd[0], dir)...)
	cmd = append(cmd, execFlag(cmd[0])...)
	return spawn(append(append(cmd, editor...), path), dir)
}

// terminal is $TERMINAL, else the first common terminal that is installed.
func terminal() ([]string, error) {
	if t := strings.Fields(os.Getenv("TERMINAL")); len(t) > 0 {
		return t, nil
	}
	for _, t := range []string{"xdg-terminal-exec", "ghostty", "kitty", "foot", "alacritty", "wezterm", "gnome-terminal", "konsole", "ptyxis", "xterm"} {
		if _, err := exec.LookPath(t); err == nil {
			return []string{t}, nil
		}
	}
	return nil, fmt.Errorf("no terminal found; set $TERMINAL")
}

// cwdFlag is each terminal's working directory flag. Needed because some (ghostty,
// gnome-terminal) hand new windows to a running instance that ignores the spawned cwd.
func cwdFlag(terminal, dir string) []string {
	switch filepath.Base(terminal) {
	case "ghostty":
		// A single-instance ghostty ignores --working-directory, so open a separate one.
		return []string{"--gtk-single-instance=false", "--working-directory=" + dir}
	case "alacritty", "foot", "footclient", "gnome-terminal", "ptyxis", "kgx":
		return []string{"--working-directory=" + dir}
	case "kitty":
		return []string{"--directory=" + dir}
	case "konsole":
		return []string{"--workdir", dir}
	}
	return nil
}

// execFlag is how each terminal is told to run a command.
func execFlag(terminal string) []string {
	switch filepath.Base(terminal) {
	case "kitty", "foot", "footclient", "xdg-terminal-exec":
		return nil
	case "wezterm":
		return []string{"start", "--"}
	case "gnome-terminal", "kgx", "ptyxis":
		return []string{"--"}
	}
	return []string{"-e"}
}

// spawn starts a program detached from the app and reaps it when it exits.
func spawn(cmd []string, dir string) error { return spawnEnv(cmd, dir, nil) }

// spawnEnv starts cmd in dir, detached, with env (nil: the app's own environment).
func spawnEnv(cmd []string, dir string, env []string) error {
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Dir, c.Env = dir, env
	if err := c.Start(); err != nil {
		return fmt.Errorf("%s: %w", cmd[0], err)
	}
	go c.Wait()
	return nil
}

// fileURI is a file:// URI with everything but unreserved characters and / percent-encoded.
func fileURI(path string) string {
	var b strings.Builder
	b.WriteString("file://")
	for _, c := range []byte(path) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', strings.IndexByte("-._~/", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
