package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// TestMain drops the user's config, so tests do not depend on it.
func TestMain(m *testing.M) {
	cfg = config{}
	os.Exit(m.Run())
}

func TestClaudeCost(t *testing.T) {
	u := claudeUsage{Input: 1e6, Output: 1e6, CacheRead: 1e6, CacheCreate: 2e6}
	u.CacheCreation = &struct {
		Write5m int64 `json:"ephemeral_5m_input_tokens"`
		Write1h int64 `json:"ephemeral_1h_input_tokens"`
	}{Write5m: 1e6, Write1h: 1e6}
	// opus-5-5: 4 in + 20 out + 0.20 read + 5 (5m write) + 8 (1h write)
	if got := u.cost("claude-opus-5-5"); !near(got, 37.2) {
		t.Fatalf("opus-5-5 cost = %v, want 37.2", got)
	}
	u.Speed = "fast"
	if got := u.cost("claude-opus-5-5"); !near(got, 74.4) {
		t.Fatalf("fast cost = %v, want 74.4", got)
	}
	// fable-5-2 must not fall through to the older, pricier claude-fable-5 entry.
	if p, _ := claudePrice("claude-fable-5-2"); p != (price{8, 40, 0.20}) {
		t.Fatalf("fable-5-2 price = %+v", p)
	}
	if got := u.cost("<synthetic>"); got != 0 {
		t.Fatalf("synthetic cost = %v, want 0", got)
	}
}

func TestCodexCost(t *testing.T) {
	u := codexUsage{Input: 100_000, Cached: 50_000, CacheWrite: 10_000, Output: 100_000}
	// gpt-6.1-sol: 40K uncached*2 + 50K cached*0.10 + 10K write*2.5 + 100K out*10, per M
	if got := u.cost("gpt-6.1-sol", false); !near(got, 0.08+0.005+0.025+1) {
		t.Fatalf("sol cost = %v", got)
	}
	// Over 272K input: input rates double, output rate x1.5.
	long := codexUsage{Input: 300_000, Output: 100_000}
	if got := long.cost("gpt-6.1-sol", false); !near(got, 0.3*4+0.1*15) {
		t.Fatalf("long-context sol cost = %v", got)
	}
	// gpt-6.2-astra: 40K uncached*8 + 50K cached*0.40 + 10K write*10 + 100K out*40, per M
	if got := u.cost("gpt-6.2-astra", false); !near(got, 0.32+0.02+0.1+4) {
		t.Fatalf("astra 6.2 cost = %v", got)
	}
	if got := u.cost("gpt-6.1-sol", true); !near(got, 2*u.cost("gpt-6.1-sol", false)) {
		t.Fatalf("priority cost = %v, want 2x standard", got)
	}
	if got := u.cost("codex-auto-review", false); got != 0 {
		t.Fatalf("unpriced model cost = %v, want 0", got)
	}
}

// writeLog writes lines to path, creating parent dirs.
func writeLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		f.WriteString(l + "\n")
	}
}

func TestScanDedupAndIncremental(t *testing.T) {
	home = t.TempDir()
	ts := now.UTC().Format(time.RFC3339)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	st := &State{Files: map[string]FileState{}, Seen: map[string]bool{}, Days: map[string]*Day{}, Prompted: map[string]time.Time{}}

	msg := `{"type":"assistant","timestamp":"` + ts + `","requestId":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}`
	claudeLog := filepath.Join(home, ".claude", "projects", "p", "s.jsonl")
	// The same message twice in one file and once more in a resumed session.
	writeLog(t, claudeLog, msg, msg)
	writeLog(t, filepath.Join(home, ".claude", "projects", "p", "resumed.jsonl"), msg)

	codexLog := filepath.Join(home, ".codex", "sessions", now.Format("2006/01/02"), "rollout.jsonl")
	ctx := `{"timestamp":"` + ts + `","type":"turn_context","payload":{"model":"gpt-6-luna","turn_id":"t1"}}`
	tok := func(total int64) string {
		return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":` +
			itoa(total) + `},"last_token_usage":{"input_tokens":100000,"output_tokens":0}}}}`
	}
	// 100K input bills at short-context Luna rates ($0.10/M). A repeated token_count
	// with the same turn and running total must not count twice.
	writeLog(t, codexLog, ctx, tok(1_000_000), tok(1_000_000))
	// A forked session copies the parent's turn and events.
	writeLog(t, filepath.Join(filepath.Dir(codexLog), "fork.jsonl"), ctx, tok(1_000_000))

	scanClaude(st, monthStart)
	scanCodex(st, monthStart)
	d := st.Days[today]
	if d == nil || !near(d.ClaudeCost, 4) {
		t.Fatalf("claude after first scan = %+v", d)
	}
	if d.CodexTokens != 100_000 || !near(d.CodexCost, 0.01) {
		t.Fatalf("codex after first scan = %+v", d)
	}

	// Rescanning reads nothing new; appending a turn counts only the new turn.
	scanClaude(st, monthStart)
	scanCodex(st, monthStart)
	writeLog(t, codexLog, tok(2_000_000))
	scanCodex(st, monthStart)
	if !near(d.ClaudeCost, 4) || d.CodexTokens != 200_000 || !near(d.CodexCost, 0.02) {
		t.Fatalf("after rescan = %+v", d)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestText(t *testing.T) {
	r := report{Name: "Claude", Today: 12.404, Quotas: []quota{{Percent: 78}}}
	if got := r.text(); got != "Claude $12.40 78%" {
		t.Fatalf("text = %q", got)
	}
	r.Quotas = nil
	if got := r.text(); got != "Claude $12.40" {
		t.Fatalf("text without quota = %q", got)
	}
}

func TestClaudeQuota(t *testing.T) {
	// Resets lie in the future, else the limits count as already reset.
	session, weekly := now.Add(time.Hour).UTC().Format(time.RFC3339Nano), now.Add(72*time.Hour).UTC().Format(time.RFC3339)
	body := `{
		"limits": [
			{"kind": "session", "percent": 1, "resets_at": "` + session + `"},
			{"kind": "weekly_all", "percent": 5, "resets_at": "` + weekly + `"},
			{"kind": "weekly_scoped", "percent": 0, "scope": {"model": {"display_name": "Fable"}}}
		],
		"extra_usage": {"monthly_limit": 50000, "used_credits": 1000, "utilization": null, "decimal_places": 2}
	}`
	var b claudeUsageBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		t.Fatal(err)
	}
	var c ClaudeQuota
	if err := b.apply(&c); err != nil {
		t.Fatal(err)
	}
	st := &State{Days: map[string]*Day{}, Claude: map[string]ClaudeQuota{"claude": c}}
	if len(c.Limits) != 3 || c.Limits[2].Name != "Weekly (Fable)" || !near(c.Used, 10) || !near(c.Percent, 2) {
		t.Fatalf("quota = %+v", c)
	}
	if r := claudeReport(st); r.percentText() != "1% 1h" {
		t.Fatalf("bar = %q, want 1%% 1h (the 5h session limit and its reset)", r.percentText())
	}
}

func TestLimitPastReset(t *testing.T) {
	st := &State{Days: map[string]*Day{}, Claude: map[string]ClaudeQuota{"claude": {FetchedAt: now, Limits: []PlanLimit{
		{Kind: "weekly_all", Name: "Weekly", Percent: 40, ResetsAt: now.Add(-time.Hour)},
		{Kind: "session", Name: "Session", Percent: 70, ResetsAt: now.Add(time.Hour)},
		{Kind: "weekly_scoped", Name: "Weekly (Fable)", Percent: 10, ResetsAt: now.Add(time.Hour)},
	}}}}
	r := claudeReport(st)
	// The weekly limit has reset; the bar shows the active 5h session limit.
	if r.percentText() != "70% 1h" {
		t.Fatalf("bar = %q, want 70%% 1h", r.percentText())
	}
	if !strings.HasPrefix(r.Notes[0], "Weekly: 0% used, reset ") {
		t.Fatalf("note = %q", r.Notes[0])
	}
}

func TestMultiAccount(t *testing.T) {
	savedHome, savedCfg, savedNow, savedToday, savedMonth := home, cfg, now, today, month
	defer func() { home, cfg, now, today, month = savedHome, savedCfg, savedNow, savedToday, savedMonth }()
	now = time.Date(2026, 6, 15, 14, 0, 0, 0, time.Local)
	today = now.Format("2006-01-02")
	month = now.Format("2006-01")
	home = t.TempDir()
	cfg.ClaudeAccounts = []claudeAccount{{Name: "work", Dir: "~/.claude"}, {Name: "personal", Dir: "~/.claude-personal"}}
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	st := &State{Files: map[string]FileState{}, Seen: map[string]bool{}, Days: map[string]*Day{},
		Prompted: map[string]time.Time{}, Claude: map[string]ClaudeQuota{}}

	at := func(ago time.Duration) string { return now.Add(-ago).UTC().Format(time.RFC3339) }
	reply := func(id string, ago time.Duration) string {
		return `{"type":"assistant","timestamp":"` + at(ago) + `","requestId":"r","message":{"id":"` + id +
			`","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}`
	}
	typed := func(ago time.Duration) string {
		return `{"type":"user","timestamp":"` + at(ago) + `","message":{"role":"user","content":"hi"}}`
	}
	// Lines that look like prompts but are not typed: a tool result, a meta line, a subagent's prompt.
	notTyped := func(ago time.Duration) []string {
		return []string{
			`{"type":"user","timestamp":"` + at(ago) + `","message":{"content":[{"type":"tool_result","content":"ok"}]},"toolUseResult":{}}`,
			`{"type":"user","timestamp":"` + at(ago) + `","isMeta":true,"message":{"content":"caveat"}}`,
			`{"type":"user","timestamp":"` + at(ago) + `","isSidechain":true,"message":{"content":"subtask"}}`,
		}
	}
	work := filepath.Join(home, ".claude", "projects", "p", "s.jsonl")
	// Work: $8 and a prompt an hour ago, but it still writes replies and tool results now.
	// Personal: $4 and a prompt a minute ago. So personal is the account you use.
	writeLog(t, work, typed(time.Hour), reply("w1", time.Hour), reply("w2", 0))
	writeLog(t, work, notTyped(0)...)
	writeLog(t, filepath.Join(home, ".claude-personal", "projects", "p", "s.jsonl"), typed(time.Minute), reply("p1", time.Minute))
	scanClaude(st, monthStart)

	soon := now.Add(time.Hour)
	st.Claude["work"] = ClaudeQuota{Plan: "team", FetchedAt: now, Limit: 500, Limits: []PlanLimit{{Name: "Weekly", Percent: 90, ResetsAt: soon}}}
	st.Claude["personal"] = ClaudeQuota{Plan: "pro", FetchedAt: now, Limits: []PlanLimit{{Name: "Weekly", Percent: 27, ResetsAt: soon}}}
	r := claudeReport(st)
	// The bar shows only the tagged account's cost; the total stays in the table.
	if !near(r.Today, 4) || r.text() != "Claude $4.00 P 27% 1h" {
		t.Fatalf("today = %v, text = %q", r.Today, r.text())
	}

	// You type in work: the bar switches.
	writeLog(t, work, typed(0))
	scanClaude(st, monthStart)
	if got := claudeReport(st).text(); got != "Claude $8.00 W 90% 1h" {
		t.Fatalf("after a prompt in work: text = %q", got)
	}
	table := strings.Join(r.table(), "\n")
	for _, want := range []string{"work  personal   total", "$8.00     $4.00  $12.00"} {
		if !strings.Contains(table, want) {
			t.Fatalf("table lacks %q:\n%s", want, table)
		}
	}
	notes := strings.Join(r.Notes, "\n")
	for _, want := range []string{"○ work (Team)", "● personal (Pro)", "Monthly credits (after limits): $0.00 / $500.00 used"} {
		if !strings.Contains(notes, want) {
			t.Fatalf("notes lack %q:\n%s", want, notes)
		}
	}
}

func TestCreditsOff(t *testing.T) {
	var b claudeUsageBody
	body := `{"limits": [{"kind": "weekly_all", "percent": 27}],
		"extra_usage": {"is_enabled": false, "monthly_limit": 5000, "used_credits": 0, "decimal_places": 2}}`
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		t.Fatal(err)
	}
	var q ClaudeQuota
	if err := b.apply(&q); err != nil || q.Limit != 0 {
		t.Fatalf("credits that are off: limit = %v, err = %v", q.Limit, err)
	}
}

