# Configuration

All settings live in `~/.config/burnrate/config.json`. Every key is optional.

```json
{
  "disabled": ["codex"],
  "hide_idle_after_hours": 6,
  "codex_credit_usd": 0.05,
  "claude_accounts": [
    { "name": "work",     "dir": "~/.claude" },
    { "name": "personal", "dir": "~/.claude-personal" }
  ]
}
```

| Key | What it does |
| --- | --- |
| `disabled` | Modules to turn off (`claude`, `codex`, `opencode`, `agy`) |
| `hide_idle_after_hours` | Hide a tool you have not used for this many hours |
| `codex_credit_usd` | Price of one Codex credit, to show the monthly cap in dollars |
| `claude_accounts` | Several Claude Code config dirs (`CLAUDE_CONFIG_DIR`) |
| `theme` | `"light"` for a light bar; the default colors are for dark bars |

## Light bars

```json
{ "theme": "light" }
```

The default status colors are bright, for dark bars. On a light bar, `"light"` uses darker green, amber and red that stay readable. The cost and plain text always take your bar's own text color.

## Codex dollars

```json
{ "codex_credit_usd": 0.05 }
```

Codex reports credits, not dollars. Set the price of one credit to see the cap in dollars. `0.05` is an example; use your own price.

## Turn a module off

```json
{ "disabled": ["codex"] }
```

Names: `claude`, `codex`, `opencode`, `agy`. A module that is off is not read or fetched, and its files in `~/.cache/burnrate/` are removed, so Waybar hides it.

## Show only what you use now

```json
{ "hide_idle_after_hours": 6 }
```

A module shows only if you used the tool in the last 6 hours. It comes back on the next run after you use the tool again.

- Last use is the newest write to the tool's logs.
- For OpenCode, it is the newest reply, since OpenCode also writes when it imports other tools' sessions.
- A hidden module's files are removed, so Waybar hides it.
- Without the key, every tool you have shows.

## Several Claude accounts

If you run Claude Code with more than one `CLAUDE_CONFIG_DIR` (for example work and personal), list them:

```json
{
  "claude_accounts": [
    { "name": "work",     "dir": "~/.claude" },
    { "name": "personal", "dir": "~/.claude-personal" }
  ]
}
```

- `burnrate install` finds your Claude Code config dirs and prints this list for you to paste.
- `dir` takes `~/` and `$VARS`. `name` is optional and defaults to the dir name.
- **The bar** shows one account: the one you last typed a prompt in, tagged with the start of its name. `$27.30  W 19% 4d` is today's cost and quota of `work` only. A session that keeps working on its own does not take over the bar.
- **The tooltip** shows one cost column per account and a total, and the limits of each account.
- Without `claude_accounts`, burnrate reads `~/.claude` only.
- On macOS, burnrate reads the Keychain for `~/.claude` only. For other dirs it reads `<dir>/.credentials.json`, so their quota can be missing.

## Status bar setup (Linux)

### Waybar

Copy the modules from [`contrib/waybar/config.jsonc`](../contrib/waybar/config.jsonc) into your Waybar config and add `"custom/claude"`, `"custom/codex"`, `"custom/opencode"`, and `"custom/agy"` to a modules list. Optional pill, `:hover`, quota state, and tooltip styling is in [`contrib/waybar/style.css`](../contrib/waybar/style.css).

### i3status

Set `markup = "pango"` in `general`. Add `read_file` blocks for `~/.cache/burnrate/claude.txt`, `codex.txt`, `opencode.txt`, and `agy.txt`, with absolute paths.

### KDE Plasma 6

`burnrate install` writes a panel widget to `~/.local/share/plasma/plasmoids/org.goromlagche.burnrate`. Right-click the panel, choose **Add Widgets**, and add **burnrate**. It runs `burnrate --menubar` every 15 seconds, colors the quota with your Plasma theme, and shows the 7-day table on hover. Click it to refresh. `burnrate uninstall` removes it. After an upgrade, run `burnrate install` again and restart Plasma (`systemctl --user restart plasma-plasmashell`) to load the new widget.

## Development

```sh
make test
make install
```

- `burnrate --text` prints one line for all tools.
- `burnrate --json` prints the full state.
- Claude and Codex live in `main.go`, OpenCode in `opencode.go`, agy in `agy.go`. `bar.go` renders every bar. Prices are in `pricing.go`.
