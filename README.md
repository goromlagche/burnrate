<h1 align="center">burnrate</h1>

<p align="center">
  <b>Today's cost and quota left for Claude Code, Codex, OpenCode and agy — right in your status bar.</b><br>
  Zero-dependency Go binary for Linux (Waybar, i3status) and macOS (native menu bar).
</p>

<p align="center">
  <a href="https://github.com/goromlagche/burnrate/releases"><img src="https://img.shields.io/github/v/tag/goromlagche/burnrate?label=release" alt="release"></a>
  <a href="https://pkg.go.dev/github.com/goromlagche/burnrate"><img src="https://pkg.go.dev/badge/github.com/goromlagche/burnrate.svg" alt="Go reference"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/goromlagche/burnrate" alt="MIT license"></a>
</p>

<p align="center">
  <img src="docs/demo.gif" alt="burnrate demo: agent-driven install in Claude Code, Waybar pills lighting up with 5h session limits and pace warnings, and click tooltips with spend sparkbars and quota progress bars for Claude and agy" width="880">
</p>

- **Four agents, one bar** — Claude Code, Codex, OpenCode, and agy. Missing or idle tools stay hidden.
- **Cost + quota at a glance** — today's estimated spend, 5h session limit (auto-promoting weekly at ≥85%), `▲` pace warnings, and hover tooltips with sparkbars and progress bars.
- **Multi-account Claude** — work and personal in one module; automatically follows the account you last prompted.
- **Local & private** — reads your local logs incrementally, deduplicates resumed/forked sessions, and never stores or refreshes tokens.

```text
✳ $19.85  P 64%▲ 4h    ✦ 42%▲ 4h
│ │       │ │  │ └ time to reset
│ │       │ │  └ pace warning (▲ when burning ≥ 1.5× ahead of the window)
│ │       │ └ 5h session quota used (green < 60%, amber < 85%, red ≥ 85%)
│ │       └ Claude account tag (with several accounts)
│ └ today's estimated cost (API list prices)
└ tool
```

## Install

### Ask your coding agent (fastest)

Paste this into Claude Code, Codex, OpenCode, or agy:

```text
Install burnrate from github.com/goromlagche/burnrate
```

It follows [`AGENTS.md`](AGENTS.md): checks requirements, installs the binary, and asks before editing your bar config.

### Manual

**Linux** (Waybar or i3status)

```sh
go install github.com/goromlagche/burnrate@v0.4.9
burnrate install
```

Add [`contrib/waybar/config.jsonc`](contrib/waybar/config.jsonc) (and optional [`contrib/waybar/style.css`](contrib/waybar/style.css)) to Waybar. Icons need a [Nerd Font](https://www.nerdfonts.com/).

<details>
<summary>Arch Linux, Nix, prebuilt binary, or i3status</summary>

- **Arch:** `cd contrib/arch && makepkg -si`, then `burnrate install`.
- **Nix:** `nix profile install github:goromlagche/burnrate`, then `burnrate install` (re-run after upgrades).
- **Binary:** grab `burnrate_<version>_linux_<arch>.tar.gz` from the [latest release](https://github.com/goromlagche/burnrate/releases/latest), put it on `PATH`, then `burnrate install`.
- **i3status:** set `markup = "pango"` in `general` and add `read_file` blocks for `~/.cache/burnrate/{claude,codex,opencode,agy}.txt` (see [`docs/configuration.md`](docs/configuration.md)).

</details>

**macOS** (native menu bar app)

```sh
xcode-select --install   # once, to compile the Swift menu bar app
go install github.com/goromlagche/burnrate@v0.4.9
burnrate install
```

<img src="docs/macos-bar.png" alt="burnrate in the macOS menu bar: Codex $1.29 at 5%, Claude $0.88 at 78%" width="320">

Remove anytime with `burnrate uninstall`.

## Docs

- **[Configuration](docs/configuration.md)** — multi-account Claude, Codex credits in dollars, disabling or hiding idle tools, Waybar/i3status setup, and development.
- **[How it works](docs/tools.md)** — quota logic, OpenCode & agy details, deduplication, and privacy / usage API endpoints.
- **[Agent installer](AGENTS.md)** — step-by-step instructions for coding agents.

---

<sub>Made by <a href="https://mrinmoydas.com">Mrinmoy Das</a>. Deduplication follows <a href="https://github.com/pingdotgg/t3code">T3 Code</a> and <a href="https://github.com/stablyai/orca">Orca</a>. Icons from <a href="https://www.nerdfonts.com/">Nerd Fonts</a>. Claude, Codex, OpenAI, OpenCode, Antigravity and Gemini are trademarks of their owners. Not affiliated with Anthropic, OpenAI, OpenCode or Google. MIT license.</sub>
