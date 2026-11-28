package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// SopsEdit runs `sops edit` on the file in a terminal (sops decrypts it into $EDITOR).
func SopsEdit(path string) error {
	cmd, err := terminal()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	cmd = append(cmd, cwdFlag(cmd[0], dir)...)
	cmd = append(cmd, execFlag(cmd[0])...)
	return spawn(append(cmd, "sops", "edit", path), dir)
}

// OpenInEditor opens the (encrypted) file in $VISUAL, else the desktop's default app.
func OpenInEditor(path string) error {
	cmd := strings.Fields(os.Getenv("VISUAL"))
	if len(cmd) == 0 {
		cmd = []string{"xdg-open"}
	}
	return spawn(append(cmd, path), filepath.Dir(path))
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
func spawn(cmd []string, dir string) error {
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Dir = dir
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
