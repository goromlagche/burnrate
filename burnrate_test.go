package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	home = t.TempDir()
	saved := cfg
	defer func() { cfg = saved }()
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
	r := report{
		Name:    "Claude",
		Glyph:   "✳",
		GlyphFG: fgClaude,
		Rows: [][]string{
			{"", "work & co", "personal", "total"},
			{"12-16", "$2.10", "$9.92", "$12.02"},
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
		`<span foreground="` + fgDim + `">12-16</span>      $2.10     $9.92   $12.02  <span foreground="` + fgClaude + `">▄▄▄</span>`,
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
