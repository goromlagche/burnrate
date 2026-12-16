// burnrate shows daily Claude, Codex, OpenCode and agy usage and quota in the status bar.
//
// It runs once and exits. On Linux a systemd user timer runs it every 15 seconds
// and Waybar (or i3status) reads the files it writes. On macOS BurnrateBar runs
// it with --menubar and shows the items in the menu bar.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	apiInterval = 5 * time.Minute
	apiStale    = 30 * time.Minute
)

// The usage endpoints are undocumented. They are vars so tests can point them at a fake server.
var (
	claudeUsageURL = "https://api.anthropic.com/api/oauth/usage"
	codexUsageURL  = "https://chatgpt.com/backend-api/wham/usage"
)

type Day struct {
	ClaudeCost  float64             `json:"claude_cost"`       // estimate at API list prices, all accounts
	ClaudeBy    map[string]float64  `json:"claude_by_account"` // the same, per account name
	CodexTokens int64               `json:"codex_tokens"`
	CodexCost   float64             `json:"codex_cost"` // estimate at API list prices
	CodexBy     map[string]ModelUse `json:"codex_by_model,omitempty"`
	// OpenCode is recomputed from its database on every run.
	OpenCodeTokens int64              `json:"opencode_tokens,omitempty"`
	OpenCodeCost   float64            `json:"opencode_cost,omitempty"`
	OpenCodeBy     map[string]float64 `json:"opencode_by_provider,omitempty"`
}

// ModelUse is one model's tokens and estimated cost on one day.
type ModelUse struct {
	Tokens int64   `json:"tokens"`
	Cost   float64 `json:"cost"`
}

type FileState struct {
	Offset int64 `json:"offset"`
	// Codex token_count lines carry no model, turn or tier; carry them from earlier lines.
	Model    string `json:"model,omitempty"`
	Turn     string `json:"turn,omitempty"`
	Priority bool   `json:"priority,omitempty"`
}

// ClaudeQuota holds the plan limits and the usage credits that cover use past them.
type ClaudeQuota struct {
	Plan      string      `json:"plan"` // subscription type, such as "team" or "pro"
	Limits    []PlanLimit `json:"limits"`
	Used      float64     `json:"used"` // usage credits, USD
	Limit     float64     `json:"limit"`
	Percent   float64     `json:"percent"`
	FetchedAt time.Time   `json:"fetched_at"`
	TriedAt   time.Time   `json:"tried_at"` // last fetch, failed or not
}

// PlanLimit is one session or weekly limit, as the Claude usage settings page shows it.
type PlanLimit struct {
	Kind     string    `json:"kind"` // "session", "weekly_all", "weekly_scoped"
	Name     string    `json:"name"`
	Percent  float64   `json:"percent"`
	ResetsAt time.Time `json:"resets_at"`
}

type CodexWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int64   `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
}

type CodexQuota struct {
	UsedPercent   float64      `json:"used_percent"`
	WindowMinutes int64        `json:"window_minutes"`
	ResetsAt      int64        `json:"resets_at"`
	Secondary     *CodexWindow `json:"secondary,omitempty"`
	SeenAt        time.Time    `json:"seen_at"`
}

// CodexSpend is the workspace's monthly spend control, in credits.
type CodexSpend struct {
	Used      float64   `json:"used"`
	Limit     float64   `json:"limit"` // 0 when the workspace sets no limit
	Percent   float64   `json:"percent"`
	ResetsAt  int64     `json:"resets_at"`
	FetchedAt time.Time `json:"fetched_at"`
	TriedAt   time.Time `json:"tried_at"` // last fetch, failed or not
}

// Bump to force a full rescan when the parsed fields change.
const stateVersion = 11

type State struct {
	Version  int                  `json:"version"`
	Month    string               `json:"month"`
	Accounts []claudeAccount      `json:"claude_accounts,omitempty"`
	Files    map[string]FileState `json:"files"`
	Seen     map[string]bool      `json:"seen"`             // billed Codex events
	Billed   map[string]float64   `json:"billed,omitempty"` // max cost billed per Claude message
	Days     map[string]*Day      `json:"days"`
	// Claude quota and the time of your last prompt, per account name.
	Claude   map[string]ClaudeQuota `json:"claude_quotas"`
	Prompted map[string]time.Time   `json:"claude_prompted"`
	OpenCode bool                   `json:"-"` // the OpenCode database was read this run
	LastUsed map[string]time.Time   `json:"-"` // newest log write per module, this run
	Codex    CodexQuota             `json:"codex"`
	Spend    CodexSpend             `json:"codex_spend"`
	Budget   OpenCodeBudget         `json:"opencode_budget"`
	Agy      agyQuota               `json:"agy"`
}

var (
	home, _  = os.UserHomeDir()
	cacheDir = filepath.Join(home, ".cache", "burnrate")
	cfg      = loadConfig()
	now      = time.Now()
	today    = now.Format("2006-01-02")
	month    = now.Format("2006-01")
)

func main() {
	// Launchers such as Vorssaint run a link named burnrate-text with the typed text as an argument.
	if filepath.Base(os.Args[0]) == "burnrate-text" {
		os.Args = []string{os.Args[0], "--text"}
	}
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		subcommand(os.Args[1])
		return
	}

	jsonOut := flag.Bool("json", false, "print full state as JSON")
	menubar := flag.Bool("menubar", false, "print macOS menu bar items as JSON")
	text := flag.Bool("text", false, "print one line, e.g. for a launcher")
	showVersion := flag.Bool("version", false, "print the version")
	flag.Parse()
	if *showVersion {
		fmt.Println(version())
		return
	}
	if flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	applyTheme(cfg.Theme)

	// The timer and a manual refresh can overlap; serialize them on the state file.
	if err := lock(); err != nil {
		fmt.Fprintln(os.Stderr, "lock:", err)
		os.Exit(1)
	}
	now = time.Now()
	today = now.Format("2006-01-02")
	month = now.Format("2006-01")

	st := loadState()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.Local)

	hasClaude, hasCodex := enabled("claude") && claudeInstalled(), enabled("codex") && codexInstalled()
	if hasClaude {
		scanClaude(st, monthStart)
	}
	if hasCodex {
		scanCodex(st, monthStart)
	}
	if enabled("opencode") {
		scanOpenCode(st, monthStart)
	}
	fetchQuotas(st)

	if err := saveState(st); err != nil {
		fmt.Fprintln(os.Stderr, "save state:", err)
	}
	reports := map[string]report{}
	if hasClaude && active(st, "claude") {
		reports["claude"] = claudeReport(st)
	}
	if hasCodex && active(st, "codex") {
		reports["codex"] = codexReport(st)
	}
	if st.OpenCode && active(st, "opencode") {
		reports["opencode"] = openCodeReport(st)
	}
	if enabled("agy") && agyInstalled() {
		st.used("agy", agyLastUsed())
		if active(st, "agy") {
			reports["agy"] = agyReport(st)
		}
	}
	// A module left out removes its files, so Waybar hides it.
	for _, name := range modules {
		if _, ok := reports[name]; !ok {
			for _, ext := range []string{".json", ".txt"} {
				_ = os.Remove(filepath.Join(cacheDir, name+ext))
			}
		}
	}
	// <name>.json for Waybar, <name>.txt for i3status read_file.
	for name, r := range reports {
		j, _ := json.Marshal(r.waybar())
		if err := writeAtomic(filepath.Join(cacheDir, name+".json"), append(j, '\n')); err != nil {
			fmt.Fprintln(os.Stderr, "write bar:", err)
			os.Exit(1)
		}
		if err := writeAtomic(filepath.Join(cacheDir, name+".txt"), []byte(r.i3text()+"\n")); err != nil {
			fmt.Fprintln(os.Stderr, "write bar:", err)
			os.Exit(1)
		}
	}

	if *text {
		var parts []string
		for _, name := range modules {
			if r, ok := reports[name]; ok {
				parts = append(parts, r.text())
			}
		}
		fmt.Println(strings.Join(parts, " · "))
	}

	if *menubar {
		items := []menubarItem{}
		for _, name := range modules {
			if r, ok := reports[name]; ok {
				items = append(items, r.menubar())
			}
		}
		out, _ := json.Marshal(items)
		fmt.Println(string(out))
	}

	if *jsonOut {
		out, _ := json.MarshalIndent(map[string]any{
			"days": st.Days, "claude": st.Claude, "claude_prompted": st.Prompted,
			"codex": st.Codex, "codex_spend": st.Spend, "opencode_budget": st.Budget, "agy": st.Agy,
		}, "", "  ")
		fmt.Println(string(out))
	}
}

// config is optional, read from ~/.config/burnrate/config.json.
type config struct {
	CodexCreditUSD float64         `json:"codex_credit_usd"` // set by your OpenAI agreement
	ClaudeAccounts []claudeAccount `json:"claude_accounts"`
	Disabled       []string        `json:"disabled"` // modules to turn off, such as "codex"
	// Hide a module whose logs have not changed for this many hours; 0 shows all.
	HideIdleAfterHours float64 `json:"hide_idle_after_hours"`
	Theme              string  `json:"theme"` // "light" for a light bar; default dark
}

// modules are the bar modules, in bar order.
var modules = []string{"claude", "codex", "opencode", "agy"}

// enabled reports whether the config leaves a module on.
func enabled(name string) bool {
	return !slices.Contains(cfg.Disabled, name)
}

// claudeAccount is one Claude Code config dir (CLAUDE_CONFIG_DIR), signed in to one account.
type claudeAccount struct {
	Name string `json:"name"`
	Dir  string `json:"dir"`
}

func loadConfig() (c config) {
	path := filepath.Join(home, ".config", "burnrate", "config.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	// A typo, such as a trailing comma, would otherwise drop every setting without a word.
	if err := json.Unmarshal(b, &c); err != nil {
		fmt.Fprintf(os.Stderr, "config %s: %v; using defaults\n", path, err)
		return config{}
	}
	return c
}

// claudeAccounts returns the configured accounts, or ~/.claude alone.
// Dirs may use ~/ and $VARS. A missing name comes from the dir, and names
// are made unique, since they key the state.
func claudeAccounts() []claudeAccount {
	var accounts []claudeAccount
	seen := map[string]bool{}
	for _, a := range cfg.ClaudeAccounts {
		if a.Dir = os.ExpandEnv(a.Dir); a.Dir == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(a.Dir, "~/"); ok {
			a.Dir = filepath.Join(home, rest)
		}
		a.Dir = filepath.Clean(a.Dir)
		if a.Name == "" {
			a.Name = accountName(a.Dir)
		}
		for base, i := a.Name, 2; seen[a.Name]; i++ {
			a.Name = fmt.Sprintf("%s-%d", base, i)
		}
		seen[a.Name] = true
		accounts = append(accounts, a)
	}
	if len(accounts) == 0 {
		return []claudeAccount{{Name: "claude", Dir: filepath.Join(home, ".claude")}}
	}
	return accounts
}

// exists reports whether path exists.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// claudeInstalled reports whether any Claude account's config dir exists.
// Without one, the module stays hidden.
func claudeInstalled() bool {
	return slices.ContainsFunc(claudeAccounts(), func(a claudeAccount) bool { return exists(a.Dir) })
}

// codexInstalled reports whether Codex has its config dir. Without it, the module stays hidden.
func codexInstalled() bool { return exists(filepath.Join(home, ".codex")) }

// accountName names an account after its dir: ~/.claude-work is "claude-work".
func accountName(dir string) string {
	if name := strings.TrimLeft(filepath.Base(dir), "."); name != "" {
		return name
	}
	return "claude"
}

// claudeDirs finds Claude Code config dirs: ~/.claude, CLAUDE_CONFIG_DIR, and
// any dir in home with session logs and Claude Code's own files.
func claudeDirs() []string {
	var dirs []string
	isConfig := func(d string) bool {
		if _, err := os.Stat(filepath.Join(d, "projects")); err != nil {
			return false
		}
		for _, f := range []string{".credentials.json", ".claude.json"} {
			if _, err := os.Stat(filepath.Join(d, f)); err == nil {
				return true
			}
		}
		return d == filepath.Join(home, ".claude") // macOS keeps its credentials in the Keychain
	}
	entries, _ := os.ReadDir(home)
	for _, e := range entries {
		d := filepath.Join(home, e.Name())
		if info, err := os.Stat(d); err == nil && info.IsDir() && isConfig(d) {
			dirs = append(dirs, d)
		}
	}
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		if rest, ok := strings.CutPrefix(d, "~/"); ok {
			d = filepath.Join(home, rest)
		}
		d = filepath.Clean(d)
		if !slices.Contains(dirs, d) && isConfig(d) {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// lock holds an exclusive lock on the state until the process exits.
// lockFile holds the state lock until the process exits. It must stay
// referenced: a garbage-collected *os.File closes its descriptor, and closing
// it drops the lock while this run still writes the state.
var lockFile *os.File

func lock() error {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(cacheDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return err
	}
	lockFile = f
	return nil
}

func loadState() *State {
	st := &State{}
	if b, err := os.ReadFile(filepath.Join(cacheDir, "state.json")); err == nil {
		_ = json.Unmarshal(b, st)
	}
	accounts := claudeAccounts()
	accountsChanged := !slices.Equal(st.Accounts, accounts)
	if st.Month != month || st.Version != stateVersion || accountsChanged {
		// New month, schema bump, or changed Claude accounts: drop per-file progress
		// and dedup keys, keep quota caches.
		st.Version = stateVersion
		st.Month = month
		st.Accounts = accounts
		st.Files = map[string]FileState{}
		st.Seen = map[string]bool{}
		st.Billed = map[string]float64{}
		st.Days = map[string]*Day{}
		if accountsChanged {
			st.Prompted = map[string]time.Time{}
		}
	}
	if st.Files == nil {
		st.Files = map[string]FileState{}
	}
	if st.Seen == nil {
		st.Seen = map[string]bool{}
	}
	if st.Billed == nil {
		st.Billed = map[string]float64{}
	}
	if st.Days == nil {
		st.Days = map[string]*Day{}
	}
	if st.Claude == nil {
		st.Claude = map[string]ClaudeQuota{}
	}
	if st.Prompted == nil {
		st.Prompted = map[string]time.Time{}
	}
	return st
}

func saveState(st *State) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(cacheDir, "state.json"), b)
}

func writeAtomic(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (st *State) day(ts time.Time) *Day {
	key := ts.Local().Format("2006-01-02")
	d := st.Days[key]
	if d == nil {
		d = &Day{}
		st.Days[key] = d
	}
	return d
}

// readNew calls fn for each complete line added to path since the last run.
func readNew(st *State, path string, fn func(line []byte, fs *FileState)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return
	}
	fstate := st.Files[path]
	if info.Size() < fstate.Offset {
		fstate = FileState{} // truncated or replaced
	}
	if info.Size() == fstate.Offset {
		return
	}
	if _, err := f.Seek(fstate.Offset, io.SeekStart); err != nil {
		return
	}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			break // partial last line: retry next run
		}
		fstate.Offset += int64(len(line))
		fn(line, &fstate)
	}
	st.Files[path] = fstate
}

// walkJSONL calls fn for each .jsonl file under root modified since `since`,
// and returns the newest modification time across all .jsonl files under root.
func walkJSONL(root string, since time.Time, fn func(path string)) (newest time.Time) {
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if info, err := d.Info(); err == nil {
			newest = later(newest, info.ModTime())
			if !info.ModTime().Before(since) {
				fn(path)
			}
		}
		return nil
	})
	return newest
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// used records that a module's logs were written at t.
func (st *State) used(name string, t time.Time) {
	if st.LastUsed == nil {
		st.LastUsed = map[string]time.Time{}
	}
	st.LastUsed[name] = later(st.LastUsed[name], t)
}

// active reports whether a module was used recently enough to show. With
// hide_idle_after_hours unset, every module shows.
func active(st *State, name string) bool {
	h := cfg.HideIdleAfterHours
	return h <= 0 || now.Sub(st.LastUsed[name]) < time.Duration(h*float64(time.Hour))
}

type claudeLine struct {
	Type        string    `json:"type"`
	Timestamp   time.Time `json:"timestamp"`
	RequestID   string    `json:"requestId"`
	IsMeta      bool      `json:"isMeta"`      // added by Claude Code, not typed
	IsSidechain bool      `json:"isSidechain"` // a subagent's conversation
	Message     struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Usage   *claudeUsage    `json:"usage"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// isPrompt reports whether a user line is something you typed, not a tool
