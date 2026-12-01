# How burnrate works

## Quotas and colors

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="anatomy.png">
    <source media="(prefers-color-scheme: light)" srcset="anatomy-light.png">
    <img src="anatomy-light.png" alt="Anatomy of a burnrate status bar pill: tool icon, today's estimated cost, Claude account tag, 5h session quota percent, pace warning triangle, and time to reset" width="640">
  </picture>
</p>

- **Today's cost** is estimated at API list prices. It is not your bill.
- **Quota used (%)** shows what you spend from now, and the time until it resets (`19% 4h`, or days for weekly/monthly windows: `88% 2d`). Hover or click to see every limit.
  - Inside your plan: the 5-hour session limit (consistent across Claude, Codex, and agy). If a weekly limit reaches `85%` and exceeds the session limit, the bar promotes the weekly limit automatically.
  - A limit used up, with credits on: the monthly credits, e.g. `12% 11d`. Claude does not report when its credits reset, so they show the percent only.
  - A limit used up, with credits off: `100%` in red, with the time until it resets.
  - **Pace warning (`▲`):** when usage is running meaningfully ahead of elapsed time in the window (`>= 1.5×` pace in amber, `>= 2.0×` in red), a `▲` appears next to the percent (`48%▲ 4h`) and the tooltip shows the multiplier (e.g. `▲ 2.4× pace`).
- **History** on hover or click: the last 7 days (with inline spend sparkbars) and the month total.
- **Colors:** green below 60%, amber below 85%, red above. Grey with `?` when the quota could not be read for 30 minutes (for example, an expired login).
- **Click** refreshes immediately. Otherwise the bar updates every 15 seconds.

## OpenCode

With [OpenCode](https://opencode.ai) V2 installed, burnrate adds the `opencode` module showing today's cost and tokens.

- **Cost** is what OpenCode billed (e.g. OpenCode Zen or an API key). A subscription login bills $0, so OpenAI and Anthropic models there are priced at API list prices, like Codex and Claude.
- **Not counted twice:** sessions OpenCode imported from Claude Code or Codex, and its `claude-agent` provider (which writes to Claude Code's logs).
- **Percent:** your OpenCode Console budget (shown in OpenCode's sidebar as "Limit ... remaining", e.g. `2% 11d`). Needs a Console login (`/connect` in OpenCode).
- The tooltip lists the month's cost per provider.
- Requires the `sqlite3` CLI.

## agy (Antigravity CLI)

With [agy](https://antigravity.google) signed in, burnrate adds the `agy` module showing quota only, e.g. `21% 4h`.

- **Percent:** each model group used in the last 5 hours, with time to reset (`21% 4h` for Gemini alone, or `G 21% 4h  C 5% 3h` with Claude and GPT too). The tooltip shows every group.
- **No cost:** agy stores token counts in an undocumented binary format, and Gemini models have no list price here.
- **Token:** agy refreshes its login when it runs. If the quota goes grey, run `agy` once.

## Privacy and usage APIs

burnrate reads local Claude Code and Codex JSONL logs incrementally, and the OpenCode SQLite database (`~/.local/share/opencode/opencode.db`) read-only. For agy, it reads only the modification times of conversation files. Responses are deduplicated across resumed and forked sessions. Model prices live in [`pricing.go`](../pricing.go). Output stays in `~/.cache/burnrate/`, readable only by you.

With several Claude accounts, burnrate notes only the timestamp of your last prompt in each to pick the active account — never the prompt text.

Every 5 minutes, burnrate sends read-only requests using the logins you already have:

- `api.anthropic.com/api/oauth/usage` — same endpoint Claude Code's `/usage` uses
- `chatgpt.com/backend-api/wham/usage` — same endpoint Codex's `/status` uses
- `opencode.ai/console/api/policies/current-budgets` — same endpoint OpenCode's sidebar uses (only if signed in to OpenCode Console)
- `daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuota` — same endpoint agy's quota display uses (only if agy is signed in)

It never refreshes, stores, or logs tokens. These endpoints are undocumented and may change.
