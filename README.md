<img src="assets/icon.svg" width="64" height="64" alt="">

# Hush

A read-only desktop viewer for [sops](https://github.com/getsops/sops)-encrypted secrets. Point it
at your folders, unlock with age key files and/or a YubiKey, and browse every secret in one window
instead of running `sops -d` file by file.

![Hush showing an item with its fields, git history and removed fields](assets/screenshot.png)

> [!CAUTION]
> Vibecoded, unaudited, your risk. Code, notes and docs were written by an AI (Claude Fable 5.2) in
> conversation with the author, and checked by its test suite and several review rounds. Nothing
> leaves your system: Hush makes no network connections, has no telemetry and uses no AI at
> runtime (only **Edit with sops** runs the `sops` CLI, which talks to a cloud KMS if your files
> use one). A mistake could still show a wrong value, or keep a secret in memory or on the
> clipboard longer than described. Read what you run. No warranty, no support.

## Features

- **Age keys and/or a YubiKey.** Unlock decrypts what your age keys can open; items that need the
  YubiKey are marked and decrypted one by one or all at once.
- **Browse without keys.** Item and field names are visible (sops doesn't encrypt keys), along
  with which keys can decrypt each item.
- **Password-manager layout.** Folders, search over file and field names, values hidden until
  revealed, copy with automatic clipboard clearing.
- **Git history.** Earlier values of each field (last 200 commits) and fields that were removed.
- **File actions.** Show in file manager, open a terminal or your editor, or run `sops edit`.
- **Live updates.** Files that change, appear or disappear are picked up within seconds,
  without locking.

Decryption and MAC checks are done by the sops library itself; Hush only supplies the keys,
through an in-process sops key service.

## Security

- Never writes to your sops files or writes decrypted values to disk. (**Edit with sops** runs
  `sops edit`, which keeps a plaintext temp file while your editor is open.)
- **Lock** (Ctrl+L, or after 10 idle minutes) forgets decrypted values, keys, data keys and the
  YubiKey PIN, and cancels pending work. A YubiKey operation already waiting for a touch can't be
  interrupted; its result is discarded.
- Copied secrets are cleared from the clipboard after 30 seconds and on lock, unless something
  else was copied since. Clipboard managers keep their own copy.
- The YubiKey PIN is kept until lock. After a wrong PIN it's forgotten and not retried, so a typo
  can't burn retries.
- Plugin lines in age key files are ignored, so a YubiKey stub in `keys.txt` never touches the
  hardware. Key files may themselves be age-encrypted to the YubiKey.
- Decrypted values are ordinary Go memory: not locked into RAM, not wiped, and can be swapped out.

## Install

Linux (Wayland or X11).

**Arch Linux** (package `hush-sops`; the AUR names `hush*` belong to other programs):

```sh
git clone https://github.com/knappancash/hush.git
cd hush/packaging/arch && makepkg -si
```

**Nix:**

```sh
nix run github:knappancash/hush
```

or as a flake input (`inputs.hush.packages.${system}.default`, or `overlays.default` for
`pkgs.hush`). It brings `git`, `sops` and `age-plugin-yubikey` along. YubiKeys need
`services.pcscd.enable = true` on NixOS; outside NixOS, start it through
[nixGL](https://github.com/nix-community/nixGL).

**AppImage** (x86_64, built on Debian 12, so it runs there and on newer distributions): download
`hush-v*-x86_64.AppImage` from the [releases](https://github.com/knappancash/hush/releases),
`chmod +x` it and run it. Gear Lever or AppImageUpdate can update it in place.

**Prebuilt binary** (same requirements), from the same releases:

```sh
tar xf hush-v*-linux-x86_64.tar.gz && cd hush-v*-linux-x86_64
make install PREFIX=~/.local       # or: sudo make install
```

**From source:** needs Go 1.27.4+, a C compiler, `make`, and `pkg-config` with wayland, libx11,
libxkbcommon-x11, libxcursor, libxfixes, libglvnd and vulkan-headers.

```sh
make && make install PREFIX=~/.local
```

`make uninstall` with the same `PREFIX` removes it.

### Usage

```sh
hush ~/infra/secrets ~/work/secrets   # folders are remembered; without any, it asks
```

Optional at runtime: `age-plugin-yubikey` (YubiKey), `git` 2.36+ (history), `sops` (Edit with
sops), xdg-desktop-portal (file pickers), `xdg-open` and `dbus-send` (file actions), `fc-match`
(system fonts), `$TERMINAL` and `$VISUAL`.

Settings live in `~/.config/hush/config.json`. The default age key file is `$SOPS_AGE_KEY_FILE` or
`~/.config/sops/age/keys.txt`.

| Key | Action |
|---|---|
| Enter | Unlock |
| Ctrl+F | Search |
| Ctrl+C | Copy the selected part of a revealed value |
| ↑ / ↓ | Previous / next item or menu entry; in a text field, its start / end |
| Ctrl+Backspace / Ctrl+Delete | Delete the word before / after the cursor |
| Esc | Close a menu or dialog, or clear the search |
| Ctrl+L | Lock |

## Supported files

YAML, JSON, dotenv and INI sops files up to 1 MB, recognized by their `sops` metadata, including
files with several key groups. Files with a bad MAC are refused, as sops does. Only age recipients
are used (post-quantum `AGE-SECRET-KEY-PQ-1…` keys included); PGP, KMS and Vault keys are not.
Hidden folders, `node_modules` and `target` are skipped.

## Development

```sh
go test ./...        # needs sops and git
go test -race ./...
```

| File | Contents |
|---|---|
| `sopsfile.go`, `keyservice.go` | Decrypting sops files through the sops library and an in-process key service |
| `keys.go` | Age key files and YubiKey identities |
| `history.go` | Field history from git |
| `scan.go`, `item.go` | Finding sops files in the folders; the item model |
| `session.go` | Unlock / browse / decrypt workflow on a background worker |
| `actions.go` | File manager, terminal and editor actions |
| `config.go` | Saved settings |
| `ui.go`, `lock.go`, `vault.go`, `detail.go`, `overlays.go`, `settings.go`, `draw.go` | Gio interface |

`ui_test.go` drives the real layout with synthetic input through Gio's router.

**Releasing:** bump `pkgver` in `packaging/arch/PKGBUILD` and `version` in `package.nix`; if
`go.mod` changed, set `vendorHash` to `lib.fakeHash`, run `nix build` and paste the reported hash.
Then push a `vX.Y.Z` tag; `.forgejo/workflows/release.yml` publishes to Forgejo and GitHub.

## License

[AGPL-3.0](LICENSE)