// result or a line that Claude Code or a subagent adds.
func (l claudeLine) isPrompt() bool {
	return l.Type == "user" && !l.IsMeta && !l.IsSidechain && !bytes.Contains(l.Message.Content, []byte(`"tool_result"`))
}

func scanClaude(st *State, monthStart time.Time) {
	if st.Billed == nil {
		st.Billed = map[string]float64{}
	}
	if st.Prompted == nil {
		st.Prompted = map[string]time.Time{}
	}
	reply, prompt := []byte(`"type":"assistant"`), []byte(`"type":"user"`)
	for _, a := range claudeAccounts() {
		st.used("claude", walkJSONL(filepath.Join(a.Dir, "projects"), monthStart, func(path string) {
			readNew(st, path, func(line []byte, _ *FileState) {
				// Tool results are the bulk of user lines; skip them before decoding.
				if !bytes.Contains(line, reply) && (!bytes.Contains(line, prompt) || bytes.Contains(line, []byte(`"toolUseResult"`))) {
					return
				}
				var l claudeLine
				if json.Unmarshal(line, &l) != nil || l.Timestamp.Before(monthStart) {
					return
				}
				if l.isPrompt() {
					if l.Timestamp.After(st.Prompted[a.Name]) {
						st.Prompted[a.Name] = l.Timestamp
					}
					return
				}
				if l.Type != "assistant" || l.Message.Usage == nil {
					return
				}
				// Streamed replies emit one line per block with growing output_tokens;
				// resumed sessions repeat lines. Bill only the positive delta per message.
				key := l.Message.ID + ":" + l.RequestID
				if l.Message.ID == "" && l.RequestID == "" {
					key = "ts:" + l.Timestamp.UTC().Format(time.RFC3339Nano)
				}
				cost := l.Message.Usage.cost(l.Message.Model)
				delta := cost - st.Billed[key]
				if delta <= 0 {
					return
				}
				st.Billed[key] = cost
				d := st.day(l.Timestamp)
				d.ClaudeCost += delta
				if d.ClaudeBy == nil {
					d.ClaudeBy = map[string]float64{}
				}
				d.ClaudeBy[a.Name] += delta
			})
		}))
	}
}