func TestFailedFetchWaits(t *testing.T) {
	home = t.TempDir() // installed, no credentials: both fetches fail before any request
	for _, d := range []string{".claude", ".codex"} {
		if err := os.Mkdir(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	st := &State{Claude: map[string]ClaudeQuota{}}
	fetchQuotas(st)
	if c := st.Claude["claude"]; !c.TriedAt.Equal(now) || !c.FetchedAt.IsZero() || !st.Spend.TriedAt.Equal(now) {
		t.Fatalf("after a failed fetch: claude = %+v, codex = %+v", c, st.Spend)
	}
}

// TestNotInstalled: a tool without its config dir is not fetched and has no module.
func TestNotInstalled(t *testing.T) {
	home = t.TempDir()
	if claudeInstalled() || codexInstalled() {
		t.Fatal("empty home: want neither installed")
	}
	st := &State{Claude: map[string]ClaudeQuota{}}
	fetchQuotas(st)
	if len(st.Claude) != 0 || !st.Spend.TriedAt.IsZero() {
		t.Fatalf("fetched a tool that is not installed: claude = %+v, codex = %+v", st.Claude, st.Spend)
	}
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if claudeInstalled() || !codexInstalled() {
		t.Fatal("codex only: want codex alone")
	}
}

func TestAccountConfig(t *testing.T) {
	home = t.TempDir()
	saved := cfg
	defer func() { cfg = saved }()
	t.Setenv("WORK_DIR", filepath.Join(home, ".claude-work"))
	cfg.ClaudeAccounts = []claudeAccount{
		{Dir: "$WORK_DIR"},                           // no name: named after the dir
		{Name: "writing", Dir: "~/.claude-writing"},  // shares a first letter with work
		{Name: "writing", Dir: "~/.claude-writing2"}, // duplicate name
		{Name: "empty"},                              // no dir: skipped
	}
	got := claudeAccounts()
	want := []claudeAccount{
		{Name: "claude-work", Dir: filepath.Join(home, ".claude-work")},
		{Name: "writing", Dir: filepath.Join(home, ".claude-writing")},
		{Name: "writing-2", Dir: filepath.Join(home, ".claude-writing2")},
	}
	if len(got) != len(want) {
		t.Fatalf("accounts = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("account %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	two := []claudeAccount{{Name: "work"}, {Name: "writing"}}
	if a, b := tag("work", two), tag("writing", two); a != "WO" || b != "WR" {
		t.Fatalf("tags = %q, %q", a, b)
	}
	if got := tag("writing", got); got != "WRITING" {
		t.Fatalf("tag beside writing-2 = %q, want WRITING", got)
	}
}

func TestAccountsHint(t *testing.T) {
	home = t.TempDir()
	saved := cfg
	defer func() { cfg = saved }()
	cfg = config{}
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for _, d := range []string{".claude", ".claude-personal"} {
		writeLog(t, filepath.Join(home, d, "projects", "p", "s.jsonl"), "{}")
		writeLog(t, filepath.Join(home, d, ".claude.json"), "{}")
	}
	writeLog(t, filepath.Join(home, ".cache", "projects", "x.jsonl"), "{}") // logs, but not Claude Code's
	hint := accountsHint()
	for _, want := range []string{"Found 2 ", `"dir": "~/.claude"`, `"name": "claude-personal"`} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint lacks %q:\n%s", want, hint)
		}
	}
	cfg.ClaudeAccounts = []claudeAccount{{Name: "work", Dir: "~/.claude"}}
	if accountsHint() != "" {
		t.Fatal("hint shown although accounts are configured")
	}
}

func TestPool(t *testing.T) {
	soon := now.Add(time.Hour)
	weekReset := now.Add(3 * 24 * time.Hour)
	limits := func(session, weekly float64) []PlanLimit {
		return []PlanLimit{
			{Kind: "session", Percent: session, ResetsAt: soon},
			{Kind: "weekly_all", Percent: weekly, ResetsAt: weekReset},
		}
	}
	for _, tc := range []struct {
		name     string
		q        ClaudeQuota
		percent  float64
		resetsAt time.Time // zero for credits, which have no reset time
		win      time.Duration
	}{
		{"inside the plan: session", ClaudeQuota{Limits: limits(70, 40), Limit: 500, Percent: 0}, 70, soon, sessionWindow},
		{"weekly critical overrides session", ClaudeQuota{Limits: limits(20, 88), Limit: 500, Percent: 0}, 88, weekReset, weeklyWindow},
		{"session higher than critical weekly", ClaudeQuota{Limits: limits(92, 88), Limit: 500, Percent: 0}, 92, soon, sessionWindow},
		{"weekly used up: credits", ClaudeQuota{Limits: limits(0, 100), Limit: 500, Percent: 12}, 12, time.Time{}, 0},
		{"session used up: credits", ClaudeQuota{Limits: limits(100, 40), Limit: 500, Percent: 3}, 3, time.Time{}, 0},
		{"used up, no credits: blocked until the reset", ClaudeQuota{Limits: limits(100, 40)}, 100, soon, 0},
	} {
		if p, at, win := tc.q.pool(); !near(p, tc.percent) || !at.Equal(tc.resetsAt) || win != tc.win {
			t.Errorf("%s: pool = %v, %v, %v; want %v, %v, %v", tc.name, p, at, win, tc.percent, tc.resetsAt, tc.win)
		}
	}
	r := report{Name: "Claude", Today: 1, Quotas: []quota{{Tag: "W", Percent: 12, ResetsAt: now.Add(4*24*time.Hour + time.Hour)}}}
	if got := r.text(); got != "Claude $1.00 W 12% 4d" {
		t.Fatalf("text = %q", got)
	}

	// Codex: session from the logs, weekly promoted at >=85%, credits once used up.
	st := &State{
		Days: map[string]*Day{},
		Codex: CodexQuota{
			UsedPercent: 40, WindowMinutes: 10080, ResetsAt: weekReset.Unix(),
			Secondary: &CodexWindow{UsedPercent: 30, WindowMinutes: 300, ResetsAt: soon.Unix()},
			SeenAt:    now,
		},
		Spend: CodexSpend{Limit: 25000, Used: 500, Percent: 2, FetchedAt: now},
	}
	if got := codexReport(st).percentText(); got != "30% 1h" {
		t.Fatalf("codex inside the plan = %q, want 30%% 1h", got)
	}
	st.Codex.UsedPercent = 88
	if got := codexReport(st).percentText(); got != "88%▲ 3d" {
		t.Fatalf("codex weekly critical = %q, want 88%%▲ 3d", got)
	}
	st.Codex.UsedPercent = 100
	if got := codexReport(st).percentText(); got != "2%" {
		t.Fatalf("codex weekly used up = %q, want 2%%", got)
	}
}

func TestOpenCodeCost(t *testing.T) {
	var tok openCodeTokens
	tok.Input, tok.Output, tok.Cache.Read = 10_000, 10_000, 100_000
	if got := openCodeCost("opencode", "gemini-4-neon", 0.42, tok); got != 0.42 {
		t.Fatalf("billed cost = %v, want 0.42", got)
	}
	// Subscription: gpt-6.1-sol at API prices, 10K in*2 + 100K cached*0.10 + 10K out*10, per M.
	if got := openCodeCost("openai", "gpt-6.1-sol", 0, tok); !near(got, 0.02+0.01+0.1) {
		t.Fatalf("openai estimate = %v", got)
	}
	if got := openCodeCost("example-gateway", "some-model", 0, tok); got != 0 {
		t.Fatalf("unpriced provider = %v, want 0", got)
	}
}

func TestScanOpenCode(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("needs the sqlite3 CLI")
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	db := openCodeDB()
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	ms := strconv.FormatInt(now.UnixMilli(), 10)
	msg := func(session, provider string, cost float64) string {
		return "insert into session_message values ('" + session + "', 'assistant', " + ms + `, '{"model":{"providerID":"` +
			provider + `","id":"m"},"cost":` + strconv.FormatFloat(cost, 'f', -1, 64) +
			`,"tokens":{"input":1000,"output":0,"reasoning":0,"cache":{"read":0,"write":0}}}');`
	}
	sql := `create table session_v2 (id text, metadata text);
create table session_message (session_id text, type text, time_created integer, data text);
insert into session_v2 values ('native', null), ('imported', '{"importedFrom":"claude"}');
insert into session_message values ('native', 'user', ` + ms + `, '{"text":"hi"}');` +
		msg("native", "opencode", 1.5) + msg("native", "claude-agent", 9) + msg("imported", "anthropic", 9)
	if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v %s", err, out)
	}

	st := &State{Days: map[string]*Day{today: {OpenCodeCost: 99}}}
	scanOpenCode(st, now.Add(-time.Hour))
	d := st.Days[today]
	// Only the native, billed reply counts; the stale 99 from an earlier run is replaced.
	if !st.OpenCode || !near(d.OpenCodeCost, 1.5) || d.OpenCodeTokens != 1000 || !near(d.OpenCodeBy["opencode"], 1.5) {
		t.Fatalf("day = %+v", d)
	}
	if got := openCodeReport(st).text(); got != "OpenCode $1.50" {
		t.Fatalf("text = %q", got)
	}
}

func TestOpenCodeBudget(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("needs the sqlite3 CLI")
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	db := openCodeDB()
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	sql := `create table credential (integration_id text, active integer, value text);
insert into credential values ('opencode', 0, '{"type":"key","key":"old"}');
insert into credential values ('opencode', 1, '{"type":"oauth","access":"tok","metadata":{"orgID":"org1","orgName":"Team"}}');`
	if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v %s", err, out)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("x-org-id") != "org1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// A fuller budget, and the one OpenCode picked for this user.
		w.Write([]byte(`[{"limitDollars":10,"spentDollars":9,"picked":false,"resetsAt":1700000000000},
			{"limitDollars":10000,"spentDollars":162.89,"picked":true,"resetsAt":"2099-12-01T00:00:00Z"}]`))
	}))
	defer srv.Close()
	saved := openCodeBudgetURL
	defer func() { openCodeBudgetURL = saved }()
	openCodeBudgetURL = func(string) string { return srv.URL }

	var b OpenCodeBudget
	if err := fetchOpenCodeBudget(&b); err != nil {
		t.Fatal(err)
	}
	want := time.Date(2099, 12, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	if b.Limit != 10000 || !near(b.Spent, 162.89) || b.ResetsAt != want || b.Workspace != "Team" {
		t.Fatalf("budget = %+v", b)
	}
	st := &State{Days: map[string]*Day{}, Budget: b}
	r := openCodeReport(st)
	if got := r.text(); !strings.HasPrefix(got, "OpenCode $0.00 2% ") || !strings.HasSuffix(got, "d") {
		t.Fatalf("text = %q", got)
	}
	if !strings.HasPrefix(r.Notes[0], "Team budget: $162.89 / $10000.00 used, $9837.11 left") {
		t.Fatalf("note = %q", r.Notes[0])
	}
}

