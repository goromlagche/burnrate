<h1 align="center">burnrate</h1>

<p align="center">
  Track <b>Claude Code</b>, <b>Codex</b>, <b>OpenCode</b> and <b>agy</b> usage from your status bar.<br>
  Today's estimated cost, quota usage and recent history, for the tools you use now.
</p>

<p align="center">
  <a href="https://github.com/goromlagche/burnrate/releases"><img src="https://img.shields.io/github/v/tag/goromlagche/burnrate?label=release" alt="release"></a>
  <a href="https://pkg.go.dev/github.com/goromlagche/burnrate"><img src="https://pkg.go.dev/badge/github.com/goromlagche/burnrate.svg" alt="Go reference"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/goromlagche/burnrate" alt="MIT license"></a>
</p>

<p align="center">
  <img src="docs/demo.gif" alt="burnrate in Waybar, with demo data: the Claude quota rises from 46% in green to 89% in red, then the tooltips for Claude (two accounts), Codex (credits in dollars), OpenCode (budget) and agy (quota)" width="880">
</p>

<p align="center">
  One module per tool, in one bar: today's cost, quota used and time to reset.<br>
  Several Claude accounts, such as work and personal, in one module.
</p>

<table align="center">
  <tr>
    <td align="center">
      <img src="docs/waybar.svg" alt="burnrate in Waybar: Claude $27.89 at 78% of the monthly cap, Codex $2.35 at 5%" width="320"><br>
      <sub>Linux · Waybar</sub>
    </td>
    <td align="center">
      <img src="docs/macos-bar.png" alt="burnrate in the macOS menu bar: Codex $1.29 at 5%, Claude $0.88 at 78%" width="320"><br>
      <sub>macOS · menu bar</sub>
    </td>
  </tr>
</table>

## Install

Ask your coding agent (Claude Code, Codex, ...):

```
Install burnrate from github.com/goromlagche/burnrate
```

It follows [`AGENTS.md`](AGENTS.md): it checks the requirements, installs, and asks before it edits your bar config.

### Manual

With Go 1.22 or later, use `go install` as below. Without Go, use a release binary, the Arch package or Nix (see below).

**Linux**

```sh
go install github.com/goromlagche/burnrate@v0.4.3
burnrate install
```

<details>
<summary>Arch Linux, Nix, or a prebuilt binary instead of Go</summary>

