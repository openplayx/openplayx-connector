//go:build !windows

package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func desktopStartupPath() (string, error) {
	if runtime.GOOS == "darwin" {
		home, err := os.UserHomeDir()
		return filepath.Join(home, "Library", "LaunchAgents", "com.openplayx.connector.plist"), err
	}
	config, err := os.UserConfigDir()
	return filepath.Join(config, "autostart", "openplayx-connector.desktop"), err
}
func desktopStartupEnabled() (bool, error) {
	path, err := desktopStartupPath()
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// desktopExecutable is replaced in tests, which do not run from an app bundle.
var desktopExecutable = os.Executable

// On macOS only the installed app can start at login, not a bare binary.
func desktopStartupSupported() bool {
	executable, err := desktopExecutable()
	if err == nil {
		_, err = desktopStartupContent(executable)
	}
	return err == nil
}
func desktopExecQuote(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`, "`", "\\`", `%`, `%%`).Replace(value) + `"`
}
func setDesktopStartup(enabled bool) error {
	path, err := desktopStartupPath()
	if err != nil {
		return err
	}
	if !enabled {
		err = os.Remove(path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	executable, err := desktopExecutable()
	if err != nil {
		return err
	}
	content, err := desktopStartupContent(executable)
	if err != nil {
		return err
	}

	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0600)
}

func desktopStartupContent(executable string) (string, error) {
	var content string
	if runtime.GOOS == "darwin" {
		if !strings.Contains(executable, ".app/Contents/MacOS/") {
			return "", errors.New("install the macOS app in Applications before enabling login startup")
		}
		launcher := filepath.Join(filepath.Dir(executable), "Connector")
		var escaped bytes.Buffer
		_ = xml.EscapeText(&escaped, []byte(launcher))
		content = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>Label</key><string>com.openplayx.connector</string><key>ProgramArguments</key><array><string>%s</string><string>--no-browser</string></array><key>RunAtLoad</key><true/></dict></plist>
`, escaped.String())
	} else {
		content = "[Desktop Entry]\nType=Application\nName=OpenPlayX Connector\nComment=Connect your home services\nExec=" + desktopExecQuote(executable) + " desktop --no-browser\nIcon=openplayx-connector\nTerminal=false\nCategories=Network;\nX-GNOME-Autostart-enabled=true\n"
	}
	return content, nil
}

func desktopSystemChinese() bool { return false }