func TestTimeLeft(t *testing.T) {
	for _, tc := range []struct {
		in   time.Duration
		want string
	}{{11*24*time.Hour + 5*time.Hour, "11d"}, {3*24*time.Hour + 22*time.Hour, "4d"}, {36 * time.Hour, "2d"},
		{24 * time.Hour, "1d"}, {23*time.Hour + time.Minute, "24h"},
		{90 * time.Minute, "2h"}, {time.Minute, "1h"}, {-time.Minute, ""}} {
		if got := timeLeft(now.Add(tc.in)); got != tc.want {
			t.Errorf("timeLeft(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if timeLeft(time.Time{}) != "" {
		t.Error("zero time should be unknown")
	}
}

func TestAgyQuota(t *testing.T) {
	home = t.TempDir()
	dir := agyDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tok := `{"token":{"access_token":"tok","expiry":"2099-01-01T00:00:00Z"}}`
	if err := os.WriteFile(filepath.Join(dir, "antigravity-oauth-token"), []byte(tok), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer tok" ||
			!strings.Contains(r.Header.Get("User-Agent"), "antigravity") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Write([]byte(`{"buckets":[
			{"modelId":"claude-opus-5-5-high","remainingFraction":1,"resetTime":"2099-01-02T00:00:00Z"},
			{"modelId":"gemini-3-flash","remainingFraction":0.75,"resetTime":"2099-01-01T05:00:00Z"},
			{"modelId":"gemini-3.1-flash-lite","remainingFraction":0.9,"resetTime":"2099-01-01T05:00:00Z"},
			{"modelId":"tab_flash_lite_preview","remainingFraction":0}]}`))
	}))
	defer srv.Close()
	saved := agyQuotaURL
	defer func() { agyQuotaURL = saved }()
	agyQuotaURL = srv.URL

	var q agyQuota
	if err := fetchAgyQuota(&q); err != nil {
		t.Fatal(err)
	}
	if len(q.Groups) != 2 || q.Groups[0].Name != "Gemini" || !near(q.Groups[0].Percent, 25) || q.Groups[1].Percent != 0 {
		t.Fatalf("groups = %+v", q.Groups)
	}
	r := agyReport(&State{Agy: q})
	if got := r.text(); !strings.HasPrefix(got, "agy 25% ") {
		t.Fatalf("text = %q", got)
	}
	if strings.Contains(r.pango(), "$") || strings.Contains(r.waybar().Tooltip, "<tt>") {
		t.Fatalf("quota-only module shows a cost: %q", r.waybar())
	}

	// An expired token is never sent.
	tok = `{"token":{"access_token":"tok","expiry":"2000-01-01T00:00:00Z"}}`
	os.WriteFile(filepath.Join(dir, "antigravity-oauth-token"), []byte(tok), 0o600)
	if err := fetchAgyQuota(&q); err == nil {
		t.Fatal("expired token: want error")
	}
}

