# ai-usage-tray

A Wayland-first, cross-desktop Linux system tray daemon and CLI that tracks AI coding provider usage limits (Codex, Antigravity, Gemini, Claude, Copilot, OpenRouter) with zero Qt, GTK, or CGO dependencies.

## Features

- **Single static binary (`CGO_ENABLED=0`)** speaking `org.kde.StatusNotifierItem` and `com.canonical.dbusmenu` directly over D-Bus (`github.com/godbus/dbus/v5`).
- **Crisp HiDPI tray icons** rendered in pure Go at `22`, `32`, `48`, and `64` px (big-endian ARGB32 pill bars) with automatic light/dark panel detection via `org.freedesktop.portal.Settings`.
- **Resilient daily-driver daemon** — listens to `NameOwnerChanged` for `org.kde.StatusNotifierWatcher`, refreshes after wake-from-sleep (`org.freedesktop.login1`), hot-reloads `config.toml` without clobbering manual edits, and applies per-provider backoff on HTTP `429` or repeated errors.
- **Headless CLI modes** (`status`, `status --json`, `status --waybar`) requiring zero D-Bus.
- **Single-instance lock** via session D-Bus well-known name (`io.github.crnisamuraj.AiUsageTray`).
- **Desktop threshold notifications** via `org.freedesktop.Notifications` (zero extra dependencies) when usage crosses configurable percentages (default `80%` / `95%`), deduplicated per reset window.

## Desktop & Wayland Compatibility

| Desktop / Compositor | Support |
|---|---|
| KDE Plasma 6 (Wayland / X11) | Native (`StatusNotifierWatcher`) |
| Hyprland, Sway, Niri, River, Labwc | Native via Waybar, AGS, Quickshell, or sfwbar (`tray` or `status --waybar`) |
| COSMIC | Native |
| XFCE, Cinnamon, MATE, LXQt, Budgie | Native |
| GNOME | Requires the *AppIndicator and KStatusNotifierItem Support* extension |

## Installation

### AppImage (Recommended)

