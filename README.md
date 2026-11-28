<img src="assets/icon.svg" width="64" height="64" alt="">

# Hush

A desktop viewer for [sops](https://github.com/getsops/sops)-encrypted secrets. Point it at your
folders, unlock with your age key files and/or a YubiKey, and browse every secret in one window
instead of running `sops -d` file by file.

![Hush showing an item with its fields, git history and removed fields](assets/screenshot.png)

It is read-only: it never writes to your sops files (use **Edit with sops** for changes). Files are
parsed, decrypted and MAC-checked by the sops library itself (`github.com/getsops/sops/v3`); the app
only supplies the keys, through an in-process sops key service, which is how YubiKey PIN and touch
prompts end up in the GUI.

## Features

- **Unlock with age keys, fill the gaps with a YubiKey.** Unlock decrypts everything your age key
  files can open. Items they can't open but that are encrypted to a YubiKey are marked
  *Needs your YubiKey* and can be decrypted one by one or all at once. Works with only age keys,
  only a YubiKey (**Unlock with YubiKey only**, which leaves the age key files unused), or both.
- **Just browse.** Open the vault without any keys: items and field names are shown (sops doesn't
  encrypt keys), and each item says how it can be decrypted, worked out from its recipients.
- **Password-manager layout.** Folders, an item list with search over file and field names, and
  fields grouped by their top-level key. Values stay hidden until revealed; copy, select text,
  Reveal all / Conceal all.
- **Git history.** Each field lists the values it had in the file's earlier commits (its last 200
  commits are read), with the commit that set them; keys that were deleted are shown under
  *Removed fields*. Versions that can't be decrypted or fail sops' integrity check are left out
  and counted.
- **File actions** (⋯ button or right-click): copy path, show in the file manager, open a terminal
  in its folder, open in your editor, or run `sops edit` in a terminal. **Reload from disk** picks
  up the changes afterwards.
- **Several folders and key files**, chosen with your desktop's native file picker.

## Security

