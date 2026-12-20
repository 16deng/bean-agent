package profile

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// DoctorCLI describes one detected Agent CLI for `bean doctor`.
type DoctorCLI struct {
	Name      string
	Path      string
	Version   string
	Signals   string
	Installed bool
}

// DoctorReport is the complete local health/diagnostics snapshot.
type DoctorReport struct {
	ProfilePath string
	BrainDir    string
	InTmux      bool
	PrefixKey   string
	CLIs        []DoctorCLI
}

// Doctor probes local CLI availability and versions with a strict 2s timeout.
func Doctor(p Profile, profilePath string) (DoctorReport, error) {
	report := DoctorReport{ProfilePath: profilePath, InTmux: os.Getenv("TMUX") != ""}
	_, report.PrefixKey = ResolvePrefixKey(p, report.InTmux)
	brain, err := p.BrainDir()
	if err != nil {
		return DoctorReport{}, err
	}
	report.BrainDir = brain

	found := make(map[string]string)
	for _, cli := range discoverLocalCLIs() {
		if cli.id == "" || cli.id == "shell" {
			continue
		}
		if cli.path != "" {
			found[cli.id] = cli.path
		}
	}
	order := []string{"claude", "codex"}
	seen := map[string]bool{"claude": true, "codex": true}
	for _, cli := range discoverLocalCLIs() {
		if cli.id == "" || cli.id == "shell" || seen[cli.id] {
			continue
		}
		seen[cli.id] = true
		order = append(order, cli.id)
	}
	for _, name := range order {
		path := found[name]
		row := DoctorCLI{Name: name, Path: "-", Version: "-", Signals: signalSourceFor(name)}
		if path != "" {
			row.Path = path
			row.Installed = true
			row.Version = probeVersion(path)
		}
		report.CLIs = append(report.CLIs, row)
	}
	return report, nil
}

type discoveredCLI struct {
	id   string
	path string
}

// discoverLocalCLIs probes the built-in harness commands on PATH without
// depending on the mux terminal package (keeps profile import-cycle free).
func discoverLocalCLIs() []discoveredCLI {
	specs := []struct{ id, command string }{
		{"claude", "claude"},
		{"codex", "codex"},
		{"agy", "agy"},
		{"codebuddy", "codebuddy"},
		{"opencode", "opencode"},
		{"gemini", "gemini"},
		{"pi", "pi"},
		{"aider", "aider"},
	}
	out := make([]discoveredCLI, 0, len(specs))
	for _, s := range specs {
		if p, err := exec.LookPath(s.command); err == nil && p != "" {
			out = append(out, discoveredCLI{id: s.id, path: p})
		}
	}
	return out
}

func signalSourceFor(name string) string {
	switch strings.ToLower(name) {
	case "claude":
		return "hook+pty"
	case "codex":
		return "pty"
	case "agy", "codebuddy", "opencode", "gemini", "pi", "aider":
		return "pty"
	default:
		return "unknown"
	}
}

func probeVersion(path string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil || err != nil && len(out) == 0 {
		return "unknown"
	}
	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if line == "" {
		return "unknown"
	}
	if len(line) > 120 {
		line = line[:120]
	}
	return line
}

// RenderDoctor formats the report as a stable column table.
func RenderDoctor(report DoctorReport) string {
	var b strings.Builder
	prefix := report.PrefixKey + " (default)"
	if report.PrefixKey == "ctrl+a" && report.InTmux {
		prefix = "ctrl+a (自动避让 $TMUX)"
	}
	fmt.Fprintf(&b, "Profile: %s\n", report.ProfilePath)
	fmt.Fprintf(&b, "Prefix:  %s\n", prefix)
	fmt.Fprintf(&b, "%-8s  %-28s  %-24s  %-10s  %s\n", "CLI 名称", "路径", "版本", "状态信号源", "中央记忆目录")
	fmt.Fprintf(&b, "%s  %s  %s  %s  %s\n", strings.Repeat("-", 8), strings.Repeat("-", 28), strings.Repeat("-", 24), strings.Repeat("-", 10), strings.Repeat("-", 20))
	for _, row := range report.CLIs {
		version := row.Version
		if len(version) > 24 {
			version = version[:24]
		}
		path := row.Path
		if len(path) > 28 && len(path) > 3 {
			path = "..." + path[len(path)-25:]
		}
		fmt.Fprintf(&b, "%-8s  %-28s  %-24s  %-10s  %s\n", row.Name, path, version, row.Signals, report.BrainDir)
	}
	return b.String()
}