func TestDisabled(t *testing.T) {
	saved := cfg
	defer func() { cfg = saved }()
	if err := json.Unmarshal([]byte(`{"disabled":["codex"]}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if enabled("codex") || !enabled("claude") || !enabled("agy") {
		t.Fatalf("disabled = %v", cfg.Disabled)
	}
}

func TestHideIdle(t *testing.T) {
	saved := cfg
	defer func() { cfg = saved }()
	st := &State{}
	st.used("claude", now.Add(-time.Hour))
	st.used("codex", now.Add(-7*time.Hour))
	if !active(st, "codex") || !active(st, "opencode") {
		t.Fatal("unset: every module shows")
	}
	cfg.HideIdleAfterHours = 6
	if !active(st, "claude") || active(st, "codex") || active(st, "opencode") {
		t.Fatalf("last used = %v", st.LastUsed)
	}
}

func TestAgyUsedGroups(t *testing.T) {
	reset := now.Add(3 * time.Hour)
	q := agyQuota{FetchedAt: now, Groups: []agyGroup{
		{Name: "Gemini", Percent: 21, ResetsAt: reset},
		{Name: "Claude and GPT", Percent: 0, ResetsAt: reset},
	}}
	if got := agyReport(&State{Agy: q}).percentText(); got != "21% 3h" {
		t.Fatalf("gemini only: %q", got)
	}
	q.Groups[1].Percent = 5
	if got := agyReport(&State{Agy: q}).percentText(); got != "G 21% 3h  C 5% 3h" {
		t.Fatalf("both: %q", got)
	}
	q.Groups[0].Percent, q.Groups[1].Percent = 0, 0
	if got := agyReport(&State{Agy: q}).percentText(); got != "0% 3h" {
		t.Fatalf("none: %q", got)
	}
}

func TestMenubarNoCost(t *testing.T) {
	r := report{Name: "agy", NoCost: true, Quotas: []quota{{Percent: 22}}}
	if got := r.menubar().Title; got != "22%" {
		t.Fatalf("title = %q", got)
	}
}

// TestAPIChanged feeds each usage endpoint the answers it could give after an
// undocumented change. No fetch may panic or record a fresh quota from them:
// the old numbers stay, and the module goes grey with "?" once they are old.
func TestAPIChanged(t *testing.T) {
	home = t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	claudeDir := filepath.Join(home, ".claude-test") // not the default dir, so macOS reads the file too
	write(filepath.Join(claudeDir, ".credentials.json"), `{"claudeAiOauth":{"accessToken":"tok","expiresAt":4102444800000}}`)
	write(filepath.Join(home, ".codex", "auth.json"), `{"tokens":{"access_token":"tok","account_id":"acc"}}`)
	write(filepath.Join(agyDir(), "antigravity-oauth-token"), `{"token":{"access_token":"tok","expiry":"2099-01-01T00:00:00Z"}}`)

	var status int
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	savedClaude, savedCodex, savedAgy := claudeUsageURL, codexUsageURL, agyQuotaURL
	defer func() { claudeUsageURL, codexUsageURL, agyQuotaURL = savedClaude, savedCodex, savedAgy }()
	claudeUsageURL, codexUsageURL, agyQuotaURL = srv.URL, srv.URL, srv.URL

	old := now.Add(-time.Hour)
	reset := now.Add(48 * time.Hour)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		codex  bool // the Codex answer is valid JSON with no spend limit, which a plan without credits also gives
	}{
		{"server error", 500, `{"error":"boom"}`, false},
		{"not found", 404, ``, false},
		{"html page", 200, `<html>login</html>`, false},
		{"empty object", 200, `{}`, true},
		{"null", 200, `null`, true},
		{"array", 200, `[]`, false},
		{"renamed fields", 200, `{"usage":[{"kind":"session","pct":5}],"quota":{"buckets":[]}}`, true},
		{"wrong types", 200, `{"limits":"none","buckets":{"a":1},"spend_control":[]}`, false},
	} {
		status, body = tc.status, tc.body

		c := ClaudeQuota{FetchedAt: old, Limits: []PlanLimit{{Kind: "weekly_all", Name: "Weekly", Percent: 40, ResetsAt: reset}}}
		if err := fetchClaudeAPI(claudeDir, &c); err == nil {
			t.Errorf("%s: claude accepted the answer", tc.name)
		}
		if !c.FetchedAt.Equal(old) || c.Limits[0].Percent != 40 {
			t.Errorf("%s: claude lost the old quota: %+v", tc.name, c)
		}
		accounts := []claudeAccount{{Name: "claude", Dir: claudeDir}}
		cfg.ClaudeAccounts = accounts
		r := claudeReport(&State{Days: map[string]*Day{}, Claude: map[string]ClaudeQuota{"claude": c}})
		cfg.ClaudeAccounts = nil
		if got := r.percentText(); !strings.Contains(got, "40%?") || r.level() != "stale" {
			t.Errorf("%s: claude bar = %q (%s), want 40%%? and grey", tc.name, got, r.level())
		}

		a := agyQuota{FetchedAt: old, Groups: []agyGroup{{Name: "Gemini", Percent: 30, ResetsAt: reset}}}
		if err := fetchAgyQuota(&a); err == nil {
			t.Errorf("%s: agy accepted the answer", tc.name)
		}
		if got := agyReport(&State{Agy: a}).text(); !strings.Contains(got, "30%?") {
			t.Errorf("%s: agy bar = %q, want 30%%?", tc.name, got)
		}

		var s CodexSpend
		if err := fetchCodexAPI(&s); (err == nil) != tc.codex {
			t.Errorf("%s: codex error = %v", tc.name, err)
		}
	}
}

// TestLockSurvivesGC: the state lock must hold after a garbage collection.
// Before, the lock file was only a local, so a GC closed it and a second run
// (the timer next to `burnrate install`) wrote the state at the same time.
func TestLockSurvivesGC(t *testing.T) {
	saved := cacheDir
	defer func() { cacheDir = saved; lockFile.Close(); lockFile = nil }()
	cacheDir = t.TempDir()
	if err := lock(); err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.GC()
	f, err := os.Open(filepath.Join(cacheDir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("got the lock after a GC: the first holder lost it")
	}
}

// TestBadConfig: a config that does not parse gives the defaults, not a half-read config.
func TestBadConfig(t *testing.T) {
	home = t.TempDir()
	dir := filepath.Join(home, ".config", "burnrate")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"disabled": ["codex"], "hide_idle_after_hours": 6,}`), 0o600)
	if c := loadConfig(); len(c.Disabled) != 0 || c.HideIdleAfterHours != 0 {
		t.Fatalf("bad config: got %+v, want defaults", c)
	}
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"disabled": ["codex"]}`), 0o600)
	if c := loadConfig(); len(c.Disabled) != 1 {
		t.Fatalf("good config: got %+v", c)
	}
}

// TestPangoThemeColors: the cost takes the bar's CSS color, not a fixed one.
func TestPangoThemeColors(t *testing.T) {
	r := report{Name: "Codex", Glyph: "x", Today: 2.35, Quotas: []quota{{Percent: 18}}}
	got := r.pango()
	if strings.Contains(got, "#ebdbb2") || !strings.Contains(got, `<span font_family="Symbols Nerd Font Mono">x </span>$2.35`) {
		t.Fatalf("pango = %q", got)
	}
}

// TestI3Text: the i3status line sets a text color, so i3status's default
// "good" green does not tint the cost.
func TestI3Text(t *testing.T) {
	r := report{Name: "Codex", Glyph: "x", Today: 2.35, Quotas: []quota{{Percent: 18}}}
	if got := r.i3text(); !strings.HasPrefix(got, `<span foreground="#ebdbb2">`) || !strings.HasSuffix(got, "</span>") {
		t.Fatalf("i3text = %q", got)
	}
}

func TestWaybarTooltipMarkup(t *testing.T) {
	yesterday := now.AddDate(0, 0, -1).Format("01-02")
	r := report{
		Name:    "Claude",
		Glyph:   "✳",
		GlyphFG: fgClaude,
		Rows: [][]string{
			{"", "work & co", "personal", "total"},
			{yesterday, "$2.10", "$9.92", "$12.02"},
			{today[5:], "$4.20", "$19.85", "$24.05"},
			{"month", "$65.46", "$121.95", "$187.41"},
		},
		Notes: []string{
			"○ work & co (Team)",
			"Weekly: 12% used, resets Tue 22 Dec 14:30",
			"Updated 14:30",
			"",
			"● personal (Max)",
			"Session: 62% used, resets Thu 17 Dec 16:30",
			"Weekly: 89% used, resets Sun 20 Dec 16:30",
		},
	}
	tip := r.waybar().Tooltip
	for _, want := range []string{
		`<span foreground="` + fgClaude + `" size="large" font_family="Symbols Nerd Font Mono">✳</span> <span size="large"><b>Claude</b></span>  <span size="small" foreground="` + fgDim + `">estimate at API prices</span>`,
		`<span foreground="` + fgDim + `">       work &amp; co  personal    total</span>`,
		`<span foreground="` + fgDim + `">` + yesterday + `</span>      $2.10     $9.92   $12.02  <span foreground="` + fgClaude + `">▄▄▄</span>`,
		`<b>` + today[5:] + `      $4.20    $19.85   $24.05</b>  <span foreground="` + fgClaude + `">▄▄▄▄▄▄</span>`,
		`<span foreground="` + fgTrack + `">` + strings.Repeat("─", 43) + `</span>`,
		`<b>month     $65.46   $121.95  $187.41</b>`,
		`<span foreground="` + fgDim + `">○ work &amp; co</span>  <span size="small" foreground="` + fgDim + `">Team</span>`,
		`<span foreground="` + fgClaude + `">●</span> <b>personal</b>  <span size="small" foreground="` + fgDim + `">Max</span>`,
		`<span font_family="monospace">Weekly   <span foreground="` + fgGood + `">▄</span><span foreground="` + fgTrack + `">▄▄▄▄▄▄▄▄▄</span>  <span foreground="` + fgGood + `"> 12%</span></span>  <span size="small" foreground="` + fgDim + `">resets Tue 22 Dec 14:30</span>`,
		`<span font_family="monospace">Session  <span foreground="` + fgWarn + `">▄▄▄▄▄▄</span><span foreground="` + fgTrack + `">▄▄▄▄</span>  <span foreground="` + fgWarn + `"> 62%</span></span>  <span size="small" foreground="` + fgDim + `">resets Thu 17 Dec 16:30</span>`,
		`<span font_family="monospace">Weekly   <span foreground="` + fgBad + `">▄▄▄▄▄▄▄▄▄</span><span foreground="` + fgTrack + `">▄</span>  <span foreground="` + fgBad + `"> 89%</span></span>  <span size="small" foreground="` + fgDim + `">resets Sun 20 Dec 16:30</span>`,
		`<span size="small" foreground="` + fgDim + `">Updated 14:30</span>`,
	} {
		if !strings.Contains(tip, want) {
			t.Fatalf("tooltip missing %q\ngot:\n%s", want, tip)
		}
	}
	// macOS menu bar stays plain text (no Pango tags).
	for _, line := range r.menubar().Lines {
		if strings.Contains(line, "<span") || strings.Contains(line, "<b>") {
			t.Fatalf("menubar line has Pango markup: %q", line)
		}
	}
}

func TestPaceWarning(t *testing.T) {
	// 1h into a 5h session window (20% elapsed).
	reset := now.Add(4 * time.Hour)
	if _, lvl := paceStatus(18, reset, sessionWindow); lvl != "" {
		t.Fatalf("below floor: got %q, want empty", lvl)
	}
	if _, lvl := paceStatus(25, reset, sessionWindow); lvl != "" {
		t.Fatalf("normal pace: got %q, want empty", lvl)
	}
	if ratio, lvl := paceStatus(35, reset, sessionWindow); lvl != "warn" || !near(ratio, 1.75) {
		t.Fatalf("warn pace: got %.2f %q, want 1.75 warn", ratio, lvl)
	}
	if ratio, lvl := paceStatus(48, reset, sessionWindow); lvl != "crit" || !near(ratio, 2.4) {
		t.Fatalf("crit pace: got %.2f %q, want 2.40 crit", ratio, lvl)
	}
	if _, lvl := paceStatus(100, reset, sessionWindow); lvl != "" {
		t.Fatalf("capped at 100%%: got %q, want empty", lvl)
	}

	// Bar text, Pango markup, and tooltip rendering.
	q := quota{Percent: 48, ResetsAt: reset, Window: sessionWindow}
	if got := q.text(); got != "48%▲ 4h" {
		t.Fatalf("text = %q, want 48%%▲ 4h", got)
	}
	r := report{
		Name:   "agy",
		NoCost: true,
		Glyph:  "✦",
		Quotas: []quota{q},
		Notes:  []string{limitNote("Gemini", 48, reset, sessionWindow)},
	}
	wantBar := `<span foreground="` + fgGood + `">48%</span><span foreground="` + fgBad + `">▲</span><span foreground="` + fgGood + `"> 4h</span>`
	if got := r.pango(); !strings.Contains(got, wantBar) {
		t.Fatalf("pango = %q, want %q", got, wantBar)
	}
	wantTip := `<span size="small" foreground="` + fgBad + `">▲ 2.4× pace</span>`
	if got := r.waybar().Tooltip; !strings.Contains(got, wantTip) {
		t.Fatalf("tooltip missing %q\ngot:\n%s", wantTip, got)
	}
	// Stale quota suppresses the pace marker.
	q.Stale = true
	if got := q.text(); got != "48%? 4h" {
		t.Fatalf("stale text = %q, want 48%%? 4h", got)
	}
}

// TestPangoNoCostGap: a quota-only module keeps one icon-font space before the percent.
func TestPangoNoCostGap(t *testing.T) {
	r := report{Name: "agy", Glyph: "x", NoCost: true, Quotas: []quota{{Percent: 18}}}
	if got := r.pango(); !strings.HasPrefix(got, `<span font_family="Symbols Nerd Font Mono">x </span><span foreground=`) {
		t.Fatalf("pango = %q", got)
	}
}

// TestLightTheme: "theme": "light" swaps in darker status colors and i3 text.
func TestLightTheme(t *testing.T) {
	saved := []string{fgText, fgDim, fgTrack, fgGood, fgWarn, fgBad, fgClaude, fgGemini, fgAccent}
	defer func() {
		fgText, fgDim, fgTrack, fgGood, fgWarn, fgBad, fgClaude, fgGemini, fgAccent =
			saved[0], saved[1], saved[2], saved[3], saved[4], saved[5], saved[6], saved[7], saved[8]
	}()
	applyTheme("dark")
	if fgGood != "#36E592" {
		t.Fatalf("dark theme changed fgGood to %s", fgGood)
	}
	applyTheme("light")
	r := report{Name: "Codex", Glyph: "x", Today: 1, Quotas: []quota{{Percent: 18}}}
	if got := r.i3text(); !strings.HasPrefix(got, `<span foreground="#3c3836">`) || !strings.Contains(got, `foreground="#18864A"`) {
		t.Fatalf("light i3text = %q", got)
	}
}

// TestMenubarParts: the Plasma widget styles cost and quota itself, so the
// menu bar JSON carries them apart, with the level and Nerd Font glyph.
func TestMenubarParts(t *testing.T) {
	r := report{Name: "Claude", Glyph: "x", Today: 12.404, Quotas: []quota{{Percent: 90}}}
	m := r.menubar()
	if m.Name != "Claude" || m.Glyph != "x" || m.Cost != "$12.40" || m.Quota != "90%" || m.Level != "crit" {
		t.Fatalf("menubar = %+v", m)
	}
	if m := (report{Name: "agy", NoCost: true, Quotas: []quota{{Percent: 5}}}).menubar(); m.Cost != "" || m.Level != "ok" {
		t.Fatalf("quota-only menubar = %+v", m)
	}
}

// TestInstallPlasmoid: the widget lands in the user's plasmoid dir with the
// binary path filled in.
func TestInstallPlasmoid(t *testing.T) {
	saved := plasmoidDir
	plasmoidDir = filepath.Join(t.TempDir(), "org.goromlagche.burnrate")
	defer func() { plasmoidDir = saved }()
	if err := installPlasmoid("/opt/my bin/burnrate"); err != nil {
		t.Fatal(err)
	}
	qml, err := os.ReadFile(filepath.Join(plasmoidDir, "contents", "ui", "main.qml"))
	if err != nil || !strings.Contains(string(qml), `"'/opt/my bin/burnrate' --menubar"`) || strings.Contains(string(qml), "@BIN@") {
		t.Fatalf("main.qml: %v", err)
	}
	var meta struct{ KPlugin struct{ Id string } }
	b, _ := os.ReadFile(filepath.Join(plasmoidDir, "metadata.json"))
	if json.Unmarshal(b, &meta) != nil || meta.KPlugin.Id != "org.goromlagche.burnrate" {
		t.Fatalf("metadata.json: %s", b)
	}
}

func TestClaudeStreamingDeltaAndEmptyID(t *testing.T) {
	savedHome := home
	defer func() { home = savedHome }()
	home = t.TempDir()
	ts1 := now.UTC().Format(time.RFC3339Nano)
	ts2 := now.Add(time.Second).UTC().Format(time.RFC3339Nano)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	st := &State{Files: map[string]FileState{}, Days: map[string]*Day{}}

	logPath := filepath.Join(home, ".claude", "projects", "p", "s.jsonl")
	// Initial thinking block logs small output_tokens; final block logs full output_tokens.
	chunk1 := `{"type":"assistant","timestamp":"` + ts1 + `","requestId":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":3}}}`
	chunk2 := `{"type":"assistant","timestamp":"` + ts1 + `","requestId":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":3}}}`
	chunk3 := `{"type":"assistant","timestamp":"` + ts1 + `","requestId":"req_1","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":1000000}}}`
	writeLog(t, logPath, chunk1, chunk2)
	scanClaude(st, monthStart)
	// First scan sees chunk1: $4 in + $0.00006 out.
	if got := st.Days[today].ClaudeCost; !near(got, 4.00006) {
		t.Fatalf("after chunk1 = %v, want 4.00006", got)
	}
	// Next scan sees final chunk3: bills the missing output delta to reach $24 total.
	writeLog(t, logPath, chunk3)
	// A resumed session replaying chunk1 and chunk3 must not add anything.
	writeLog(t, filepath.Join(home, ".claude", "projects", "p", "resumed.jsonl"), chunk1, chunk3)
	scanClaude(st, monthStart)
	if got := st.Days[today].ClaudeCost; !near(got, 24) {
		t.Fatalf("after final chunk + resume = %v, want 24", got)
	}

	// Two entries without message.id or requestId must not collapse onto ":".
	noID1 := `{"type":"assistant","timestamp":"` + ts1 + `","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}`
	noID2 := `{"type":"assistant","timestamp":"` + ts2 + `","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}`
	writeLog(t, logPath, noID1, noID2)
	scanClaude(st, monthStart)
	if got := st.Days[today].ClaudeCost; !near(got, 32) {
		t.Fatalf("after empty-ID lines = %v, want 32", got)
	}
}

