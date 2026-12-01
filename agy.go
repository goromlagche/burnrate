package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// agy is the Antigravity CLI. burnrate shows its quota only: agy keeps token
// counts in an undocumented binary format, and Gemini models have no API list
// price here.

// agyQuota is the fullest quota of each model group, such as Gemini.
type agyQuota struct {
	Groups    []agyGroup `json:"groups"`
	FetchedAt time.Time  `json:"fetched_at"`
	TriedAt   time.Time  `json:"tried_at"` // last fetch, failed or not
}

type agyGroup struct {
	Name     string    `json:"name"`
	Percent  float64   `json:"percent"` // used
	ResetsAt time.Time `json:"resets_at"`
}

func agyDir() string { return filepath.Join(home, ".gemini", "antigravity-cli") }

// agyInstalled reports whether agy has signed in on this machine.
func agyInstalled() bool {
	_, err := os.Stat(filepath.Join(agyDir(), "antigravity-oauth-token"))
	return err == nil
}

// The endpoint that agy's own quota display uses. It answers only a client
// that names itself antigravity.
var agyQuotaURL = "https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuota"

func fetchAgyQuota(q *agyQuota) error {
	b, err := os.ReadFile(filepath.Join(agyDir(), "antigravity-oauth-token"))
	if err != nil {
		return err
	}
	var tok struct {
		Token struct {
			AccessToken string    `json:"access_token"`
			Expiry      time.Time `json:"expiry"`
		} `json:"token"`
	}
	if err := json.Unmarshal(b, &tok); err != nil {
		return err
	}
	// agy refreshes the token when it runs. We never refresh it ourselves.
	if tok.Token.AccessToken == "" || tok.Token.Expiry.Before(now) {
		return fmt.Errorf("no valid token; run agy once to refresh")
	}
	var body agyQuotaBody
	err = postJSON(agyQuotaURL, map[string]string{
		"Authorization": "Bearer " + tok.Token.AccessToken,
		"User-Agent":    "burnrate (antigravity)",
	}, &body)
	if err != nil {
		return err
	}
	// No model quotas means the response changed shape. Keep the old numbers,
	// so the module goes grey instead of showing a fresh 0%.
	groups := body.groups()
	if len(groups) == 0 {
		return fmt.Errorf("no model quotas in response")
	}
	*q = agyQuota{Groups: groups, FetchedAt: now}
	return nil
}

type agyQuotaBody struct {
	Buckets []struct {
		ModelID           string    `json:"modelId"`
		RemainingFraction *float64  `json:"remainingFraction"`
		ResetTime         time.Time `json:"resetTime"`
	} `json:"buckets"`
}

// groups folds the per-model buckets into the groups that share a limit:
// Gemini, and Claude and GPT. Tab completion models are left out.
func (b agyQuotaBody) groups() []agyGroup {
	byName := map[string]*agyGroup{}
	for _, k := range b.Buckets {
		if k.RemainingFraction == nil || strings.HasPrefix(k.ModelID, "tab_") {
			continue
		}
		name := "Claude and GPT"
		if strings.HasPrefix(k.ModelID, "gemini") {
			name = "Gemini"
		}
		used := (1 - *k.RemainingFraction) * 100
		g := byName[name]
		if g == nil {
			g = &agyGroup{Name: name, Percent: -1}
			byName[name] = g
		}
		if used > g.Percent {
			g.Percent, g.ResetsAt = used, k.ResetTime
		}
	}
	var out []agyGroup
	for _, g := range byName {
		out = append(out, *g)
	}
	slices.SortFunc(out, func(a, b agyGroup) int { return strings.Compare(b.Name, a.Name) }) // Gemini first
	return out
}

// agyReport shows each group you used on the bar, and every group in the
// tooltip. A group is used when its quota is above 0%: the quota refills on a
// 5-hour window, so that is use in the last 5 hours. With no group used, the
// bar shows Gemini at 0%. Gemini needs no tag next to the spark; with another
// group on the bar, each gets one: "G 21% 4h  C 5% 3h".
func agyReport(st *State) report {
	r := report{Name: "agy", Basis: "quota only", NoCost: true, Glyph: "\uf51b", GlyphFG: fgGemini, Tint: fgGemini, PNG: pngAgy} // oct-sparkle_fill, the Gemini spark
	q := st.Agy
	if len(q.Groups) == 0 {
		return r
	}
	stale := time.Since(q.FetchedAt) > apiStale
	for _, g := range q.Groups {
		p := current(g.Percent, g.ResetsAt)
		r.Notes = append(r.Notes, limitNote(g.Name, p, g.ResetsAt, sessionWindow))
		if p > 0 {
			r.Quotas = append(r.Quotas, quota{Tag: g.Name[:1], Percent: p, ResetsAt: g.ResetsAt, Window: sessionWindow, Stale: stale})
		}
	}
	if len(r.Quotas) == 0 {
		g := q.Groups[0] // Gemini, sorted first
		r.Quotas = []quota{{Percent: 0, ResetsAt: g.ResetsAt, Window: sessionWindow, Stale: stale}}
	}
	if len(r.Quotas) == 1 && r.Quotas[0].Tag == "G" {
		r.Quotas[0].Tag = ""
	}
	r.Notes = append(r.Notes, "Updated "+q.FetchedAt.Local().Format("15:04"))
	return r
}

// agyLastUsed is the newest write to agy's conversation databases.
func agyLastUsed() (newest time.Time) {
	entries, _ := os.ReadDir(filepath.Join(agyDir(), "conversations"))
	for _, e := range entries {
		if info, err := e.Info(); err == nil {
			newest = later(newest, info.ModTime())
		}
	}
	return newest
}
