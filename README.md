# ai-usage-tray

A Wayland-first, cross-desktop Linux system tray daemon and CLI that tracks AI coding provider usage limits (Codex, Antigravity, Gemini, Claude) with zero Qt/GTK/CGO dependencies.

## Features

- Pure-Go (`CGO_ENABLED=0`) static binary using `org.kde.StatusNotifierItem` + `com.canonical.dbusmenu` directly over D-Bus (`github.com/godbus/dbus/v5`).
- Crisp multi-size (`22`, `32`, `48`, `64` px) ARGB32 pill-bar tray icons with automatic light/dark panel detection via `org.freedesktop.portal.Settings`.
- Automatic re-registration when `org.kde.StatusNotifierWatcher` starts or restarts (`plasmashell --replace`, Waybar reload, panel restarts).
- Headless CLI modes (`status`, `status --json`, `status --waybar`) with zero D-Bus requirement.
- Single-instance lock via session D-Bus well-known name (`io.github.crnisamuraj.AiUsageTray`).

## Build

```bash
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=v0.1.0" -o ai-usage-tray ./cmd/ai-usage-tray
```

## CLI Usage

```bash
# Start the system tray daemon (default)
./ai-usage-tray
./ai-usage-tray tray

# Check usage from the terminal (no D-Bus required)
./ai-usage-tray status
./ai-usage-tray status --json
./ai-usage-tray status --provider codex --json
./ai-usage-tray status --waybar

# Print version
./ai-usage-tray version
```

## Configuration

Stored at `$XDG_CONFIG_HOME/ai-usage-tray/config.toml` (typically `~/.config/ai-usage-tray/config.toml`):

```toml
selected_provider = "codex"
refresh_interval = "1m"          # "manual", "1m", "3m", "5m", "15m" (or Go duration)
icon_theme = "auto"              # "auto", "light", "dark"
autostart = false
enabled_providers = ["codex", "antigravity", "gemini", "claude"]
```

## Gemini OAuth Note

`ai-usage-tray` reads `~/.gemini/oauth_creds.json` and does not embed Google's OAuth client secret. To enable automatic token refresh when expired, optionally set:

- `AI_USAGE_TRAY_GEMINI_CLIENT_ID`
- `AI_USAGE_TRAY_GEMINI_CLIENT_SECRET`

Otherwise, re-authenticate with the Gemini CLI or use the Antigravity (`agy`) provider.

## Autostart

Enabling **Run at Startup** in the tray menu writes `$XDG_CONFIG_HOME/autostart/ai-usage-tray.desktop` (preferring `$APPIMAGE` when running as an AppImage).

### wlroots / compositor alternatives

- **Hyprland:** `exec-once = ai-usage-tray`
- **Sway:** `exec ai-usage-tray`
- **`systemd --user`** (`~/.config/systemd/user/ai-usage-tray.service`):
  ```ini
  [Unit]
  Description=AI Usage Tray
  After=graphical-session.target

  [Service]
  ExecStart=/usr/local/bin/ai-usage-tray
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