type codexLine struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Payload   struct {
		Type           string `json:"type"`
		Model          string `json:"model"`   // turn_context
		TurnID         string `json:"turn_id"` // turn_context
		ThreadSettings *struct {
			ServiceTier string `json:"service_tier"`
		} `json:"thread_settings"` // thread_settings_applied
		Info *struct {
			Total json.RawMessage `json:"total_token_usage"`
			Last  codexUsage      `json:"last_token_usage"`
		} `json:"info"`
		RateLimits *struct {
			Primary   *CodexWindow `json:"primary"`
			Secondary *CodexWindow `json:"secondary"`
		} `json:"rate_limits"`
	} `json:"payload"`
}

func scanCodex(st *State, monthStart time.Time) {
	if st.Seen == nil {
		st.Seen = map[string]bool{}
	}
	markers := [][]byte{[]byte(`"token_count"`), []byte(`"turn_context"`), []byte(`"thread_settings_applied"`)}
	root := filepath.Join(home, ".codex", "sessions")
	st.used("codex", walkJSONL(root, monthStart, func(path string) {
		readNew(st, path, func(line []byte, fstate *FileState) {
			if !slices.ContainsFunc(markers, func(m []byte) bool { return bytes.Contains(line, m) }) {
				return
			}
			var l codexLine
			if json.Unmarshal(line, &l) != nil {
				return
			}
			switch {
			case l.Type == "turn_context":
				fstate.Model, fstate.Turn = l.Payload.Model, l.Payload.TurnID
				return
			case l.Payload.ThreadSettings != nil:
				fstate.Priority = l.Payload.ThreadSettings.ServiceTier == "priority"
				return
			case l.Payload.Type != "token_count":
				return
			}
			if rl := l.Payload.RateLimits; rl != nil && rl.Primary != nil && l.Timestamp.After(st.Codex.SeenAt) {
				st.Codex = CodexQuota{
					UsedPercent:   rl.Primary.UsedPercent,
					WindowMinutes: rl.Primary.WindowMinutes,
					ResetsAt:      rl.Primary.ResetsAt,
					Secondary:     rl.Secondary,
					SeenAt:        l.Timestamp,
				}
			}
			info := l.Payload.Info
			// Zero-token events report context size, not a request.
			if info == nil || info.Last.Input+info.Last.Output == 0 || l.Timestamp.Before(monthStart) {
				return
			}
			// Repeats and forked sessions re-emit an event with the same turn and running total.
			total := bytes.TrimSpace(info.Total)
			key := "codex:" + fstate.Turn + ":" + string(total)
			if len(total) == 0 || bytes.Equal(total, []byte("null")) {
				key = "codex:" + l.Timestamp.UTC().Format(time.RFC3339Nano)
			}
			if st.Seen[key] {
				return
			}
			st.Seen[key] = true
			d := st.day(l.Timestamp)
			tokens, cost := info.Last.Input+info.Last.Output, info.Last.cost(fstate.Model, fstate.Priority)
			d.CodexTokens += tokens
			d.CodexCost += cost
			model := codexModel(fstate.Model)
			if model == "" {
				model = "unknown"
			}
			if d.CodexBy == nil {
				d.CodexBy = map[string]ModelUse{}
			}
			m := d.CodexBy[model]
			m.Tokens += tokens
			m.Cost += cost
			d.CodexBy[model] = m
		})
	}))
}