AppImages are packaged with [`uruntime`](https://github.com/VHSgunzo/uruntime) (SquashFS + FUSE3 + automatic user-namespace and extract-and-run fallbacks), so they run out of the box on immutable and modern distributions — including Fedora Silverblue/Kinoite, Bazzite, SteamOS, openSUSE Aeon/Kalpa, and NixOS — with no `libfuse2` dependency.

1. Download `ai-usage-tray-<version>-x86_64.AppImage` (or `aarch64`) from [GitHub Releases](https://github.com/crnisamuraj/ai-usage-tray/releases).
2. Make it executable and run it:
   ```bash
   chmod +x ai-usage-tray-*.AppImage
   ./ai-usage-tray-*.AppImage
   ```
3. *(Optional)* Integrate with **[Gear Lever](https://flathub.org/apps/it.mijorus.gearlever)** for desktop menu integration and automatic updates (AppImages embed `gh-releases-zsync` update info and ship with matching `.zsync` files on GitHub Releases).
4. On environments without FUSE, run with `--appimage-extract-and-run`:
   ```bash
   ./ai-usage-tray-*.AppImage --appimage-extract-and-run
   ```

### Static Binaries

1. Download `ai-usage-tray-<version>-linux-amd64` (or `linux-arm64`) and `SHA256SUMS.txt` from [GitHub Releases](https://github.com/crnisamuraj/ai-usage-tray/releases).
2. Verify and install:
   ```bash
   sha256sum -c SHA256SUMS.txt --ignore-missing
   install -m 0755 ai-usage-tray-*-linux-amd64 ~/.local/bin/ai-usage-tray
   ```

### Building from Source

```bash
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=v0.1.0" -o ai-usage-tray ./cmd/ai-usage-tray

# Build a local AppImage (requires squashfs-tools and curl)
VERSION=v0.1.0 ARCH=x86_64 ./packaging/appimage/build.sh
```

## CLI Usage

```bash
# Start the system tray daemon (default)
ai-usage-tray
ai-usage-tray tray

# Check usage from the terminal (no D-Bus required)
ai-usage-tray status
ai-usage-tray status --json
ai-usage-tray status --provider codex --json
ai-usage-tray status --waybar

# Manage config & autostart
ai-usage-tray config path
ai-usage-tray autostart enable
ai-usage-tray autostart disable
ai-usage-tray autostart status

# Print version
ai-usage-tray version
```

### Waybar Custom Module Example

```jsonc
"custom/ai-usage": {
  "exec": "ai-usage-tray status --waybar",
  "return-type": "json",
  "interval": 60,
  "tooltip": true,
  "format": "AI {text}"
}
```

The emitted `class` field maps cleanly for Waybar CSS styling:
- `normal` (`< 70%`)
- `warning` (`70–89%`)
- `critical` (`>= 90%`)
- `error` (provider unavailable)

## Configuration

Stored at `$XDG_CONFIG_HOME/ai-usage-tray/config.toml` (typically `~/.config/ai-usage-tray/config.toml`):

```toml
selected_provider = "codex"
refresh_interval = "5m"          # "manual", "1m", "3m", "5m", "10m", "15m" (or Go duration)
icon_theme = "auto"              # "auto", "light", "dark"
autostart = false
notifications = true
notify_thresholds = [80, 95]
enabled_providers = ["codex", "antigravity", "gemini", "claude", "copilot", "openrouter"]
```

## Providers & Auth Notes

- **Codex** (`codex app-server`): Uses your installed `codex` CLI (`-s read-only -a never`).
- **Antigravity** (`agy usage --json`): Uses your installed `agy` CLI.
- **Gemini** (`~/.gemini/oauth_creds.json`): Reads the existing access token without embedding Google's OAuth client secret. To enable automatic token refresh when expired, optionally set `AI_USAGE_TRAY_GEMINI_CLIENT_ID` and `AI_USAGE_TRAY_GEMINI_CLIENT_SECRET`; otherwise re-authenticate with the Gemini CLI or use the Antigravity (`agy`) provider.
- **Claude** (`claude`): Queries Anthropic's OAuth usage API (`~/.claude/.credentials.json` → `GET /api/oauth/usage`) first for instant, zero-PTY results when a valid token is available; falls back cleanly to `claude auth status --json` and PTY `/status` scraping in a dedicated workdir (`~/.local/share/ai-usage-tray/claude-workdir`). Guards against Claude Code's `agents` view so stray background sessions are never spawned.
- **Copilot** (`copilot`): Queries `GET https://api.github.com/copilot_internal/user` for monthly quota snapshots (`Premium`, `Chat`, `Completions`), automatically skipping unmetered or unlimited buckets. Token lookup order: `AI_USAGE_TRAY_COPILOT_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`, `~/.config/github-copilot/{apps,hosts}.json`, then `gh auth token`.
- **OpenRouter** (`openrouter`): Queries `GET https://openrouter.ai/api/v1/key` (plus best-effort `GET /api/v1/credits` when using an admin/management key). Key lookup order: `AI_USAGE_TRAY_OPENROUTER_API_KEY`, `OPENROUTER_API_KEY`, then `~/.config/ai-usage-tray/openrouter.key`.

## Autostart

Enabling **Run at Startup** in the tray menu writes `$XDG_CONFIG_HOME/autostart/ai-usage-tray.desktop` and automatically prefers `$APPIMAGE` when running from an AppImage.

### wlroots / Compositor Alternatives

- **Hyprland:** `exec-once = ai-usage-tray`
- **Sway:** `exec ai-usage-tray`
- **`systemd --user`** (`~/.config/systemd/user/ai-usage-tray.service`):
  ```ini
  [Unit]
  Description=AI Usage Tray
  After=graphical-session.target

  [Service]
  ExecStart=%h/.local/bin/ai-usage-tray
  Restart=on-failure

  [Install]
  WantedBy=graphical-session.target
  ```

## Credits

Inspired by:
- [steipete/CodexBar](https://github.com/steipete/CodexBar) — original macOS concept
- [rursache/KDECodexBar](https://github.com/rursache/KDECodexBar) — original Linux/KDE port and inspiration

## License

MIT — see [LICENSE](LICENSE).