func TestAccountsChangeInvalidatesState(t *testing.T) {
	savedHome, savedCache, savedCfg, savedNow, savedToday, savedMonth := home, cacheDir, cfg, now, today, month
	defer func() {
		home, cacheDir, cfg, now, today, month = savedHome, savedCache, savedCfg, savedNow, savedToday, savedMonth
	}()
	now = time.Date(2026, 6, 15, 14, 0, 0, 0, time.Local)
	today, month = now.Format("2006-01-02"), now.Format("2006-01")
	home, cacheDir = t.TempDir(), t.TempDir()
	cfg = config{}
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)

	ts := now.UTC().Format(time.RFC3339)
	prompt := `{"type":"user","timestamp":"` + ts + `","message":{"role":"user","content":"hi"}}`
	reply := `{"type":"assistant","timestamp":"` + ts + `","requestId":"r1","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}`
	writeLog(t, filepath.Join(home, ".claude", "projects", "p", "s.jsonl"), prompt, reply)

	// First run with default single account ("claude"), as burnrate install does.
	st := loadState()
	scanClaude(st, monthStart)
	if err := saveState(st); err != nil {
		t.Fatal(err)
	}

	// User adds claude_accounts naming ~/.claude as "work".
	cfg.ClaudeAccounts = []claudeAccount{
		{Name: "work", Dir: "~/.claude"},
		{Name: "personal", Dir: "~/.claude-personal"},
	}
	st = loadState()
	scanClaude(st, monthStart)
	d := st.Days[today]
	if d == nil || !near(d.ClaudeBy["work"], 4) || !near(d.ClaudeCost, 4) || st.Prompted["work"].IsZero() {
		t.Fatalf("after account config change: day=%+v prompted=%+v", d, st.Prompted)
	}
	if err := saveState(st); err != nil {
		t.Fatal(err)
	}

	// Month rollover with unchanged accounts preserves Prompted.
	now = time.Date(2026, 7, 1, 0, 5, 0, 0, time.Local)
	today, month = now.Format("2006-01-02"), now.Format("2006-01")
	st = loadState()
	if st.Prompted["work"].IsZero() {
		t.Fatal("month rollover with unchanged accounts cleared Prompted")
	}
}