// fetchQuotas calls each usage API at most once per apiInterval, concurrently.
// A failed call, such as with an expired token, waits the full interval too.
func fetchQuotas(st *State) {
	type task struct {
		run   func()
		apply func()
	}
	var tasks []task
	if enabled("claude") {
		for _, a := range claudeAccounts() {
			q := st.Claude[a.Name]
			if !exists(a.Dir) || now.Sub(q.TriedAt) < apiInterval {
				continue
			}
			a, q := a, q
			var err error
			tasks = append(tasks, task{
				run: func() { err = fetchClaudeAPI(a.Dir, &q) },
				apply: func() {
					if err != nil {
						fmt.Fprintf(os.Stderr, "claude usage api (%s): %v\n", a.Name, err)
					}
					q.TriedAt = now
					st.Claude[a.Name] = q
				},
			})
		}
	}
	if enabled("codex") && codexInstalled() && now.Sub(st.Spend.TriedAt) >= apiInterval {
		q := st.Spend
		var err error
		tasks = append(tasks, task{
			run: func() { err = fetchCodexAPI(&q) },
			apply: func() {
				if err != nil {
					fmt.Fprintln(os.Stderr, "codex usage api:", err)
				}
				q.TriedAt = now
				st.Spend = q
			},
		})
	}
	if st.OpenCode && now.Sub(st.Budget.TriedAt) >= apiInterval {
		q := st.Budget
		var err error
		tasks = append(tasks, task{
			run: func() { err = fetchOpenCodeBudget(&q) },
			apply: func() {
				if err != nil {
					fmt.Fprintln(os.Stderr, "opencode usage api:", err)
				}
				q.TriedAt = now
				st.Budget = q
			},
		})
	}
	if enabled("agy") && agyInstalled() && now.Sub(st.Agy.TriedAt) >= apiInterval {
		q := st.Agy
		var err error
		tasks = append(tasks, task{
			run: func() { err = fetchAgyQuota(&q) },
			apply: func() {
				if err != nil {
					fmt.Fprintln(os.Stderr, "agy usage api:", err)
				}
				q.TriedAt = now
				st.Agy = q
			},
		})
	}
	var wg sync.WaitGroup
	for _, t := range tasks {
		wg.Add(1)
		go func(fn func()) {
			defer wg.Done()
			fn()
		}(t.run)
	}
	wg.Wait()
	for _, t := range tasks {
		t.apply()
	}
}

