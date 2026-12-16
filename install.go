package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
)

//go:embed contrib/linux/burnrate.service contrib/linux/burnrate.timer contrib/macos/BurnrateBar.swift contrib/macos/burnrate.plist
//go:embed contrib/plasma/org.goromlagche.burnrate/metadata.json contrib/plasma/org.goromlagche.burnrate/contents/ui/main.qml
var contrib embed.FS

var (
	unitDir  = filepath.Join(home, ".config", "systemd", "user")
	appDir   = filepath.Join(home, "Library", "Application Support", "burnrate")
	agent    = filepath.Join(home, "Library", "LaunchAgents", "burnrate.plist")
	launchID = fmt.Sprintf("gui/%d", os.Getuid())
	// The KDE Plasma widget, installed for this user only (as kpackagetool6 -i does).
	plasmoidID  = "org.goromlagche.burnrate"
	plasmoidDir = filepath.Join(home, ".local", "share", "plasma", "plasmoids", plasmoidID)
)

// hasPlasma reports whether KDE Plasma is installed, so install can add its widget.
func hasPlasma() bool {
	_, err := exec.LookPath("plasmashell")
	return err == nil || strings.Contains(os.Getenv("XDG_CURRENT_DESKTOP"), "KDE")
}

// installPlasmoid writes the Plasma widget, pointed at this binary.
func installPlasmoid(bin string) error {
	src := "contrib/plasma/" + plasmoidID + "/"
	quoted := qmlShellQuote(bin)
	for _, f := range []string{"metadata.json", "contents/ui/main.qml"} {
		if err := writeTemplate(src+f, filepath.Join(plasmoidDir, f), "@BIN@", quoted); err != nil {
			return err
		}
	}
	return nil
}

// systemdQuote escapes a path for a double-quoted systemd ExecStart value.
func systemdQuote(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(s)
}

// qmlShellQuote escapes a path embedded inside "'@BIN@' ..." in QML.
func qmlShellQuote(s string) string {
	sh := strings.ReplaceAll(s, "'", `'\''`)
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(sh)
}

// install runs burnrate every 15 seconds: a systemd user timer on Linux, a menu
// bar app started at login on macOS. Both point at this binary.
func install() error {
	bin, err := os.Executable()
	if err == nil {
		bin, err = filepath.EvalSymlinks(bin)
	}
	if err != nil {
		return err
	}
	switch runtime.GOOS {
	case "linux":
		for _, name := range []string{"burnrate.service", "burnrate.timer"} {
			if err := writeTemplate("contrib/linux/"+name, filepath.Join(unitDir, name), "@BIN@", systemdQuote(bin)); err != nil {
				return err
			}
		}
		if err := run("systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		if err := run("systemctl", "--user", "enable", "--now", "burnrate.timer"); err != nil {
			return err
		}
		if hasPlasma() {
			if err := installPlasmoid(bin); err != nil {
				return err
			}
			fmt.Println("KDE Plasma: right-click the panel, choose Add Widgets, and add \"burnrate\".")
		}
		return nil
	case "darwin":
		src, bar := filepath.Join(appDir, "BurnrateBar.swift"), filepath.Join(appDir, "burnrate-bar")
		if err := writeTemplate("contrib/macos/BurnrateBar.swift", src); err != nil {
			return err
		}
		if err := run("swiftc", "-O", src, "-o", bar); err != nil {
			return fmt.Errorf("%w (install Xcode Command Line Tools: xcode-select --install)", err)
		}
		if err := writeTemplate("contrib/macos/burnrate.plist", agent, "@BAR@", pangoEscape(bar), "@BIN@", pangoEscape(bin)); err != nil {
			return err
		}
		_ = exec.Command("launchctl", "bootout", launchID, agent).Run()
		return run("launchctl", "bootstrap", launchID, agent)
	}
	return fmt.Errorf("install supports Linux and macOS, not %s", runtime.GOOS)
}

func uninstall() error {
	switch runtime.GOOS {
	case "linux":
		_ = run("systemctl", "--user", "disable", "--now", "burnrate.timer")
		os.Remove(filepath.Join(unitDir, "burnrate.service"))
		os.Remove(filepath.Join(unitDir, "burnrate.timer"))
		os.RemoveAll(plasmoidDir)
		return run("systemctl", "--user", "daemon-reload")
	case "darwin":
		_ = run("launchctl", "bootout", launchID, agent)
		os.Remove(agent)
		return os.RemoveAll(appDir)
	}
	return fmt.Errorf("uninstall supports Linux and macOS, not %s", runtime.GOOS)
}

// writeTemplate writes an embedded file with placeholders replaced. It removes
// the old file first, so it never writes through a symlink.
func writeTemplate(name, dst string, replace ...string) error {
	b, err := contrib.ReadFile(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	os.Remove(dst)
	return os.WriteFile(dst, []byte(strings.NewReplacer(replace...).Replace(string(b))), 0o644)
}

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

const usage = "usage: burnrate [--json] [--menubar] [--text] [--version] | install | uninstall | version"

// subcommand runs install, uninstall or version, and exits on anything else.
func subcommand(name string) {
	var err error
	switch name {
	case "install":
		if err = install(); err == nil {
			err = check()
		}
	case "uninstall":
		err = uninstall()
	case "version":
		fmt.Println(version())
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, name+":", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// buildVersion is set by release builds (GoReleaser ldflags).
var buildVersion string

// version reports the release version, the module version, or the commit for a local build.
func version() string {
	if buildVersion != "" {
		return buildVersion
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value[:min(len(s.Value), 7)]
		}
	}
	return "devel"
}

// check runs burnrate once so a broken install shows up now, not in the menu bar.
func check() error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	out, err := exec.Command(bin, "--menubar").Output()
	var items []menubarItem
	if err == nil {
		err = json.Unmarshal(out, &items)
	}
	if err != nil {
		return fmt.Errorf("installed, but a test run failed: %w", err)
	}
	fmt.Println("installed:")
	for _, it := range items {
		fmt.Println(" ", strings.Join(strings.Fields(it.Title), " "))
	}
	if hint := accountsHint(); hint != "" {
		fmt.Print(hint)
	}
	return nil
}

// accountsHint suggests claude_accounts when it finds several Claude Code
// config dirs that the config does not list yet.
func accountsHint() string {
	dirs := claudeDirs()
	if len(dirs) < 2 || len(cfg.ClaudeAccounts) > 0 {
		return ""
	}
	var accounts []claudeAccount
	for _, d := range dirs {
		short := d
		if rest, ok := strings.CutPrefix(d, home+string(filepath.Separator)); ok {
			short = "~/" + rest
		}
		accounts = append(accounts, claudeAccount{Name: accountName(d), Dir: short})
	}
	b, _ := json.MarshalIndent(map[string]any{"claude_accounts": accounts}, "", "  ")
	return fmt.Sprintf("\nFound %d Claude Code config dirs, one per account. To show them all, add this to\n"+
		"~/.config/burnrate/config.json, with names of your choice:\n\n%s\n", len(dirs), b)
}
