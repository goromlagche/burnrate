# Install burnrate (for coding agents)

Follow these steps when a user asks you to install burnrate. Ask before you edit any file the user owns.

## Rules

- Never print, copy or log `~/.claude/.credentials.json`, `~/.codex/auth.json`, `~/.gemini/antigravity-cli/antigravity-oauth-token` or the macOS Keychain item.
- Do not guess the Codex credit price. Ask the user.
- Stop and report if a step fails. Do not work around it.

## 1. Install the binary

Use the first option that fits. Do not install Go only for this.

- **Go 1.22 or later is installed** (`go version`):
  ```sh
  go install github.com/goromlagche/burnrate@latest
  BURNRATE="$(go env GOPATH)/bin/burnrate"
  ```
- **Arch Linux** (`command -v pacman`): build the package from the repo.
  ```sh
  git clone --depth 1 https://github.com/goromlagche/burnrate /tmp/burnrate-src
  cd /tmp/burnrate-src/contrib/arch && makepkg -si
  BURNRATE=/usr/bin/burnrate
  ```
  `makepkg -si` asks for the user's sudo password. Let the user run it.
- **Nix** (`command -v nix`):
  ```sh
  nix profile install github:goromlagche/burnrate
  BURNRATE="$(command -v burnrate)"
  ```
- **Otherwise:** download the release tarball for the system (`uname -s`, `uname -m`: linux or darwin, amd64 or arm64) from https://github.com/goromlagche/burnrate/releases/latest, check it against `checksums.txt`, and put `burnrate` in `~/.local/bin`. Set `BURNRATE=~/.local/bin/burnrate`.

On macOS, also check `xcode-select -p`. If that fails, ask the user to run `xcode-select --install`: the menu bar app is built on install.

## 2. Start it

```sh
"$BURNRATE" install
```

Success prints `installed:` and one line per tool, for example `$12.40 78%` and `$2.35 5%`.

- **Linux:** this starts the systemd user timer `burnrate.timer`. It runs every 15 seconds.
- **macOS:** this builds the menu bar app and starts it at login. Tell the user to choose **Always Allow** when macOS asks for the `Claude Code-credentials` Keychain item.

## 3. Show it in the bar (Linux)

Find the bar: `pgrep -a waybar`, `pgrep -a i3status` or `pgrep -a plasmashell`. Ask the user before you edit its config.

Add a module for each tool the user has: Claude Code (`~/.claude`), Codex (`~/.codex`), OpenCode (`~/.local/share/opencode/opencode.db`) and agy (`~/.gemini/antigravity-cli`). A module for a missing tool stays hidden, so extra ones do no harm.

- **Waybar:** copy the modules from [`contrib/waybar/config.jsonc`](contrib/waybar/config.jsonc) into the user's config. Add `"custom/claude"`, `"custom/codex"`, `"custom/opencode"` and `"custom/agy"` to a modules list. If the user's CSS styles modules by id, add `#custom-opencode` and `#custom-agy` next to `#custom-claude`. Reload with `pkill -SIGUSR2 waybar`. The icons need a Nerd Font.
- **i3status:** set `markup = "pango"` in `general`. Add `read_file` blocks for `~/.cache/burnrate/claude.txt`, `codex.txt`, `opencode.txt` and `agy.txt`, with absolute paths.
- **KDE Plasma 6:** `burnrate install` already installed the widget. Tell the user to right-click the panel, choose **Add Widgets**, and add **burnrate**. It uses the Plasma theme's colors.
- **Other bars:** each run writes `~/.cache/burnrate/<tool>.json` as `{"text", "tooltip", "class"}`, for each tool that shows.

macOS needs no step here. The menu bar shows one item per tool.

## 4. Optional: Codex dollars

Codex reports its monthly cap in credits. Ask the user for the price of one credit. Then write `~/.config/burnrate/config.json`:

```json
{ "codex_credit_usd": 0.05 }
```

Replace `0.05` with the price the user gives.

## 5. Optional: several Claude accounts

If `burnrate install` printed "Found N Claude Code config dirs", the user has several accounts. Also check their shell config and aliases for `CLAUDE_CONFIG_DIR`. Ask for a short name for each account, for example `work` and `personal`. Add them to `~/.config/burnrate/config.json`, next to any keys already there:

```json
{
  "claude_accounts": [
    { "name": "work",     "dir": "~/.claude" },
    { "name": "personal", "dir": "~/.claude-personal" }
  ]
}
```

Use the user's real dirs. Run `burnrate --text` to check: it prints the bar line with the account tag, for example `Claude $27.30 W 19%`.

## 6. Optional: turn tools off, or hide idle ones

Ask the user. Add to `~/.config/burnrate/config.json`, next to any keys already there:

```json
{ "disabled": ["codex"], "hide_idle_after_hours": 6 }
```

- `disabled` turns a tool off: `claude`, `codex`, `opencode` or `agy`.
- `hide_idle_after_hours` shows a tool only if the user used it in that many hours.

## 7. Optional: Vorssaint (macOS)

If the user runs [Vorssaint](https://github.com/vorssaint/vorssaint-utils), offer to show burnrate in its Command Bar.

Link burnrate as `burnrate-text`. Under that name it prints one line and ignores the text Vorssaint passes:

```sh
mkdir -p ~/.local/bin
ln -sf "$BURNRATE" ~/.local/bin/burnrate-text
~/.local/bin/burnrate-text ""   # prints: Claude $12.40 78% · Codex $2.35 5%
```

Then tell the user to add it in Vorssaint. Do not edit Vorssaint's settings yourself:

1. Add a Command Bar script named `burn`.
2. Set the destination to `~/.local/bin/burnrate-text`.
3. Turn on running without an argument.
4. Type `burn` in the Command Bar.

## 8. Verify

```sh
"$BURNRATE" --json | head -20
```

Expect `days`, `claude`, `codex` and `agy` keys. The quota fields can be empty if the user is not logged in to a tool. `ls ~/.cache/burnrate/` shows one `.json` file per tool on the bar.

## Remove

```sh
"$BURNRATE" uninstall
```