// getJSON decodes a GET response. Tokens go only in headers and are never logged.
func getJSON(url string, headers map[string]string, v any) error {
	return doJSON("GET", url, headers, v)
}

// postJSON sends an empty JSON object and decodes the response.
func postJSON(url string, headers map[string]string, v any) error {
	return doJSON("POST", url, headers, v)
}

func doJSON(method, url string, headers map[string]string, v any) error {
	var body io.Reader
	if method == "POST" {
		body = strings.NewReader("{}")
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "burnrate")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, val := range headers {
		req.Header.Set(k, val)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %s", resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

func fetchCodexAPI(q *CodexSpend) error {
	b, err := os.ReadFile(filepath.Join(home, ".codex", "auth.json"))
	if err != nil {
		return err
	}
	var auth struct {
		Tokens struct {
			AccessToken string `json:"access_token"`
			AccountID   string `json:"account_id"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(b, &auth); err != nil {
		return err
	}
	if auth.Tokens.AccessToken == "" {
		return fmt.Errorf("no token; run codex login")
	}
	var body struct {
		SpendControl struct {
			Limit *struct {
				Limit       float64 `json:"limit,string"`
				Used        float64 `json:"used,string"`
				UsedPercent float64 `json:"used_percent"`
				ResetAt     int64   `json:"reset_at"`
			} `json:"individual_limit"`
		} `json:"spend_control"`
	}
	err = getJSON(codexUsageURL, map[string]string{
		"Authorization":      "Bearer " + auth.Tokens.AccessToken,
		"ChatGPT-Account-Id": auth.Tokens.AccountID,
	}, &body)
	if err != nil {
		return err
	}
	*q = CodexSpend{FetchedAt: now}
	if l := body.SpendControl.Limit; l != nil {
		q.Used, q.Limit, q.Percent, q.ResetsAt = l.Used, l.Limit, l.UsedPercent, l.ResetAt
	}
	return nil
}

// claudeCredentials returns the OAuth credentials JSON of the Claude Code config dir.
// macOS keeps the default dir's in the login Keychain; Linux keeps them in a file.
// Other dirs on macOS fall back to the file.
func claudeCredentials(dir string) ([]byte, error) {
	if runtime.GOOS == "darwin" && dir == filepath.Join(home, ".claude") {
		out, err := exec.Command("/usr/bin/security", "find-generic-password", "-s", "Claude Code-credentials", "-w").Output()
		if err == nil {
			return out, nil
		}
	}
	return os.ReadFile(filepath.Join(dir, ".credentials.json"))
}

func fetchClaudeAPI(dir string, q *ClaudeQuota) error {
	b, err := claudeCredentials(dir)
	if err != nil {
		return err
	}
	var creds struct {
		OAuth struct {
			AccessToken      string `json:"accessToken"`
			ExpiresAt        int64  `json:"expiresAt"`
			SubscriptionType string `json:"subscriptionType"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(b, &creds); err != nil {
		return err
	}
	// Claude Code refreshes the token when it runs. We never refresh it ourselves.
	if creds.OAuth.AccessToken == "" || time.UnixMilli(creds.OAuth.ExpiresAt).Before(now) {
		return fmt.Errorf("no valid token; run claude once to refresh")
	}

	var body claudeUsageBody
	err = getJSON(claudeUsageURL, map[string]string{
		"Authorization":  "Bearer " + creds.OAuth.AccessToken,
		"anthropic-beta": "oauth-2025-04-20",
	}, &body)
	if err != nil {
		return err
	}
	if err := body.apply(q); err != nil {
		return err
	}
	q.Plan = creds.OAuth.SubscriptionType
	return nil
}

type claudeUsageBody struct {
	Limits []struct {
		Kind     string    `json:"kind"`
		Percent  float64   `json:"percent"`
		ResetsAt time.Time `json:"resets_at"`
		Scope    *struct {
			Model *struct {
				DisplayName string `json:"display_name"`
			} `json:"model"`
		} `json:"scope"`
	} `json:"limits"`
	Extra *struct {
		Enabled      *bool    `json:"is_enabled"`
		MonthlyLimit float64  `json:"monthly_limit"`
		UsedCredits  float64  `json:"used_credits"`
		Utilization  *float64 `json:"utilization"`
		Decimals     int      `json:"decimal_places"`
	} `json:"extra_usage"`
}

func (b claudeUsageBody) apply(q *ClaudeQuota) error {
	if len(b.Limits) == 0 && b.Extra == nil {
		return fmt.Errorf("no limits or extra_usage in response")
	}
	*q = ClaudeQuota{FetchedAt: now}
	for _, l := range b.Limits {
		name := l.Kind
		switch {
		case l.Kind == "session":
			name = "Session"
		case l.Kind == "weekly_all":
			name = "Weekly"
		case l.Scope != nil && l.Scope.Model != nil && l.Scope.Model.DisplayName != "":
			name = "Weekly (" + l.Scope.Model.DisplayName + ")"
		}
		q.Limits = append(q.Limits, PlanLimit{Kind: l.Kind, Name: name, Percent: l.Percent, ResetsAt: l.ResetsAt})
	}
	// Credits that are off, for example out of credits, cover nothing; leave them at 0.
	if x := b.Extra; x != nil && (x.Enabled == nil || *x.Enabled) {
		div := 1.0
		for range x.Decimals {
			div *= 10
		}
		q.Used, q.Limit = x.UsedCredits/div, x.MonthlyLimit/div
		switch {
		case x.Utilization != nil:
			q.Percent = *x.Utilization
		case q.Limit > 0:
			q.Percent = 100 * q.Used / q.Limit
		}
	}
	return nil
}
