<img src="assets/icon.svg" width="64" height="64" alt="">

# sops-gui

Created in [T3 Code](https://t3.codes).

A small desktop viewer for [sops](https://github.com/getsops/sops)-encrypted files. Point it at
your folders, unlock with your age key files and/or your YubiKey, and browse every secret in one
window instead of running `sops -d` file by file. It is read-only: nothing is written back.

Written in Go with [Gio](https://gioui.org). Files are read, decrypted and MAC-checked by the sops
library itself (`github.com/getsops/sops/v3`); the app only supplies the keys, through an
in-process sops key service, so YubiKey PIN and touch prompts appear in the GUI.

## Build and run

```sh
go build -o target/go/sops-gui .
./target/go/sops-gui ~/Projects/nix-config ~/work/secrets   # folders are optional and remembered
go test ./...                                                # needs sops and git for the round-trip tests
```

Needs a C compiler plus the Wayland/X11 and Vulkan/OpenGL headers Gio uses. At runtime:
`age-plugin-yubikey` for YubiKeys, the `sops` CLI only for **Edit with sops**, and an
xdg-desktop-portal for the native file pickers. Settings live in `~/.config/sops-gui/config.json`.

One package: `sopsfile.go`, `keyservice.go`, `keys.go`, `history.go` and `actions.go` are the sops
and key handling, `session.go` the unlock/decrypt workflow, `ui.go` and `draw.go` the Gio front end.
`ui_test.go` drives the real layout with synthetic clicks through Gio's input router.

## How it works

- **Unlock** decrypts everything your age key files can open. Items they can't open but that
  are encrypted to a YubiKey (sops lists recipients in plain text) are marked *Needs your
  YubiKey*: decrypt them one by one, or all at once with **Decrypt N with YubiKey**. Works with
  only age keys, only a YubiKey (**Unlock with YubiKey only**, or no key files set), or both.
- **Just browse, decrypt later** (on the unlock screen) opens the vault without any keys: items
  and field names are listed, and each item offers the right way to decrypt it (age keys or
  YubiKey, worked out from the file's recipients) or says that none of your keys can.
- **File actions** (the three-dot button on an item, or right-click in the list): copy the path, show it
  in the file manager (freedesktop FileManager1), open a terminal in its folder (`$TERMINAL`,
  else a common one), open it in `$VISUAL` or the default app, or run `sops edit` in a terminal.
- Files show up as items grouped by folder, each item's fields grouped by their top-level key.
  Field names are shown before decrypting (sops doesn't encrypt keys), so you can search and
  browse without touching the YubiKey.
- Finds every `.yaml`/`.yml`/`.json` file with sops metadata under the chosen folders
  (skipping hidden directories, `node_modules` and `target`). Folders and key files are set in
  **Settings** (gear icon); **Add folders…** and **Add key files…** open the desktop's native
  picker (via the xdg-desktop-portal).
- **Age key files**: the `AGE-SECRET-KEY-…` lines from every key file (default
  `$SOPS_AGE_KEY_FILE` or `~/.config/sops/age/keys.txt`). Plugin lines are ignored, so a YubiKey
  stub in the same file never triggers the hardware.
- **Age key file encrypted to the YubiKey**: if a key file is itself age-encrypted, unlocking
  decrypts it with the YubiKey (PIN + one touch) and then decrypts every sops file with the keys inside.
  Create one with `age -e -a -r <your age1yubikey… recipient> -o keys.txt.age keys.txt`.
- **YubiKey**: identities come from `age-plugin-yubikey --identity`. The PIN is asked in a dialog
  and kept in memory until **Lock**. Each decryption needs a touch if the key's touch policy is
  `always`; with `cached` one touch covers 15 seconds. **Decrypt everything the YubiKey can right
  after unlocking** in Settings sends all such items to it right away.
- The sops MAC is verified; a file that fails it is flagged "Integrity check failed".
- **Git history**: if the file is in a git repository, each field lists the values it had in
  earlier commits (newest first, with the commit that set each one), like a password manager's
  password history. For items opened with age keys this loads automatically; for items opened
  with the YubiKey use **Load git history** in the item footer. sops keeps the same data key across edits, so older
  versions usually decrypt without another touch.
- **Removed fields**: keys that exist in earlier commits but not in the current file are listed
  under *Removed fields* with their last value, the commit that removed them, and any values
  they had before that.
- Values are masked until you click them (or use **Reveal all**). **Copy** puts a value on
  the clipboard. **Lock** forgets every decrypted value, the loaded keys and the PIN.

YAML, JSON, dotenv and INI files are supported (whatever sops supports, by file extension), as are
multiple key groups. Only age keys are used for unlocking; PGP/KMS/Vault keys are not.
