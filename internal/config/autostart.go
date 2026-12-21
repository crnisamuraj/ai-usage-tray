package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const autostartDesktopFile = "ai-usage-tray.desktop"

// AutostartPath returns the XDG autostart desktop entry path.
func AutostartPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(dir, "autostart", autostartDesktopFile), nil
}

// ResolveExecPath returns $APPIMAGE when set (so rebooting does not point to a dead
// /tmp/.mount_* path), falling back to os.Executable.
func ResolveExecPath(getenv func(string) string, executable func() (string, error)) (string, error) {
	if getenv != nil {
		if appImage := strings.TrimSpace(getenv("APPIMAGE")); appImage != "" {
			return appImage, nil
		}
	}
	if executable == nil {
		return "", errors.New("executable resolver is nil")
	}
	p, err := executable()
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	return p, nil
}

// SetAutostart enables or disables the XDG autostart entry for the current binary/AppImage.
func SetAutostart(enabled bool) error {
	desktopPath, err := AutostartPath()
	if err != nil {
		return err
	}
	execPath := ""
	if enabled {
		execPath, err = ResolveExecPath(os.Getenv, os.Executable)
		if err != nil {
			return err
		}
	}
	return SetAutostartAt(desktopPath, execPath, enabled)
}

// SetAutostartAt writes or removes the autostart desktop entry at desktopPath.
func SetAutostartAt(desktopPath, execPath string, enabled bool) error {
	if !enabled {
		if err := os.Remove(desktopPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove autostart file %s: %w", desktopPath, err)
		}
		return nil
	}
	if strings.TrimSpace(execPath) == "" {
		return errors.New("autostart exec path must not be empty")
	}
	content := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=ai-usage-tray
Comment=AI coding provider usage limits system tray monitor
Exec=%s
Icon=ai-usage-tray
Terminal=false
Categories=Utility;
StartupNotify=false
X-GNOME-Autostart-enabled=true
`, quoteDesktopExec(execPath))
	return writeFileAtomic(desktopPath, []byte(content), 0o644)
}

// IsAutostartEnabled reports whether the default XDG autostart file exists.
func IsAutostartEnabled() bool {
	path, err := AutostartPath()
	if err != nil {
		return false
	}
	return IsAutostartEnabledAt(path)
}

// IsAutostartEnabledAt reports whether the autostart file at desktopPath exists.
func IsAutostartEnabledAt(desktopPath string) bool {
	info, err := os.Stat(desktopPath)
	return err == nil && !info.IsDir()
}

func quoteDesktopExec(p string) string {
	if strings.ContainsAny(p, " \t\"'\\$`") {
		escaped := strings.ReplaceAll(p, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		escaped = strings.ReplaceAll(escaped, `$`, `\$`)
		escaped = strings.ReplaceAll(escaped, "`", "\\`")
		return `"` + escaped + `"`
	}
	return p
}