func TestHideIdleMonthBoundary(t *testing.T) {
	savedHome, savedCfg, savedNow, savedToday, savedMonth := home, cfg, now, today, month
	defer func() { home, cfg, now, today, month = savedHome, savedCfg, savedNow, savedToday, savedMonth }()
	now = time.Date(2026, 5, 1, 0, 30, 0, 0, time.Local)
	today, month = now.Format("2006-01-02"), now.Format("2006-01")
	home = t.TempDir()
	cfg = config{HideIdleAfterHours: 6}
	monthStart := time.Date(2026, 5, 1, 0, 0, 0, 0, time.Local)
	oneHourAgo := now.Add(-time.Hour) // 2026-04-30 23:30

	claudeLog := filepath.Join(home, ".claude", "projects", "p", "s.jsonl")
	writeLog(t, claudeLog, `{}`)
	os.Chtimes(claudeLog, oneHourAgo, oneHourAgo)

	codexLog := filepath.Join(home, ".codex", "sessions", "2026/04/30", "rollout.jsonl")
	writeLog(t, codexLog, `{}`)
	os.Chtimes(codexLog, oneHourAgo, oneHourAgo)

	st := &State{Files: map[string]FileState{}, Days: map[string]*Day{}}
	scanClaude(st, monthStart)
	scanCodex(st, monthStart)
	if !active(st, "claude") || !active(st, "codex") {
		t.Fatalf("hidden across month boundary: lastUsed=%+v", st.LastUsed)
	}

	if _, err := exec.LookPath("sqlite3"); err == nil {
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		db := openCodeDB()
		if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
			t.Fatal(err)
		}
		ms := strconv.FormatInt(oneHourAgo.UnixMilli(), 10)
		sql := `create table session_v2 (id text, metadata text);
create table session_message (session_id text, type text, time_created integer, data text);
insert into session_v2 values ('s1', null);
insert into session_message values ('s1', 'assistant', ` + ms + `, '{"model":{"providerID":"opencode","id":"m"},"cost":5,"tokens":{"input":100,"output":0,"reasoning":0,"cache":{"read":0,"write":0}}}');`
		if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
			t.Fatalf("sqlite3: %v %s", err, out)
		}
		scanOpenCode(st, monthStart)
		if !active(st, "opencode") {
			t.Fatalf("opencode hidden across month boundary: lastUsed=%+v", st.LastUsed)
		}
		if len(st.Days) != 0 {
			t.Fatalf("last month's opencode message billed into new month: %+v", st.Days)
		}
	}
}

func TestOpenCodeEdgeCases(t *testing.T) {
	// openCodeTime handles null, empty string, RFC3339, and Unix ms.
	var ts openCodeTime
	for _, raw := range []string{"null", `""`, "0"} {
		if err := json.Unmarshal([]byte(raw), &ts); err != nil || ts != 0 {
			t.Fatalf("unmarshal %s: ts=%v err=%v", raw, ts, err)
		}
	}
	if _, err := exec.LookPath("sqlite3"); err == nil {
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		db := openCodeDB()
		if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
			t.Fatal(err)
		}
		sql := `create table credential (integration_id text, active integer, value text);
insert into credential values ('opencode', 1, '{"type":"oauth","access":"tok","metadata":{"orgID":"org1","orgName":"Team"}}');`
		if out, err := exec.Command("sqlite3", db, sql).CombinedOutput(); err != nil {
			t.Fatalf("sqlite3: %v %s", err, out)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Unpicked budget at 300% must not beat picked budget; null resetsAt must parse.
			w.Write([]byte(`[{"limitDollars":10,"spentDollars":30,"picked":false,"resetsAt":null},
				{"limitDollars":100,"spentDollars":120,"picked":true,"resetsAt":null}]`))
		}))
		defer srv.Close()
		saved := openCodeBudgetURL
		defer func() { openCodeBudgetURL = saved }()
		openCodeBudgetURL = func(string) string { return srv.URL }

		var b OpenCodeBudget
		if err := fetchOpenCodeBudget(&b); err != nil {
			t.Fatal(err)
		}
		if b.Limit != 100 || b.Spent != 120 || b.ResetsAt != 0 {
			t.Fatalf("budget = %+v", b)
		}
		r := openCodeReport(&State{Days: map[string]*Day{}, Budget: b})
		if !strings.Contains(r.Notes[0], "$0.00 left") {
			t.Fatalf("over-budget left = %q, want $0.00 left", r.Notes[0])
		}
		if r.Notes[len(r.Notes)-1] == "" {
			t.Fatalf("trailing empty separator in notes: %q", r.Notes)
		}
	}
}

func TestPangoEscapesTagAndAccountParens(t *testing.T) {
	reset := now.Add(4 * time.Hour)
	r := report{
		Name:   "Claude",
		Glyph:  "x",
		Today:  1,
		Quotas: []quota{{Tag: "A&B", Percent: 10}, {Tag: "X<Y>", Percent: 48, ResetsAt: reset, Window: sessionWindow}},
	}
	got := r.pango()
	if !strings.Contains(got, "A&amp;B 10%") || !strings.Contains(got, "X&lt;Y&gt; 48%") {
		t.Fatalf("unescaped pango = %q", got)
	}
	noQuota := report{Name: "Claude", Glyph: "x", Today: 4, Tag: "W&P"}
	if p := noQuota.pango(); !strings.Contains(p, "W&amp;P") {
		t.Fatalf("unescaped fallback tag = %q", p)
	}
	if s := styleAccount("● work (old) (Team)", fgClaude); !strings.Contains(s, "<b>work (old)</b>") || !strings.Contains(s, ">Team<") {
		t.Fatalf("styleAccount = %q", s)
	}
}

func TestCodexZeroResetAndSpendReset(t *testing.T) {
	st := &State{
		Days: map[string]*Day{},
		Codex: CodexQuota{
			UsedPercent: 42, WindowMinutes: 300, ResetsAt: 0,
			SeenAt: now,
		},
		Spend: CodexSpend{Limit: 1000, Used: 500, Percent: 50, ResetsAt: 0, FetchedAt: now},
	}
	r := codexReport(st)
	if r.percentText() != "42%" {
		t.Fatalf("zero reset wiped percent: %q", r.percentText())
	}
	for _, n := range r.Notes {
		if strings.Contains(n, "01 Jan") || strings.Contains(n, "31 Dec") {
			t.Fatalf("epoch date leaked into note: %q", n)
		}
	}

	// Exhausted limit with zero ResetsAt still switches to monthly credits.
	st.Codex.UsedPercent = 100
	if got := codexReport(st).percentText(); got != "50%" {
		t.Fatalf("blocked without reset time = %q, want 50%% credits", got)
	}

	// Past-reset CodexSpend clears to 0%.
	st.Spend.ResetsAt = now.Add(-time.Hour).Unix()
	r = codexReport(st)
	if r.percentText() != "0%" || !strings.Contains(strings.Join(r.Notes, "\n"), "0 / 1000 used") {
		t.Fatalf("past-reset spend = %q notes=%q", r.percentText(), r.Notes)
	}

	// Claude: 100% limit without ResetsAt switches to credits; credits-only response shows c.Percent.
	cq := ClaudeQuota{Limits: []PlanLimit{{Kind: "weekly_scoped", Percent: 100}}, Limit: 500, Percent: 17}
	if p, _, _ := cq.pool(); !near(p, 17) {
		t.Fatalf("claude blocked without reset = %v, want 17", p)
	}
	creditsOnly := ClaudeQuota{Limit: 500, Percent: 33}
	if p, _, _ := creditsOnly.pool(); !near(p, 33) {
		t.Fatalf("claude credits-only = %v, want 33", p)
	}
}

