package main

import (
	"cmp"
	_ "embed"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Status colors. The default palette is bright, for dark bars; set
// "theme": "light" in the config for a light bar. Plain text, the cost and
// the Codex and OpenCode icons, takes the bar's own CSS color.
var (
	fgText   = "#ebdbb2" // i3status text, which has no CSS
	fgDim    = "#928374"
	fgTrack  = "#4a4f5c"
	fgGood   = "#36E592"
	fgWarn   = "#F0AD3C"
	fgBad    = "#F25C61"
	fgClaude = "#D97757"
	fgGemini = "#4796E3"
	fgAccent = "#83a598"
)

// applyTheme switches to darker colors that keep 3:1 contrast on a light bar.
func applyTheme(name string) {
	if name != "light" {
		return
	}
	fgText, fgDim, fgTrack = "#3c3836", "#7c6f64", "#d5cec4"
	fgGood, fgWarn, fgBad = "#18864A", "#B36B00", "#C62828"
	fgClaude, fgGemini, fgAccent = "#C15F3C", "#1A73E8", "#427b58"
}

// Template images for the macOS menu bar, rendered from the Nerd Font glyphs.
var (
	//go:embed icons/claude.png
	pngClaude []byte
	//go:embed icons/codex.png
	pngCodex []byte
	//go:embed icons/opencode.png
	pngOpenCode []byte
	//go:embed icons/agy.png
	pngAgy []byte
)

// report is one tool's usage, rendered by each bar backend.
type report struct {
	Name    string
	Basis   string // how cost is counted; default "estimate at API prices"
	Glyph   string // Nerd Font icon for Linux bars
	GlyphFG string
	Tint    string // macOS icon color; empty keeps a monochrome template icon
	PNG     []byte // template icon for the macOS menu bar
	Today   float64
	NoCost  bool       // quota only: no cost on the bar
	Tag     string     // active account tag when Quotas is empty in multi-account mode
	Quotas  []quota    // one, or none without quota data
	Rows    [][]string // optional header, recent days, then the month total
	Notes   []string   // "" separates groups
}

// quota is one percent on the bar.
type quota struct {
	Tag      string // account, when there are several
	Percent  float64
	ResetsAt time.Time     // zero when unknown
	Window   time.Duration // rolling window length for pace warnings; 0 disables
	Stale    bool
}

const (
	sessionWindow = 5 * time.Hour
	weeklyWindow  = 7 * 24 * time.Hour
)

func todayUsage(st *State) *Day {
	if d := st.Days[today]; d != nil {
		return d
	}
	return &Day{}
}

// recentDays returns up to n days ending today matching keep (or all present
// days when keep is nil), oldest first.
func recentDays(st *State, n int, keep func(*Day) bool) []string {
	var days []string
	for i := n - 1; i >= 0; i-- {
		k := now.AddDate(0, 0, -i).Format("2006-01-02")
		if d, ok := st.Days[k]; ok && (keep == nil || keep(d)) {
			days = append(days, k)
		}
	}
	return days
}

func unixTime(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

func unixMilliTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

// claudeReport shows one account on the bar: the one you last typed a prompt
// in. Its cost and quota sit next to its tag, so "$4.00 P 27%" is all
// personal. Replies do not count: a session can work on its own while you use
// the other one. The tooltip has every account and the total.
func claudeReport(st *State) report {
	r := report{Name: "Claude", Glyph: "", GlyphFG: fgClaude, Tint: fgClaude, PNG: pngClaude, Today: todayUsage(st).ClaudeCost}
	accounts := claudeAccounts()
	multi := len(accounts) > 1
	active := accounts[0]
	for _, a := range accounts[1:] {
		if st.Prompted[a.Name].After(st.Prompted[active.Name]) {
			active = a
		}
	}
	if multi {
		r.Today = todayUsage(st).ClaudeBy[active.Name]
	}

	// One cost column per account and a total, or a single column.
	cells := func(by map[string]float64, total float64) []string {
		if !multi {
			return []string{usd(total)}
		}
		var c []string
		for _, a := range accounts {
			c = append(c, usd(by[a.Name]))
		}
		return append(c, usd(total))
	}
	if multi {
		header := []string{""}
		for _, a := range accounts {
			header = append(header, a.Name)
		}
		r.Rows = append(r.Rows, append(header, "total"))
	}
	for _, k := range recentDays(st, 7, func(d *Day) bool { return d.ClaudeCost > 0 || len(d.ClaudeBy) > 0 }) {
		d := st.Days[k]
		r.Rows = append(r.Rows, append([]string{k[5:]}, cells(d.ClaudeBy, d.ClaudeCost)...))
	}
	month, monthBy := 0.0, map[string]float64{}
	for _, d := range st.Days {
		month += d.ClaudeCost
		for name, c := range d.ClaudeBy {
			monthBy[name] += c
		}
	}
	r.Rows = append(r.Rows, append([]string{"month"}, cells(monthBy, month)...))

	for _, a := range accounts {
		c, ok := st.Claude[a.Name]
		if !ok || c.FetchedAt.IsZero() {
			if multi && a == active {
				if len(r.Notes) > 0 {
					r.Notes = append(r.Notes, "")
				}
				r.Notes = append(r.Notes, "● "+a.Name)
				if !c.TriedAt.IsZero() {
					r.Notes = append(r.Notes, "Quota unavailable")
				}
			}
			continue
		}
		stale := now.Sub(c.FetchedAt) > apiStale
		if a == active {
			q := quota{Stale: stale}
			q.Percent, q.ResetsAt, q.Window = c.pool()
			if multi {
				q.Tag = tag(a.Name, accounts)
			}
			r.Quotas = append(r.Quotas, q)
		}
		if multi {
			if len(r.Notes) > 0 {
				r.Notes = append(r.Notes, "")
			}
			mark := "○ "
			if a == active {
				mark = "● "
			}
			title := mark + a.Name
			if c.Plan != "" {
				title += " (" + strings.ToUpper(c.Plan[:1]) + c.Plan[1:] + ")"
			}
			r.Notes = append(r.Notes, title)
		}
		for _, l := range c.Limits {
			win := l.window()
			if stale {
				win = 0
			}
			r.Notes = append(r.Notes, limitNote(l.Name, l.Percent, l.ResetsAt, win))
		}
		if c.Limit > 0 {
			r.Notes = append(r.Notes, creditsNote+fmt.Sprintf("%s / %s used", usd(c.Used), usd(c.Limit)))
		}
		r.Notes = append(r.Notes, "Updated "+c.FetchedAt.Local().Format("15:04"))
	}
	if multi && len(r.Quotas) == 0 {
		r.Tag = tag(active.Name, accounts)
	}
	return r
}

// tag is the shortest uppercase prefix of name that no other account shares:
// "W" for work and personal, "WO" and "WR" for work and writing.
func tag(name string, accounts []claudeAccount) string {
	upper := []rune(strings.ToUpper(name))
	for n := 1; n < len(upper); n++ {
		prefix, shared := string(upper[:n]), false
		for _, a := range accounts {
			shared = shared || (a.Name != name && strings.HasPrefix(strings.ToUpper(a.Name), prefix))
		}
		if !shared {
			return prefix
		}
	}
	return string(upper)
}

func (l PlanLimit) window() time.Duration {
	switch {
	case l.Kind == "session":
		return sessionWindow
	case strings.HasPrefix(l.Kind, "weekly"), l.Kind == "" && strings.HasPrefix(l.Name, "Weekly"):
		return weeklyWindow
	}
	return 0
}

// pool is the percent of what you spend from now, its reset time, and its window:
//
//	a limit used up, credits    → the monthly credits, which pay from then on
//	a limit used up, no credits → 100%: you are blocked until it resets
//	weekly >= 85% and > session → the fullest weekly limit (critical override)
//	otherwise                   → the 5-hour session limit (or weekly if none)
func (c ClaudeQuota) pool() (percent float64, resetsAt time.Time, win time.Duration) {
	var (
		blocked      bool
		blockedUntil time.Time
		hasSession   bool
		sessPct      float64
		sessReset    time.Time
		hasWeekly    bool
		weekPct      float64
		weekReset    time.Time
		weekWin      time.Duration
	)
	for _, l := range c.Limits {
		p := current(l.Percent, l.ResetsAt)
		// Round like the shown "100%", so a limit that reads full is treated as full.
		if math.Round(p) >= 100 {
			blocked = true
			if l.ResetsAt.After(blockedUntil) {
				blockedUntil = l.ResetsAt
			}
		}
		if l.Kind == "session" {
			hasSession, sessPct, sessReset = true, p, l.ResetsAt
		} else if !hasWeekly || p > weekPct {
			hasWeekly, weekPct, weekReset, weekWin = true, p, l.ResetsAt, l.window()
		}
	}
	switch {
	case blocked && c.Limit > 0:
		// The credits API gives no reset time.
		return c.Percent, time.Time{}, 0
	case blocked:
		return 100, blockedUntil, 0
	case hasWeekly && (!hasSession || (math.Round(weekPct) >= 85 && weekPct > sessPct)):
		return weekPct, weekReset, weekWin
	case hasSession:
		return sessPct, sessReset, sessionWindow
	case c.Limit > 0:
		return c.Percent, time.Time{}, 0
	}
	return 0, time.Time{}, 0
}

// creditsNote labels the monthly credits, which pay only for use past the plan limits.
const creditsNote = "Monthly credits (after limits): "

// current is the used percent, or 0 when the limit has reset since it was read.
// A failed refresh, such as an expired login token, can leave it past its reset.
func current(percent float64, resetsAt time.Time) float64 {
	if !resetsAt.IsZero() && now.After(resetsAt) {
		return 0
	}
	return percent
}

// paceStatus reports the burn pace ratio ("2.1×") and severity ("warn" or "crit")
// when usage is running meaningfully ahead of elapsed time in the window.
func paceStatus(percent float64, resetsAt time.Time, win time.Duration) (float64, string) {
	if win <= 0 || resetsAt.IsZero() || now.After(resetsAt) || percent < 20 || math.Round(percent) >= 100 {
		return 0, ""
	}
	rem := resetsAt.Sub(now)
	// Allow small clock skew / server boundary rounding (and DST on weekly windows),
	// but reject mismatched windows rather than clamping negative elapsed time to 5%.
	skew := max(30*time.Minute, win/50)
	if rem > win+skew {
		return 0, ""
	}
	elapsedPct := float64(win-rem) / float64(win) * 100
	if elapsedPct < 5 {
		if percent < 35 {
			return 0, ""
		}
		elapsedPct = 5
	}
	ratio := percent / elapsedPct
	if percent-elapsedPct < 15 || ratio < 1.5 {
		return 0, ""
	}
	if ratio > 9.9 {
		ratio = 9.9
	}
	// Match the 1-decimal value shown in tooltips ("2.0×") so bar and tooltip agree.
	if math.Round(ratio*10)/10 >= 2.0 {
		return ratio, "crit"
	}
	return ratio, "warn"
}

func limitNote(name string, percent float64, resetsAt time.Time, win time.Duration) string {
	at := resetsAt.Round(time.Minute).Local().Format("Mon 02 Jan 15:04")
	var base string
	switch {
	case resetsAt.IsZero():
		base = fmt.Sprintf("%s: %.0f%% used", name, percent)
	case now.After(resetsAt):
		return fmt.Sprintf("%s: 0%% used, reset %s", name, at)
	default:
		base = fmt.Sprintf("%s: %.0f%% used, resets %s", name, percent, at)
	}
	if ratio, pl := paceStatus(percent, resetsAt, win); pl != "" {
		base += fmt.Sprintf(", ▲ %.1f× pace", ratio)
	}
	return base
}

func codexReport(st *State) report {
	r := report{Name: "Codex", Glyph: "", PNG: pngCodex, Today: todayUsage(st).CodexCost}
	for _, k := range recentDays(st, 7, func(d *Day) bool { return d.CodexTokens > 0 || d.CodexCost > 0 }) {
		d := st.Days[k]
		r.Rows = append(r.Rows, []string{k[5:], usd(d.CodexCost), humanTokens(d.CodexTokens)})
	}
	month := 0.0
	for _, d := range st.Days {
		month += d.CodexCost
	}
	r.Rows = append(r.Rows, []string{"month", usd(month)})
	// The bar shows the 5h session limit (promoting weekly when critical >= 85%),
	// or the monthly credits once a limit is used up. Rate limits come from the
	// session logs, so only the credits go stale.
	var (
		blocked      bool
		blockedUntil time.Time
	)
	if x := st.Codex; !x.SeenAt.IsZero() {
		wins := []CodexWindow{{UsedPercent: x.UsedPercent, WindowMinutes: x.WindowMinutes, ResetsAt: x.ResetsAt}}
		if x.Secondary != nil {
			wins = append(wins, *x.Secondary)
		}
		if len(wins) == 2 && wins[0].WindowMinutes > wins[1].WindowMinutes {
			wins[0], wins[1] = wins[1], wins[0]
		}
		var (
			hasSession bool
			sessQ      quota
			hasWeekly  bool
			weekQ      quota
		)
		for _, w := range wins {
			resetsAt := unixTime(w.ResetsAt)
			winDur := time.Duration(w.WindowMinutes) * time.Minute
			p := current(w.UsedPercent, resetsAt)
			r.Notes = append(r.Notes, limitNote(window(w.WindowMinutes), w.UsedPercent, resetsAt, winDur))
			if math.Round(p) >= 100 {
				blocked = true
				if resetsAt.After(blockedUntil) {
					blockedUntil = resetsAt
				}
			}
			q := quota{Percent: p, ResetsAt: resetsAt, Window: winDur}
			if w.WindowMinutes > 24*60 {
				if !hasWeekly || p > weekQ.Percent {
					hasWeekly, weekQ = true, q
				}
			} else if !hasSession || p > sessQ.Percent {
				hasSession, sessQ = true, q
			}
		}
		switch {
		case blocked:
			r.Quotas = []quota{{Percent: 100, ResetsAt: blockedUntil}}
		case hasWeekly && (!hasSession || (math.Round(weekQ.Percent) >= 85 && weekQ.Percent > sessQ.Percent)):
			r.Quotas = []quota{weekQ}
		case hasSession:
			r.Quotas = []quota{sessQ}
		}
	}
	if s := st.Spend; s.Limit > 0 {
		resetsAt := unixTime(s.ResetsAt)
		used, pct := s.Used, current(s.Percent, resetsAt)
		if !resetsAt.IsZero() && now.After(resetsAt) {
			used = 0
		}
		// Credits reset monthly, so pace them over the month that ends at the reset.
		var win time.Duration
		if !resetsAt.IsZero() {
			win = resetsAt.Sub(resetsAt.AddDate(0, -1, 0))
		}
		stale := now.Sub(s.FetchedAt) > apiStale
		if len(r.Quotas) == 0 || blocked {
			r.Quotas = []quota{{Percent: pct, ResetsAt: resetsAt, Window: win, Stale: stale}}
		}
		line := creditsNote + fmt.Sprintf("%.0f / %.0f used", used, s.Limit)
		if rate := cfg.CodexCreditUSD; rate > 0 {
			line += fmt.Sprintf(" ≈ %s / %s", usd(used*rate), usd(s.Limit*rate))
		}
		if !resetsAt.IsZero() {
			if now.After(resetsAt) {
				line += ", reset " + resetsAt.Local().Format("02 Jan")
			} else {
				line += ", resets " + resetsAt.Local().Format("02 Jan")
			}
		}
		if ratio, pl := paceStatus(pct, resetsAt, win); pl != "" && !stale {
			line += fmt.Sprintf(", ▲ %.1f× pace", ratio)
		}
		r.Notes = append(r.Notes, line)
		if !s.FetchedAt.IsZero() {
			r.Notes = append(r.Notes, "Updated "+s.FetchedAt.Local().Format("15:04"))
		}
	}
	r.Notes = append(r.Notes, codexModelNotes(st)...)
	return r
}

// codexModelNotes lists this month's Codex use per model, priciest first.
// A model burnrate has no price for shows its tokens and "unpriced", not $0.
func codexModelNotes(st *State) []string {
	by := map[string]ModelUse{}
	for _, d := range st.Days {
		for m, u := range d.CodexBy {
			t := by[m]
			t.Tokens += u.Tokens
			t.Cost += u.Cost
			by[m] = t
		}
	}
	if len(by) == 0 {
		return nil
	}
	models := make([]string, 0, len(by))
	for m := range by {
		models = append(models, m)
	}
	slices.SortFunc(models, func(a, b string) int {
		if c := cmp.Compare(by[b].Cost, by[a].Cost); c != 0 {
			return c
		}
		if c := cmp.Compare(by[b].Tokens, by[a].Tokens); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	notes := []string{"", "Month by model:"}
	for _, m := range models {
		cost := usd(by[m].Cost)
		if !codexPriced(m) {
			cost = "unpriced"
		}
		notes = append(notes, fmt.Sprintf("  %s %s · %s", m, cost, humanTokens(by[m].Tokens)))
	}
	return notes
}

// level buckets quota use: ok below 60%, warn below 85%, crit above.
// Rounds like %.0f%% so bar and tooltip colors always match the shown integer.
func (q quota) level() string {
	p := math.Round(q.Percent)
	switch {
	case q.Stale:
		return "stale"
	case p >= 85:
		return "crit"
	case p >= 60:
		return "warn"
	}
	return "ok"
}

// level is the worst level of the report's quotas.
func (r report) level() string {
	rank := map[string]int{"ok": 0, "stale": 1, "warn": 2, "crit": 3}
	level := "ok"
	for _, q := range r.Quotas {
		if l := q.level(); rank[l] > rank[level] {
			level = l
		}
	}
	return level
}

func (q quota) pace() (float64, string) {
	if q.Stale {
		return 0, ""
	}
	return paceStatus(q.Percent, q.ResetsAt, q.Window)
}

// text is "78% 4d": the percent and the time to its reset, or "W 78% 4d"
// with several accounts. A fast burn pace appends "▲" right after "%".
func (q quota) text() string {
	s := fmt.Sprintf("%.0f%%", q.Percent)
	if q.Stale {
		s += "?"
	} else if _, pl := q.pace(); pl != "" {
		s += "▲"
	}
	if left := timeLeft(q.ResetsAt); left != "" {
		s += " " + left
	}
	if q.Tag != "" {
		s = q.Tag + " " + s
	}
	return s
}

// percentText joins the quotas: "W 6%  P 33%".
func (r report) percentText() string {
	var parts []string
	for _, q := range r.Quotas {
		parts = append(parts, q.text())
	}
	return strings.Join(parts, "  ")
}

// table lays out Rows in columns: the first left-aligned, the rest right-aligned.
func (r report) table() []string {
	var widths []int
	for _, row := range r.Rows {
		for i, cell := range row {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], len([]rune(cell)))
		}
	}
	var lines []string
	for _, row := range r.Rows {
		line := fmt.Sprintf("%-*s", widths[0], row[0])
		for i, cell := range row[1:] {
			line += fmt.Sprintf("  %*s", widths[i+1], cell)
		}
		lines = append(lines, line)
	}
	return lines
}

// text is the plain line for launchers: "Claude $12.40 78%".
func (r report) text() string {
	s := r.Name
	if !r.NoCost {
		s += " " + usd(r.Today)
	}
	if len(r.Quotas) > 0 {
		s += " " + r.percentText()
	} else if r.Tag != "" {
		s += " " + r.Tag
	}
	return s
}

// pango renders the bar text for Waybar and i3status (markup = pango).
func (r report) pango() string {
	colors := map[string]string{"ok": fgGood, "warn": fgWarn, "crit": fgBad, "stale": fgDim}
	fg := ""
	if r.GlyphFG != "" {
		fg = fmt.Sprintf(` foreground="%s"`, r.GlyphFG)
	}
	// The space after the icon is in the icon font: a full cell, so a wide
	// glyph does not touch the text in a narrow bar font.
	out := fmt.Sprintf(`<span%s font_family="Symbols Nerd Font Mono">%s </span>`, fg, r.Glyph)
	sep := ""
	if !r.NoCost {
		out += usd(r.Today)
		sep = "  "
	}
	if len(r.Quotas) == 0 && r.Tag != "" {
		out += sep + dim(pangoEscape(r.Tag))
	}
	for _, q := range r.Quotas {
		color := colors[q.level()]
		if _, pl := q.pace(); pl == "" {
			out += fmt.Sprintf(`%s<span foreground="%s">%s</span>`, sep, color, pangoEscape(q.text()))
		} else {
			prefix := ""
			if q.Tag != "" {
				prefix = pangoEscape(q.Tag) + " "
			}
			tail := ""
			if left := timeLeft(q.ResetsAt); left != "" {
				tail = fmt.Sprintf(`<span foreground="%s"> %s</span>`, color, left)
			}
			out += fmt.Sprintf(`%s<span foreground="%s">%s%.0f%%</span><span foreground="%s">▲</span>%s`,
				sep, color, prefix, q.Percent, colors[pl], tail)
		}
		sep = "  "
	}
	return out
}

// i3text is the line for i3status read_file. i3status colors a whole block
// green ("good") by default, so the plain parts get the usual bar text color;
// the status spans inside keep their own colors. Waybar uses its CSS instead.
func (r report) i3text() string {
	return `<span foreground="` + fgText + `">` + r.pango() + `</span>`
}

// Waybar custom module output with return-type json.
type waybarBlock struct {
	Text    string `json:"text"`
	Tooltip string `json:"tooltip"`
	Class   string `json:"class"`
}

var pangoEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func pangoEscape(s string) string { return pangoEscaper.Replace(s) }

func dim(s string) string {
	return fmt.Sprintf(`<span foreground="%s">%s</span>`, fgDim, s)
}

// quotaBar renders a 10-cell horizontal bar using solid half-blocks ("▄")
// so green/amber/red fills read clearly at small tooltip sizes.
func quotaBar(percent float64, color string) string {
	const width = 10
	filled := int(percent/10 + 0.5)
	if percent > 0 && filled == 0 {
		filled = 1
	}
	filled = max(0, min(width, filled))
	var out string
	if filled > 0 {
		out += fmt.Sprintf(`<span foreground="%s">%s</span>`, color, strings.Repeat("▄", filled))
	}
	if empty := width - filled; empty > 0 {
		out += fmt.Sprintf(`<span foreground="%s">%s</span>`, fgTrack, strings.Repeat("▄", empty))
	}
	return out
}

// parseLimitNote splits "Weekly: 89% used, resets Sun 20 Dec 16:30" into its parts.
func parseLimitNote(n string) (label string, pct float64, tail string, ok bool) {
	head, rest, ok := strings.Cut(n, ": ")
	if !ok {
		return "", 0, "", false
	}
	pctStr, after, ok := strings.Cut(rest, "% used")
	if !ok {
		return "", 0, "", false
	}
	p, err := strconv.ParseFloat(pctStr, 64)
	if err != nil {
		return "", 0, "", false
	}
	return head, p, strings.TrimPrefix(after, ", "), true
}

// rowCost returns the last "$..." cell in a table row (the day's total cost).
func rowCost(row []string) float64 {
	for i := len(row) - 1; i >= 1; i-- {
		if s, ok := strings.CutPrefix(row[i], "$"); ok {
			if v, err := strconv.ParseFloat(s, 64); err == nil {
				return v
			}
		}
	}
	return 0
}

// styleAccount formats "● personal (Max)" with an accent dot and quiet plan tag.
func styleAccount(n, accent string) string {
	active := strings.HasPrefix(n, "● ")
	rest := strings.TrimPrefix(strings.TrimPrefix(n, "● "), "○ ")
	name, plan := rest, ""
	if i := strings.LastIndex(rest, " ("); i >= 0 && strings.HasSuffix(rest, ")") {
		name, plan = rest[:i], rest[i+2:len(rest)-1]
	}
	var out string
	if active {
		out = fmt.Sprintf(`<span foreground="%s">●</span> <b>%s</b>`, accent, pangoEscape(name))
	} else {
		out = dim("○ " + pangoEscape(name))
	}
	if plan != "" {
		out += fmt.Sprintf(`  <span size="small" foreground="%s">%s</span>`, fgDim, pangoEscape(plan))
	}
	return out
}

// styleNote adds subtle Pango hierarchy, typographic scale and progress bars to
// a Waybar tooltip note line while keeping report.Notes plain text for macOS.
func styleNote(n string, labelWidth int, accent string) string {
	if n == "" {
		return ""
	}
	if label, p, tail, ok := parseLimitNote(n); ok {
		color := fgGood
		switch {
		case p >= 85:
			color = fgBad
		case p >= 60:
			color = fgWarn
		}
		pad := strings.Repeat(" ", max(0, labelWidth-len([]rune(label))))
		pctText := fmt.Sprintf(`<span foreground="%s">%3.0f%%</span>`, color, p)
		out := fmt.Sprintf(`<span font_family="monospace">%s%s  %s  %s</span>`, pangoEscape(label), pad, quotaBar(p, color), pctText)
		paceText := ""
		if before, after, hasPace := strings.Cut(tail, ", ▲ "); hasPace {
			tail = before
			paceText = "▲ " + after
		} else if strings.HasPrefix(tail, "▲ ") {
			paceText = tail
			tail = ""
		}
		if tail != "" {
			out += fmt.Sprintf(`  <span size="small" foreground="%s">%s</span>`, fgDim, pangoEscape(tail))
		}
		if paceText != "" {
			out += fmt.Sprintf(`  <span size="small" foreground="%s">%s</span>`, paceColor(paceText), pangoEscape(paceText))
		}
		return out
	}
	switch {
	case strings.HasPrefix(n, "● "), strings.HasPrefix(n, "○ "):
		return styleAccount(n, accent)
	case strings.HasPrefix(n, "Updated "):
		return fmt.Sprintf(`<span size="small" foreground="%s">%s</span>`, fgDim, pangoEscape(n))
	case n == "Month by provider:", n == "Month by model:":
		return fmt.Sprintf(`<span size="small" foreground="%s">%s</span>`, fgDim, pangoEscape(n))
	}
	// Other lines with a pace, such as the monthly credits, color it as limits do.
	if before, after, ok := strings.Cut(n, ", ▲ "); ok {
		return pangoEscape(before) + fmt.Sprintf(`  <span size="small" foreground="%s">%s</span>`, paceColor("▲ "+after), pangoEscape("▲ "+after))
	}
	return pangoEscape(n)
}

// paceColor is red at 2.0× pace or faster, amber below.
func paceColor(paceText string) string {
	if numStr, _, ok := strings.Cut(strings.TrimPrefix(paceText, "▲ "), "×"); ok {
		if v, err := strconv.ParseFloat(numStr, 64); err == nil && v >= 2.0 {
			return fgBad
		}
	}
	return fgWarn
}

func (r report) waybar() waybarBlock {
	accent := r.GlyphFG
	if accent == "" {
		accent = fgAccent
	}
	var head string
	if r.Glyph != "" {
		fg := ""
		if r.GlyphFG != "" {
			fg = fmt.Sprintf(` foreground="%s"`, r.GlyphFG)
		}
		head = fmt.Sprintf(`<span%s size="large" font_family="Symbols Nerd Font Mono">%s</span> `, fg, r.Glyph)
	}
	tip := fmt.Sprintf(`%s<span size="large"><b>%s</b></span>  <span size="small" foreground="%s">%s</span>`,
		head, pangoEscape(r.Name), fgDim, pangoEscape(r.basis()))
	if len(r.Rows) > 0 {
		raw := r.table()
		maxDay := 0.0
		for i, row := range r.Rows {
			if len(row) > 0 && row[0] != "" && row[0] != "month" {
				maxDay = max(maxDay, rowCost(row))
			}
			_ = i
		}
		const sparkWidth = 6
		barWidth := 0
		for _, line := range raw {
			barWidth = max(barWidth, len([]rune(line)))
		}
		if maxDay > 0 {
			barWidth += 2 + sparkWidth
		}
		todayKey := today[5:]
		var lines []string
		for i, line := range raw {
			row := r.Rows[i]
			esc := pangoEscape(line)
			switch {
			case i == 0 && len(row) > 0 && row[0] == "":
				lines = append(lines, dim(esc))
			case i == len(raw)-1 && len(row) > 0 && row[0] == "month":
				if i > 0 {
					lines = append(lines, fmt.Sprintf(`<span foreground="%s">%s</span>`, fgTrack, strings.Repeat("─", barWidth)))
				}
				lines = append(lines, "<b>"+esc+"</b>")
			default:
				isToday := len(row) > 0 && row[0] == todayKey
				if isToday {
					esc = "<b>" + esc + "</b>"
				} else if len(row) > 0 && strings.HasPrefix(esc, pangoEscape(row[0])) {
					d := pangoEscape(row[0])
					esc = dim(d) + esc[len(d):]
				}
				if maxDay > 0 {
					c := rowCost(row)
					n := 0
					if c > 0 {
						n = max(1, min(sparkWidth, int(c/maxDay*sparkWidth+0.5)))
					}
					if n > 0 {
						esc += fmt.Sprintf(`  <span foreground="%s">%s</span>`, accent, strings.Repeat("▄", n))
					}
				}
				lines = append(lines, esc)
			}
		}
		tip += "\n\n<tt>" + strings.Join(lines, "\n") + "</tt>"
	}
	if len(r.Notes) > 0 {
		labelWidth := 0
		for _, n := range r.Notes {
			if label, _, _, ok := parseLimitNote(n); ok {
				labelWidth = max(labelWidth, len([]rune(label)))
			}
		}
		styled := make([]string, len(r.Notes))
		for i, n := range r.Notes {
			styled[i] = styleNote(n, labelWidth, accent)
		}
		tip += "\n\n" + strings.Join(styled, "\n")
	}
	return waybarBlock{Text: r.pango(), Tooltip: tip, Class: r.level()}
}

// menubarItem is one macOS menu bar item for contrib/macos/BurnrateBar.swift.
type menubarItem struct {
	Title string   `json:"title"`
	Color string   `json:"color,omitempty"`
	Icon  []byte   `json:"icon"` // black PNG on transparent
	Tint  string   `json:"tint,omitempty"`
	Lines []string `json:"lines"` // "---" is a separator
	// For bars that style the parts themselves (the KDE Plasma widget).
	Name  string     `json:"name"`
	Glyph string     `json:"glyph,omitempty"` // Nerd Font icon
	Cost  string     `json:"cost,omitempty"`  // "$12.40"; empty for quota-only tools
	Tag   string     `json:"tag,omitempty"`   // active account tag when Quota is empty
	Quota string     `json:"quota,omitempty"` // "78% 4d"
	Level string     `json:"level"`           // ok, stale, warn, crit
	Pace  string     `json:"pace,omitempty"`  // warn, crit
	Basis string     `json:"basis"`
	Rows  [][]string `json:"rows,omitempty"`  // header (first cell ""), days, then "month"
	Notes []string   `json:"notes,omitempty"` // limits, accounts, "Updated …"; "" separates groups
}

func (r report) menubar() menubarItem {
	var parts []string
	if !r.NoCost {
		parts = append(parts, usd(r.Today))
	}
	if len(r.Quotas) > 0 {
		parts = append(parts, r.percentText())
	} else if r.Tag != "" {
		parts = append(parts, r.Tag)
	}
	pace := ""
	for _, q := range r.Quotas {
		if _, pl := q.pace(); pl == "crit" || (pl == "warn" && pace == "") {
			pace = pl
		}
	}
	m := menubarItem{Title: strings.Join(parts, "  "), Icon: r.PNG, Tint: r.Tint,
		Name: r.Name, Glyph: r.Glyph, Tag: r.Tag, Quota: r.percentText(), Level: r.level(),
		Pace: pace, Basis: r.basis(), Rows: r.Rows, Notes: r.Notes}
	if !r.NoCost {
		m.Cost = usd(r.Today)
	}
	switch r.level() {
	case "warn":
		m.Color = fgWarn
	case "crit":
		m.Color = fgBad
	}
	m.Lines = append([]string{r.Name + " (" + r.basis() + ")"}, r.table()...)
	if len(r.Notes) > 0 {
		m.Lines = append(m.Lines, "---")
		for _, n := range r.Notes {
			if n == "" {
				n = "---"
			}
			m.Lines = append(m.Lines, n)
		}
	}
	return m
}

func (r report) basis() string {
	if r.Basis != "" {
		return r.Basis
	}
	return "estimate at API prices"
}

// timeLeft is days to t, rounded to the nearest day, or hours in the last
// day; "" when unknown or past. Rounding keeps 3d 22h from reading as 3d.
func timeLeft(t time.Time) string {
	d := t.Sub(now)
	switch {
	case t.IsZero() || d <= 0:
		return ""
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", int((d+12*time.Hour)/(24*time.Hour)))
	}
	return fmt.Sprintf("%dh", max(1, int((d+time.Hour-1)/time.Hour)))
}

func usd(v float64) string {
	return fmt.Sprintf("$%.2f", v)
}

func window(min int64) string {
	switch min {
	case 300:
		return "Session"
	case 10080:
		return "Weekly"
	}
	return fmt.Sprintf("%dm limit", min)
}

func humanTokens(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.0fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}
