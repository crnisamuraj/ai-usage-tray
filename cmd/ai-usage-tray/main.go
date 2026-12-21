package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/crnisamuraj/ai-usage-tray/internal/config"
	"github.com/crnisamuraj/ai-usage-tray/internal/provider"
	"github.com/crnisamuraj/ai-usage-tray/internal/sni"
)

var (
	version                  = "v0.1.0-dev"
	stdoutWriter   io.Writer = os.Stdout
	allProvidersFn           = provider.All
	providerByIDFn           = provider.ByID
)

type statusRecord struct {
	ID        string                `json:"id"`
	Name      string                `json:"name"`
	State     string                `json:"state"`
	Limits    []provider.UsageLimit `json:"limits"`
	Timestamp *time.Time            `json:"timestamp,omitempty"`
	Error     string                `json:"error,omitempty"`
}

type waybarOutput struct {
	Text       string `json:"text"`
	Tooltip    string `json:"tooltip"`
	Percentage int    `json:"percentage"`
	Class      string `json:"class"`
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		return runTray()
	}

	switch args[0] {
	case "tray":
		fs := flag.NewFlagSet("tray", flag.ContinueOnError)
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		return runTray()
	case "status":
		return runStatus(args[1:])
	case "config":
		return runConfig(args[1:])
	case "autostart":
		return runAutostart(args[1:])
	case "version", "-v", "--version":
		fmt.Fprintf(stdoutWriter, "ai-usage-tray %s\n", version)
		return 0
	case "help", "-h", "--help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", args[0])
		printUsage()
		return 2
	}
}

func printUsage() {
	fmt.Print(`ai-usage-tray — AI coding provider usage limits monitor

Usage:
  ai-usage-tray [tray]
  ai-usage-tray status [--json | --waybar] [--provider <id>]
  ai-usage-tray config path
  ai-usage-tray autostart <enable | disable | status>
  ai-usage-tray version

Subcommands:
  tray       Start the Wayland/X11 system tray daemon (default)
  status     Fetch provider usage limits and print to stdout (no D-Bus required)
  config     Manage configuration file (path)
  autostart  Manage XDG autostart desktop entry (enable, disable, status)
  version    Print version information
`)
}

func runConfig(args []string) int {
	if len(args) == 1 && args[0] == "path" {
		p, err := config.ConfigPath()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdoutWriter, p)
		return 0
	}
	fmt.Fprintln(os.Stderr, "usage: ai-usage-tray config path")
	return 2
}

func runAutostart(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: ai-usage-tray autostart <enable | disable | status>")
		return 2
	}
	desktopPath, err := config.AutostartPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}

	switch args[0] {
	case "enable":
		if err := config.SetAutostart(true); err != nil {
			fmt.Fprintf(os.Stderr, "error: enable autostart: %v\n", err)
			return 1
		}
		cfg, err := config.Load()
		if err == nil {
			cfg.Autostart = true
			if saveErr := config.Save(cfg); saveErr != nil {
				fmt.Fprintf(os.Stderr, "warning: could not update config: %v\n", saveErr)
			}
		}
		execPath, _ := config.ResolveExecPath(os.Getenv, os.Executable)
		fmt.Fprintf(stdoutWriter, "Autostart enabled: %s (exec: %s)\n", desktopPath, execPath)
		return 0

	case "disable":
		if err := config.SetAutostart(false); err != nil {
			fmt.Fprintf(os.Stderr, "error: disable autostart: %v\n", err)
			return 1
		}
		cfg, err := config.Load()
		if err == nil {
			cfg.Autostart = false
			if saveErr := config.Save(cfg); saveErr != nil {
				fmt.Fprintf(os.Stderr, "warning: could not update config: %v\n", saveErr)
			}
		}
		fmt.Fprintf(stdoutWriter, "Autostart disabled: %s\n", desktopPath)
		return 0

	case "status":
		if config.IsAutostartEnabledAt(desktopPath) {
			fmt.Fprintf(stdoutWriter, "enabled (%s)\n", desktopPath)
		} else {
			fmt.Fprintf(stdoutWriter, "disabled (%s)\n", desktopPath)
		}
		return 0

	default:
		fmt.Fprintln(os.Stderr, "usage: ai-usage-tray autostart <enable | disable | status>")
		return 2
	}
}