- The viewer never writes to your sops files and never writes decrypted values to disk (the
  operating system can still swap the app's memory out, as with any program). **Edit with sops**
  runs `sops edit`, which itself puts a plaintext copy in a temporary file while your editor is
  open.
- **Lock** (or Ctrl+L) forgets decrypted values, loaded keys, unwrapped data keys and the YubiKey
  PIN, and cancels decryption and prompts still pending from that unlock. A YubiKey operation
  already running (such as one waiting for a touch) can't be interrupted: it finishes or times
  out (other decryptions wait for it meanwhile), and its result is thrown away. The vault also
  locks itself after 10 minutes without input (can be turned off in Settings).
- Copied secrets (with the copy button or Ctrl+C on selected text) are removed from the clipboard
  after 30 seconds and on lock, unless something else has been copied since (if the clipboard
  can't be read to check, it is cleared anyway). A clipboard manager that keeps a history will
  still have its own copy. Nothing can be copied out of the PIN field.
- The YubiKey PIN is kept in memory until the vault locks, so each item doesn't ask again. After a
  failed attempt it is forgotten and not tried again, so a typo can't use up the PIN retries.
  With a touch policy of `always` every item still needs a touch; `cached` covers 15 seconds per touch.
- Plugin lines in age key files are ignored, so a YubiKey stub in `keys.txt` never triggers the
  hardware. A key file can itself be age-encrypted to the YubiKey: unlocking then needs one PIN +
  touch and decrypts the keys inside.
- Decrypted values live in ordinary Go memory until they are garbage-collected; they are not
  locked into RAM or wiped.

## Keyboard

| Key | Action |
|---|---|
| Enter | Unlock (on the lock screen) |
| Ctrl+F | Search items and fields |
| Ctrl+C | Copy the selected part of a revealed value (cleared like other copies) |
| ↑ / ↓ | Previous / next item, or action in the ⋯ menu |
| Esc | Close a menu or dialog, or clear the search |
| Ctrl+L | Lock |
| Tab | Move between buttons (focus is outlined) |

Buttons, rows and fields carry names and roles for assistive technology, but Gio, the toolkit
used, doesn't pass them on to Linux screen readers yet.

## Install

Linux (Wayland or X11). Needs Go 1.27.4 or newer, a C compiler and the libraries Gio builds against
found through `pkg-config` (on Arch: `pkgconf`, `wayland`, `libx11`, `libxkbcommon-x11`,
`libxcursor`, `libxfixes`, `mesa` and `vulkan-headers`).

```sh
go build -o target/go/hush .
./target/go/hush ~/infra/secrets ~/work/secrets   # folders are optional and remembered (--help)
```

Started for the first time without folders, it asks you to choose them.

To add it to your app launcher (the desktop entry gets the binary's absolute path, so it works
even if `~/.local/bin` isn't on your desktop session's `PATH`):

```sh
install -Dm755 target/go/hush ~/.local/bin/hush
mkdir -p ~/.local/share/applications
sed "s|^Exec=hush|Exec=$HOME/.local/bin/hush|" rip.alfred.hush.desktop > ~/.local/share/applications/rip.alfred.hush.desktop
install -Dm644 assets/icon.svg ~/.local/share/icons/hicolor/scalable/apps/rip.alfred.hush.svg
```

Used at runtime when available: `age-plugin-yubikey` (YubiKeys), `git` 2.36 or newer
(history), the `sops` CLI (only for **Edit with sops**), an xdg-desktop-portal (native file
pickers), `dbus-send` and `xdg-open` (show in file manager, open files), `fc-match` (to use your system fonts; Go's fonts
otherwise), `$TERMINAL`, and `$VISUAL` for **Open in editor** (terminal editors such as vim, nano
or helix open in a terminal; with no `$VISUAL`, the desktop's default app opens the file).

Settings are stored in `~/.config/hush/config.json`; settings from `~/.config/sops-gui/` (the
app's old name) are picked up once. The default age key file is `$SOPS_AGE_KEY_FILE`, or
`~/.config/sops/age/keys.txt` if it exists.

## Supported files

Anything sops reads by extension: YAML, JSON, dotenv and INI files (`.yaml`, `.yml`, `.json`,
`.env`, `.ini`) up to 1 MB, including files with several key groups (also groups that need both an
age key and the YubiKey; such files offer the YubiKey right away). Files whose MAC doesn't match
(changed outside sops) are refused, as sops does. Post-quantum age keys (`AGE-SECRET-KEY-PQ-1…`)
work too. Only age recipients are used for unlocking; PGP, KMS and Vault keys are not.

A file is recognized as a sops file by its metadata (the `sops` section with its `mac` and
`lastmodified` keys, written out in plain text as sops does). Links to files and folders are
followed; hidden folders, `node_modules` and `target` are skipped. Folders and sops files that
can't be read are listed on the unlock screen.

## Development

```sh
go test ./...        # sops and git must be installed for the round-trip and history tests
go test -race ./...
```

One package:

| File | Contents |
|---|---|
| `sopsfile.go`, `keyservice.go` | Reading and decrypting sops files through the sops library and an in-process key service |
| `keys.go` | Age key files (plain or encrypted) and YubiKey identities |
| `history.go` | Field history and removed fields from git |
| `actions.go` | File manager, terminal and editor actions |
| `session.go` | The unlock / browse / decrypt workflow, on a background worker |
| `ui.go`, `lock.go`, `vault.go`, `detail.go`, `overlays.go`, `settings.go`, `draw.go` | The Gio interface |
| `config.go` | Saved settings |

`ui_test.go` drives the real layout with synthetic mouse and keyboard input through Gio's input
router (clicks, menus, PIN entry, shortcuts, clipboard clearing, idle lock).

## License

[GNU Affero General Public License v3.0](LICENSE) (AGPL-3.0).