func TestCodexNullTotalOlderSessionAndDatedModel(t *testing.T) {
	savedHome := home
	defer func() { home = savedHome }()
	home = t.TempDir()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	st := &State{Files: map[string]FileState{}, Days: map[string]*Day{}}

	ts1 := now.UTC().Format(time.RFC3339Nano)
	ts2 := now.Add(time.Second).UTC().Format(time.RFC3339Nano)
	// Resumed session originally started over a year ago, with null total_token_usage and dated model.
	oldLog := filepath.Join(home, ".codex", "sessions", "2025/01/01", "rollout.jsonl")
	ctx := `{"timestamp":"` + ts1 + `","type":"turn_context","payload":{"model":"gpt-6.1-sol-2026-08-01","turn_id":"t1"}}`
	ev := func(ts string) string {
		return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":null,"last_token_usage":{"input_tokens":100000,"output_tokens":0}}}}`
	}
	writeLog(t, oldLog, ctx, ev(ts1), ev(ts2))
	scanCodex(st, monthStart)
	d := st.Days[today]
	// 2 events * 100K input * $2/M = $0.40
	if d == nil || d.CodexTokens != 200_000 || !near(d.CodexCost, 0.4) {
		t.Fatalf("codex day = %+v, want 200k tokens and $0.40", d)
	}
	// Non-dated suffix like -mini must not match gpt-6.1-sol.
	if got := (codexUsage{Input: 100_000}).cost("gpt-6.1-sol-mini", false); got != 0 {
		t.Fatalf("non-dated variant priced at %v, want 0", got)
	}
}

func TestThresholdRoundingConsistency(t *testing.T) {
	if got := (quota{Percent: 84.6}).level(); got != "crit" {
		t.Fatalf("84.6%% level = %q, want crit", got)
	}
	if got := (quota{Percent: 59.6}).level(); got != "warn" {
		t.Fatalf("59.6%% level = %q, want warn", got)
	}
	reset := now.Add(4 * time.Hour) // 20% elapsed in 5h window
	if ratio, lvl := paceStatus(39.2, reset, sessionWindow); lvl != "crit" || !near(ratio, 1.96) {
		t.Fatalf("1.96x pace = %.2f %q, want 1.96 crit", ratio, lvl)
	}
	r := report{Name: "agy", NoCost: true, Quotas: []quota{{Percent: 39.2, ResetsAt: reset, Window: sessionWindow}}}
	if m := r.menubar(); m.Pace != "crit" {
		t.Fatalf("menubar pace = %q, want crit", m.Pace)
	}
}

func TestSymlinksAndCleanPaths(t *testing.T) {
	savedHome, savedCfg := home, cfg
	defer func() { home, cfg = savedHome, savedCfg }()
	home = t.TempDir()
	cfg = config{}
	target := t.TempDir()
	ts := now.UTC().Format(time.RFC3339)
	reply := `{"type":"assistant","timestamp":"` + ts + `","requestId":"r1","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":0}}}`
	writeLog(t, filepath.Join(target, "projects", "p", "s.jsonl"), reply)
	writeLog(t, filepath.Join(target, ".claude.json"), "{}")

	// Symlink ~/.claude-work -> target and verify discovery + scanning.
	link := filepath.Join(home, ".claude-work")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", link+"/")
	dirs := claudeDirs()
	if len(dirs) != 1 || dirs[0] != link {
		t.Fatalf("claudeDirs = %v, want [%s]", dirs, link)
	}
	cfg.ClaudeAccounts = []claudeAccount{{Name: "work", Dir: link + "/"}}
	if got := claudeAccounts()[0].Dir; got != link {
		t.Fatalf("uncleaned dir = %q, want %q", got, link)
	}
	st := &State{Files: map[string]FileState{}, Days: map[string]*Day{}}
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	scanClaude(st, monthStart)
	if d := st.Days[today]; d == nil || !near(d.ClaudeCost, 4) {
		t.Fatalf("symlink scan failed: %+v", d)
	}
}

func TestRecentDaysPerToolAndMultiAccountNoQuota(t *testing.T) {
	savedCfg := cfg
	defer func() { cfg = savedCfg }()
	st := &State{
		Days: map[string]*Day{
			today: {ClaudeCost: 12, ClaudeBy: map[string]float64{"work": 8, "personal": 4}},
		},
		Prompted: map[string]time.Time{"work": now.Add(-time.Hour), "personal": now},
		Claude:   map[string]ClaudeQuota{"personal": {TriedAt: now}},
	}
	// Codex has no usage today, so its table has only the month row.
	if rows := codexReport(st).Rows; len(rows) != 1 || rows[0][0] != "month" {
		t.Fatalf("codex rows polluted by claude day: %v", rows)
	}
	if rows := openCodeReport(st).Rows; len(rows) != 1 || rows[0][0] != "month" {
		t.Fatalf("opencode rows polluted by claude day: %v", rows)
	}

	// Multi-account Claude without quota on active account still tags the bar and marks tooltip.
	cfg.ClaudeAccounts = []claudeAccount{{Name: "work", Dir: "~/.claude"}, {Name: "personal", Dir: "~/.claude-personal"}}
	r := claudeReport(st)
	if r.text() != "Claude $4.00 P" || r.menubar().Tag != "P" || r.menubar().Title != "$4.00  P" {
		t.Fatalf("multi-account no-quota bar = %q menubar=%+v", r.text(), r.menubar())
	}
	if notes := strings.Join(r.Notes, "\n"); !strings.Contains(notes, "● personal") || !strings.Contains(notes, "Quota unavailable") {
		t.Fatalf("multi-account no-quota notes = %q", notes)
	}
}

func TestInstallQuoting(t *testing.T) {
	if got := systemdQuote(`/opt/my "bin"/100%\burnrate`); got != `/opt/my \"bin\"/100%%\\burnrate` {
		t.Fatalf("systemdQuote = %q", got)
	}
	saved := plasmoidDir
	plasmoidDir = filepath.Join(t.TempDir(), "org.goromlagche.burnrate")
	defer func() { plasmoidDir = saved }()
	if err := installPlasmoid(`/home/o'connor/bin/burnrate`); err != nil {
		t.Fatal(err)
	}
	qml, err := os.ReadFile(filepath.Join(plasmoidDir, "contents", "ui", "main.qml"))
	if err != nil || !strings.Contains(string(qml), `"'/home/o'\\''connor/bin/burnrate' --menubar"`) {
		t.Fatalf("escaped qml = %v\n%s", err, qml)
	}
}

func TestPaceWindowsClaudeAndAgy(t *testing.T) {
	// A remaining time far past the assumed window (e.g. weekly reset checked against 5h)
	// must not clamp elapsed time to 5% and emit a bogus 9.9x warning.
	if ratio, lvl := paceStatus(88, now.Add(67*time.Hour), sessionWindow); lvl != "" || ratio != 0 {
		t.Fatalf("mismatched window gave %.1f %q, want empty", ratio, lvl)
	}
	// Small server rounding/clock skew (+10m on a 5h window) still warns when burning fast.
	if _, lvl := paceStatus(40, now.Add(sessionWindow+10*time.Minute), sessionWindow); lvl != "crit" {
		t.Fatalf("small skew = %q, want crit", lvl)
	}
	// 99.6% rounds to 100% and must not display 100%▲.
	if _, lvl := paceStatus(99.6, now.Add(4*time.Hour), sessionWindow); lvl != "" {
		t.Fatalf("99.6%% gave %q, want empty", lvl)
	}

	// agy weekly bucket (88% with ~67h left -> 60% elapsed -> 1.46x, below 1.5x warn)
	// must infer weeklyWindow rather than 5h sessionWindow (which produced 9.9x).
	weeklyReset := now.Add(67 * time.Hour)
	q := agyQuota{
		FetchedAt: now,
		Groups: []agyGroup{
			{Name: "Gemini", Percent: 87.6, ResetsAt: weeklyReset},
			{Name: "Claude and GPT", Percent: 40, ResetsAt: now.Add(4 * time.Hour), WindowMinutes: 300},
		},
	}
	r := agyReport(&State{Agy: q})
	if strings.Contains(r.Notes[0], "▲") || strings.Contains(r.Quotas[0].text(), "▲") {
		t.Fatalf("agy weekly Gemini wrongly flagged pace: bar=%q note=%q", r.Quotas[0].text(), r.Notes[0])
	}
	if !strings.Contains(r.Notes[1], "▲ 2.0× pace") || !strings.Contains(r.Quotas[1].text(), "40%▲") {
		t.Fatalf("agy 5h Claude and GPT missed pace: bar=%q note=%q", r.Quotas[1].text(), r.Notes[1])
	}
	// Raising weekly Gemini to 92% (92 / 60.1 = 1.53x) triggers genuine weekly warn pace.
	q.Groups[0].Percent = 92
	r = agyReport(&State{Agy: q})
	if !strings.Contains(r.Notes[0], "▲ 1.5× pace") {
		t.Fatalf("agy weekly Gemini genuine pace = %q, want ▲ 1.5× pace", r.Notes[0])
	}

	// fetchAgyQuota remembers weekly WindowMinutes across the same reset cycle even
	// once <5h remain, preventing a late-week flip to 5h.
	savedHome, savedURL := home, agyQuotaURL
	defer func() { home, agyQuotaURL = savedHome, savedURL }()
	home = t.TempDir()
	if err := os.MkdirAll(agyDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	tok := `{"token":{"access_token":"tok","expiry":"2099-01-01T00:00:00Z"}}`
	os.WriteFile(filepath.Join(agyDir(), "antigravity-oauth-token"), []byte(tok), 0o600)

	nearReset := now.Add(4 * time.Hour).UTC().Truncate(time.Second)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"buckets":[{"modelId":"gemini-3-flash","remainingFraction":0.12,"resetTime":"` +
			nearReset.Format(time.RFC3339) + `"}]}`))
	}))
	defer srv.Close()
	agyQuotaURL = srv.URL

	prev := agyQuota{Groups: []agyGroup{{Name: "Gemini", Percent: 80, ResetsAt: nearReset, WindowMinutes: int64(weeklyWindow / time.Minute)}}}
	if err := fetchAgyQuota(&prev); err != nil {
		t.Fatal(err)
	}
	if prev.Groups[0].WindowMinutes != int64(weeklyWindow/time.Minute) {
		t.Fatalf("weekly WindowMinutes flipped near reset: %+v", prev.Groups[0])
	}
	if r := agyReport(&State{Agy: prev}); strings.Contains(r.Notes[0], "▲") {
		t.Fatalf("weekly bucket near reset wrongly flagged pace: %q", r.Notes[0])
	}

	// Claude: unknown limit kinds disable pace, and stale quotas hide pace in tooltips too.
	if got := (PlanLimit{Kind: "monthly", Name: "Monthly"}).window(); got != 0 {
		t.Fatalf("unknown PlanLimit kind window = %v, want 0", got)
	}
	staleClaude := ClaudeQuota{
		FetchedAt: now.Add(-time.Hour),
		Limits:    []PlanLimit{{Kind: "session", Name: "Session", Percent: 50, ResetsAt: now.Add(4 * time.Hour)}},
	}
	cr := claudeReport(&State{Days: map[string]*Day{}, Claude: map[string]ClaudeQuota{"claude": staleClaude}})
	if strings.Contains(strings.Join(cr.Notes, "\n"), "▲") {
		t.Fatalf("stale claude tooltip still showed pace: %q", cr.Notes)
	}
}