func runTray() int {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := sni.RunTray(ctx, version, logger); err != nil {
		if errors.Is(err, sni.ErrAlreadyRunning) {
			fmt.Fprintln(os.Stderr, err.Error())
			return 0
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func runStatus(args []string) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "output machine-readable JSON")
	waybarOut := fs.Bool("waybar", false, "output Waybar custom module JSON")
	provID := fs.String("provider", "", "query a single provider (codex, antigravity, gemini, claude, copilot, openrouter)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *jsonOut && *waybarOut {
		fmt.Fprintln(os.Stderr, "error: --json and --waybar are mutually exclusive")
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		cfg = config.DefaultConfig()
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	var targets []provider.Provider
	singleMode := strings.TrimSpace(*provID) != ""
	if singleMode {
		p, ok := providerByIDFn(*provID)
		if !ok {
			fmt.Fprintf(os.Stderr, "error: unknown provider %q (expected one of: %s)\n", *provID, strings.Join(provider.Order, ", "))
			return 2
		}
		targets = []provider.Provider{p}
	} else if *waybarOut {
		targetID := cfg.SelectedProvider
		p, ok := providerByIDFn(targetID)
		if !ok {
			all := allProvidersFn()
			if len(all) > 0 {
				p = all[0]
			}
		}
		if p != nil {
			targets = []provider.Provider{p}
		}
	} else {
		for _, p := range allProvidersFn() {
			if cfg.IsProviderEnabled(p.ID()) {
				targets = append(targets, p)
			}
		}
	}

	records := fetchAll(ctx, targets)

	switch {
	case *waybarOut:
		rec := waybarOutput{Text: "?", Tooltip: "No provider configured", Class: "error"}
		if len(records) > 0 {
			rec = toWaybar(records[0])
		}
		enc := json.NewEncoder(stdoutWriter)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(rec); err != nil {
			fmt.Fprintf(os.Stderr, "error: encode waybar JSON: %v\n", err)
			return 1
		}
	case *jsonOut:
		enc := json.NewEncoder(stdoutWriter)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		var payload any = records
		if singleMode && len(records) == 1 {
			payload = records[0]
		}
		if err := enc.Encode(payload); err != nil {
			fmt.Fprintf(os.Stderr, "error: encode JSON: %v\n", err)
			return 1
		}
	default:
		writeStatusText(stdoutWriter, records)
	}
	return 0
}

func fetchAll(ctx context.Context, providers []provider.Provider) []statusRecord {
	records := make([]statusRecord, len(providers))
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Add(1)
		go func(idx int, p provider.Provider) {
			defer wg.Done()
			snap, err := p.Refresh(ctx)
			rec := statusRecord{
				ID:     p.ID(),
				Name:   p.Name(),
				Limits: snap.Limits,
			}
			if rec.Limits == nil {
				rec.Limits = []provider.UsageLimit{}
			}
			if err != nil {
				rec.State = provider.StateError.String()
				rec.Error = err.Error()
			} else {
				rec.State = provider.StateActive.String()
				if !snap.Timestamp.IsZero() {
					ts := snap.Timestamp
					rec.Timestamp = &ts
				}
			}
			records[idx] = rec
		}(i, p)
	}
	wg.Wait()
	return records
}

func toWaybar(rec statusRecord) waybarOutput {
	if rec.State == provider.StateError.String() {
		return waybarOutput{
			Text:       "err",
			Tooltip:    fmt.Sprintf("%s\nUnavailable: %s", rec.Name, rec.Error),
			Percentage: 0,
			Class:      "error",
		}
	}
	if len(rec.Limits) == 0 {
		return waybarOutput{
			Text:       "--",
			Tooltip:    fmt.Sprintf("%s\nNo usage data", rec.Name),
			Percentage: 0,
			Class:      "normal",
		}
	}

	pct := int(math.Round(rec.Limits[0].Percent()))
	class := "normal"
	switch {
	case pct >= 90:
		class = "critical"
	case pct >= 70:
		class = "warning"
	}

	lines := make([]string, 0, len(rec.Limits)+1)
	lines = append(lines, rec.Name)
	for _, lim := range rec.Limits {
		line := fmt.Sprintf("%s: %.1f%%", lim.Label, lim.Percent())
		if lim.ResetDescription != "" {
			line += fmt.Sprintf(" (%s)", lim.ResetDescription)
		}
		lines = append(lines, line)
	}

	return waybarOutput{
		Text:       fmt.Sprintf("%d%%", pct),
		Tooltip:    strings.Join(lines, "\n"),
		Percentage: pct,
		Class:      class,
	}
}

func printStatusText(records []statusRecord) {
	writeStatusText(os.Stdout, records)
}

func writeStatusText(w io.Writer, records []statusRecord) {
	if len(records) == 0 {
		fmt.Fprintln(w, "No enabled providers.")
		return
	}
	for i, rec := range records {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s [%s]\n", rec.Name, rec.State)
		if rec.State == provider.StateError.String() {
			fmt.Fprintf(w, "  Unavailable: %s\n", rec.Error)
			continue
		}
		if len(rec.Limits) == 0 {
			fmt.Fprintln(w, "  No usage data")
			continue
		}
		for _, lim := range rec.Limits {
			line := fmt.Sprintf("  %-20s %5.1f%%", lim.Label+":", lim.Percent())
			if lim.ResetDescription != "" {
				line += "  (" + lim.ResetDescription + ")"
			}
			fmt.Fprintln(w, line)
		}
	}
}