- **Arch:** build the package from [`contrib/arch`](contrib/arch): `cd contrib/arch && makepkg -si`. It installs the release binary as `/usr/bin/burnrate`.
- **Nix:** `nix profile install github:goromlagche/burnrate`. After each upgrade, run `burnrate install` again: the timer points at the binary's store path.
- **Binary:** download `burnrate_<version>_linux_<arch>.tar.gz` from the [latest release](https://github.com/goromlagche/burnrate/releases/latest) and put `burnrate` on your `PATH`.

Then run `burnrate install`.

</details>

- Starts a systemd user timer. It runs every 15 seconds.
- Add the modules from [`contrib/waybar/config.jsonc`](contrib/waybar/config.jsonc) to Waybar. A module for a tool you do not have stays hidden.
- The icons need a [Nerd Font](https://www.nerdfonts.com/).

<details>
<summary>i3status instead of Waybar</summary>

Set `markup = "pango"` in `general`. Add `read_file` blocks for `~/.cache/burnrate/claude.txt`, `codex.txt`, `opencode.txt` and `agy.txt`, with absolute paths.

</details>

**macOS**

```sh
xcode-select --install   # once, to build the menu bar app
go install github.com/goromlagche/burnrate@v0.4.3
burnrate install
```

- Builds a native menu bar app. It starts at login.
- One menu bar item per tool, the same as the Linux modules.
- On the first run, allow access to the `Claude Code-credentials` Keychain item.

Remove it with `burnrate uninstall`.

## What you see

One module per tool: Claude Code, Codex, OpenCode and agy.

```
✳ $25.94  P 18% 4d    ✦ 22% 4h
│ │       │ │   └ time to reset
│ │       │ └ quota used
│ │       └ Claude account tag, with several accounts
│ └ today's cost
└ tool
```

- **Today's cost**, estimated at API list prices. It is not your bill.
- **Quota used (%)**: what you spend from now, and the time until it resets: `19% 4d`, or hours in the last day: `19% 5h`. Hover or click to see each limit.
  - Inside your plan: the fullest weekly limit, for example `19% 4d`.
  - A limit used up, with credits on: the monthly credits, for example `12% 11d`. Claude does not report when its credits reset, so they show the percent only.
  - A limit used up, with credits off: `100%` in red, with the time until it resets.
  - The 5-hour session limit counts only once it is used up.
- **History** on hover or click: the last 7 days and the month total.
- **Colors:** green below 60%, amber below 85%, red above. Grey with `?` when the quota could not be read for 30 minutes, for example with an expired login.
- **Click** refreshes now. Otherwise the bar updates every 15 seconds.

### OpenCode

With [OpenCode](https://opencode.ai) V2 installed, burnrate adds a module, `opencode`. It shows today's cost and tokens.

- **Cost** is what OpenCode billed, for example OpenCode Zen or an API key. A subscription login bills $0, so OpenAI and Anthropic models there are priced at API list prices, like Codex and Claude.
- **Not counted twice:** sessions that OpenCode imported from Claude Code or Codex, and its `claude-agent` provider, which writes to the Claude Code logs.
- **Percent:** your OpenCode Console budget, the one OpenCode's sidebar shows as "Limit ... remaining", for example `2% 11d`. It needs a Console login (`/connect` in OpenCode). The tooltip shows spent, limit, what is left and the reset.
- The tooltip lists the month's cost per provider.
- It needs the `sqlite3` command.

### agy (Antigravity CLI)

With [agy](https://antigravity.google) signed in, burnrate adds a module, `agy`. It shows quota only, for example `21% 4h`. The icon is the Gemini spark.

- **Percent:** each model group you used in the last 5 hours, with the time to its reset: `21% 4h` for Gemini alone, or `G 21% 4h  C 5% 3h` with Claude and GPT too. The tooltip shows every group.
- **No cost:** agy keeps token counts in an undocumented binary format, and Gemini models have no list price here.
- **Token:** agy refreshes its login when it runs. If the quota goes grey, run `agy` once.

## Privacy and how it works

Reads local Claude Code and Codex logs incrementally, and the OpenCode database (`~/.local/share/opencode/opencode.db`) read-only. For agy, it reads only the modification times of its conversation files. Deduplicates responses across resumed and forked sessions. Prices are in [`pricing.go`](pricing.go). Output stays in `~/.cache/burnrate/`, readable only by you.

With several Claude accounts, burnrate also notes the time of your last prompt in each, to pick the account for the bar. It keeps the time only, never the text.

<details>
<summary>Usage API details</summary>

Every 5 minutes, burnrate sends read-only requests with the logins you already have:

- `api.anthropic.com/api/oauth/usage`, the endpoint that Claude Code's `/usage` uses
- `chatgpt.com/backend-api/wham/usage`, the endpoint that Codex's `/status` uses
- `opencode.ai/console/api/policies/current-budgets`, the endpoint that OpenCode's sidebar uses. Only with OpenCode installed and signed in to OpenCode Console.
- `daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuota`, the endpoint that agy's quota display uses, with the token in `~/.gemini/antigravity-cli/antigravity-oauth-token`. Only with agy signed in.

It never refreshes, stores or logs the tokens. These endpoints are undocumented and can change.

</details>

## Optional configuration

All settings go in `~/.config/burnrate/config.json`. Every key is optional. A full example:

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
| `disabled` | Modules to turn off |
| `hide_idle_after_hours` | Hide a tool you have not used for this many hours |
| `codex_credit_usd` | Price of one Codex credit, to show the cap in dollars |
| `claude_accounts` | Several Claude Code config dirs |

### Codex dollars

```json
{ "codex_credit_usd": 0.05 }
```

Codex reports credits, not dollars. Set the price of one credit to see the cap in dollars. `0.05` is an example; use your own price.

### Turn a module off

```json
{ "disabled": ["codex"] }
```

Names: `claude`, `codex`, `opencode`, `agy`. A module that is off is not read or fetched, and its files in `~/.cache/burnrate/` are removed, so Waybar hides it.

### Show only what you use now

```json
{ "hide_idle_after_hours": 6 }
```

A module shows only if you used the tool in the last 6 hours. It comes back on the next run after you use the tool again.

- Last use is the newest write to the tool's logs.
- For OpenCode, it is the newest reply, since OpenCode also writes when it imports other tools' sessions.
- A hidden module's files are removed, so Waybar hides it.
- Without the key, every tool you have shows.

### Several Claude accounts

If you run Claude Code with more than one `CLAUDE_CONFIG_DIR`, for example work and personal, list them:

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

## Development

```sh
make test
make install
```

- `burnrate --text` prints one line for all tools.
- `burnrate --json` prints the full state.
- Claude and Codex are in `main.go`, OpenCode in `opencode.go`, agy in `agy.go`. `bar.go` renders every bar. Prices are in `pricing.go`.

---

<sub>Deduplication follows <a href="https://github.com/pingdotgg/t3code">T3 Code</a> and <a href="https://github.com/stablyai/orca">Orca</a>. Icons from <a href="https://www.nerdfonts.com/">Nerd Fonts</a>. Claude, Codex, OpenAI, OpenCode, Antigravity and Gemini are trademarks of their owners. Not affiliated with Anthropic, OpenAI, OpenCode or Google. MIT license.</sub>