func TestAgyWindowLearning(t *testing.T) {
	short := now.Add(3 * time.Hour)
	// First sight with a short time to the reset: 5h or the end of a week. No pace.
	if got := agyWindow(nil, short, now); got != 0 {
		t.Fatalf("first sight = %v, want 0", got)
	}
	q := agyQuota{FetchedAt: now, Groups: []agyGroup{{Name: "Gemini", Percent: 90, ResetsAt: short}}}
	if r := agyReport(&State{Agy: q}); strings.Contains(r.Quotas[0].text(), "▲") || strings.Contains(r.Notes[0], "▲") {
		t.Fatalf("late-week first sight flagged pace: bar=%q note=%q", r.Quotas[0].text(), r.Notes[0])
	}
	// Same reset seen again: still unknown.
	unknown := &agyGroup{ResetsAt: short}
	if got := agyWindow(unknown, short, now); got != 0 {
		t.Fatalf("same reset = %v, want 0", got)
	}
	// The reset moved to a new cycle that is not a week later: a 5-hour window.
	if got := agyWindow(&agyGroup{ResetsAt: now.Add(-2 * time.Hour)}, short, now); got != sessionWindow {
		t.Fatalf("new short cycle = %v, want %v", got, sessionWindow)
	}
	// The reset moved by a week: a weekly window.
	if got := agyWindow(&agyGroup{ResetsAt: short.Add(-weeklyWindow)}, short, now); got != weeklyWindow {
		t.Fatalf("week-later cycle = %v, want %v", got, weeklyWindow)
	}
	// A learned window carries into the next cycle.
	if got := agyWindow(&agyGroup{ResetsAt: now.Add(-time.Hour), WindowMinutes: 300}, short, now); got != sessionWindow {
		t.Fatalf("learned window = %v, want %v", got, sessionWindow)
	}
	// Far reset: weekly, whatever came before.
	if got := agyWindow(&agyGroup{WindowMinutes: 300}, now.Add(3*24*time.Hour), now); got != weeklyWindow {
		t.Fatalf("far reset = %v, want %v", got, weeklyWindow)
	}
}

func TestClaudePoolWindowAndRoundedBlock(t *testing.T) {
	// An unknown limit kind has no window, so the bar shows no pace, like the tooltip.
	c := ClaudeQuota{FetchedAt: now, Limits: []PlanLimit{{Kind: "daily", Name: "Daily", Percent: 70, ResetsAt: now.Add(5 * 24 * time.Hour)}}}
	if _, _, w := c.pool(); w != 0 {
		t.Fatalf("unknown kind window = %v, want 0", w)
	}
	// 99.6% reads "100%", so it switches to credits.
	c = ClaudeQuota{Limit: 500, Percent: 10, Limits: []PlanLimit{{Kind: "session", Percent: 99.6, ResetsAt: now.Add(time.Hour)}}}
	if p, _, _ := c.pool(); !near(p, 10) {
		t.Fatalf("99.6%% session = %v, want credits 10", p)
	}
	st := &State{Days: map[string]*Day{},
		Codex: CodexQuota{UsedPercent: 99.6, WindowMinutes: 300, ResetsAt: now.Add(time.Hour).Unix(), SeenAt: now},
		Spend: CodexSpend{Limit: 1000, Used: 200, Percent: 20, FetchedAt: now}}
	if got := codexReport(st).percentText(); got != "20%" {
		t.Fatalf("codex 99.6%% = %q, want credits 20%%", got)
	}
}

func TestCodexCreditsPace(t *testing.T) {
	// 10 days into a 31-day month, 60% of credits used: about 1.9x pace.
	reset := now.Add(21 * 24 * time.Hour)
	st := &State{Days: map[string]*Day{},
		Codex: CodexQuota{UsedPercent: 100, WindowMinutes: 300, ResetsAt: now.Add(time.Hour).Unix(), SeenAt: now},
		Spend: CodexSpend{Limit: 1000, Used: 600, Percent: 60, ResetsAt: reset.Unix(), FetchedAt: now}}
	r := codexReport(st)
	if got := r.percentText(); !strings.HasPrefix(got, "60%▲") {
		t.Fatalf("credits bar = %q, want 60%%▲", got)
	}
	notes := strings.Join(r.Notes, "\n")
	if !strings.Contains(notes, "resets ") || !strings.Contains(notes, "× pace") {
		t.Fatalf("credits note has no pace: %q", notes)
	}
	if w := r.waybar().Tooltip; !strings.Contains(w, fgWarn+`">▲ 1.`) {
		t.Fatalf("credits pace not colored: %q", w)
	}
	// On pace: no marker.
	st.Spend.Used, st.Spend.Percent = 350, 35
	if r := codexReport(st); strings.Contains(r.percentText(), "▲") || strings.Contains(strings.Join(r.Notes, "\n"), "pace") {
		t.Fatalf("on-pace credits flagged: %q %q", r.percentText(), r.Notes)
	}
	// Stale credits: no pace.
	st.Spend.Used, st.Spend.Percent, st.Spend.FetchedAt = 600, 60, now.Add(-2*apiStale)
	if r := codexReport(st); strings.Contains(r.percentText(), "▲") || strings.Contains(strings.Join(r.Notes, "\n"), "pace") {
		t.Fatalf("stale credits flagged: %q %q", r.percentText(), r.Notes)
	}
}

func TestCodexByModel(t *testing.T) {
	savedHome := home
	defer func() { home = savedHome }()
	home = t.TempDir()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)
	st := &State{Files: map[string]FileState{}, Days: map[string]*Day{}}
	ts := func(i int) string { return now.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339Nano) }
	ctx := func(i int, model, turn string) string {
		return `{"timestamp":"` + ts(i) + `","type":"turn_context","payload":{"model":"` + model + `","turn_id":"` + turn + `"}}`
	}
	ev := func(i int, in int) string {
		return fmt.Sprintf(`{"timestamp":"%s","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total":%d},"last_token_usage":{"input_tokens":%d,"output_tokens":0}}}}`, ts(i), i, in)
	}
	writeLog(t, filepath.Join(home, ".codex", "sessions", "s.jsonl"),
		ctx(1, "gpt-6.1-sol-2026-08-01", "t1"), ev(2, 100_000), // $0.20
		ctx(3, "gpt-6.1-sol", "t2"), ev(4, 50_000), // $0.10, same model
		ctx(5, "gpt-6.3-astra", "t3"), ev(6, 100_000), // $0.80
		ctx(7, "codex-auto-review", "t4"), ev(8, 200_000), // unpriced
	)
	scanCodex(st, monthStart)
	d := st.Days[today]
	if d == nil || len(d.CodexBy) != 3 || !near(d.CodexBy["gpt-6.1-sol"].Cost, 0.3) || d.CodexBy["gpt-6.1-sol"].Tokens != 150_000 {
		t.Fatalf("codex by model = %+v", d)
	}
	var models []string
	notes := codexReport(st).Notes
	for i, n := range notes {
		if n == "Month by model:" {
			models = notes[i+1:]
		}
	}
	want := []string{"  gpt-6.3-astra $0.80 · 100k", "  gpt-6.1-sol $0.30 · 150k", "  codex-auto-review unpriced · 200k"}
	if !slices.Equal(models, want) {
		t.Fatalf("model notes = %q, want %q", models, want)
	}
}
