package listener

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type SavedConfig struct {
	RelayURL      string `json:"relay_url"`
	DeviceID      string `json:"device_id"`
	QueueDir      string `json:"queue_dir"`
	PollSecs      int    `json:"poll_secs"`
	HeartbeatSecs int    `json:"heartbeat_secs"`
	WakeCmd       string `json:"wake_cmd,omitempty"`
}

type AutostartReport struct {
	OK           bool     `json:"ok"`
	DeviceID     string   `json:"device_id"`
	BinaryPath   string   `json:"binary_path"`
	QueueDir     string   `json:"queue_dir"`
	ConfigPath   string   `json:"config_path"`
	TokenFile    string   `json:"token_file,omitempty"`
	EnsureScript string   `json:"ensure_script"`
	Methods      []string `json:"methods"`
	Warnings     []string `json:"warnings,omitempty"`
	Started      bool     `json:"started"`
}

var unsafeNameRe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func SafeDeviceName(deviceID string) string {
	cleaned := unsafeNameRe.ReplaceAllString(strings.TrimSpace(deviceID), "_")
	cleaned = strings.Trim(cleaned, "_")
	if cleaned == "" {
		return "muse-node-1"
	}
	if len(cleaned) > 40 {
		return cleaned[:40]
	}
	return cleaned
}

func SaveConfig(path string, sc SavedConfig) error {
	raw, err := json.MarshalIndent(sc, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func LoadSavedConfig(path string) (SavedConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SavedConfig{}, err
	}
	var sc SavedConfig
	if err := json.Unmarshal(raw, &sc); err != nil {
		return SavedConfig{}, err
	}
	return sc, nil
}

func SaveTokenFile(path, token string) error {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.TrimSpace(token)), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	_ = os.Chmod(path, 0o600)
	return nil
}

func ReadTokenFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func upsertMarkedLine(filePath, marker, line string) error {
	var lines []string
	if raw, err := os.ReadFile(filePath); err == nil {
		for _, l := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			if strings.Contains(l, marker) {
				continue
			}
			lines = append(lines, l)
		}
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	lines = append(lines, line, "")
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(filePath, []byte(strings.Join(lines, "\n")), 0o644)
}

func InstallAutostart(cfg Config, binPath string, saveToken bool, startNow bool, homeOverride string) (AutostartReport, error) {
	if strings.TrimSpace(cfg.DeviceID) == "" {
		cfg.DeviceID = "muse-node-1"
	}
	if strings.TrimSpace(cfg.QueueDir) == "" {
		cfg.QueueDir = "./muse_queue"
	}
	absQueue, err := filepath.Abs(cfg.QueueDir)
	if err != nil {
		return AutostartReport{}, err
	}
	if err := os.MkdirAll(absQueue, 0o755); err != nil {
		return AutostartReport{}, err
	}
	for _, sub := range []string{"inbox", "processing", "outbox", "sent"} {
		if err := os.MkdirAll(filepath.Join(absQueue, sub), 0o755); err != nil {
			return AutostartReport{}, err
		}
	}

	absBin, err := filepath.Abs(binPath)
	if err != nil {
		absBin = binPath
	}
	pollSecs := int(cfg.PollEvery / time.Second)
	if pollSecs <= 0 {
		pollSecs = 5
	}
	hbSecs := int(cfg.Heartbeat / time.Second)
	if hbSecs <= 0 {
		hbSecs = 25
	}

	configPath := filepath.Join(absQueue, "config.json")
	if err := SaveConfig(configPath, SavedConfig{
		RelayURL:      strings.TrimSpace(cfg.RelayURL),
		DeviceID:      strings.TrimSpace(cfg.DeviceID),
		QueueDir:      absQueue,
		PollSecs:      pollSecs,
		HeartbeatSecs: hbSecs,
		WakeCmd:       strings.TrimSpace(cfg.WakeCmd),
	}); err != nil {
		return AutostartReport{}, err
	}

	tokenPath := filepath.Join(absQueue, ".bridge_token")
	if saveToken && strings.TrimSpace(cfg.Token) != "" {
		if err := SaveTokenFile(tokenPath, cfg.Token); err != nil {
			return AutostartReport{}, err
		}
	}

	homeDir := strings.TrimSpace(homeOverride)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}

	safeName := SafeDeviceName(cfg.DeviceID)
	report := AutostartReport{
		OK:         true,
		DeviceID:   cfg.DeviceID,
		BinaryPath: absBin,
		QueueDir:   absQueue,
		ConfigPath: configPath,
		TokenFile:  tokenPath,
		Methods:    []string{},
	}

	if runtime.GOOS == "windows" {
		scriptPath := filepath.Join(absQueue, "ensure_listener.ps1")
		pidFile := filepath.Join(absQueue, "listener.pid")
		logFile := filepath.Join(absQueue, "listener.log")
		psScript := fmt.Sprintf(`$ErrorActionPreference = "SilentlyContinue"
$pidFile = %q
$bin = %q
$cfg = %q
$tok = %q
$log = %q
if (Test-Path $pidFile) {
  $oldPid = [int](Get-Content $pidFile -Raw)
  if ($oldPid -gt 0 -and (Get-Process -Id $oldPid)) { exit 0 }
}
$p = Start-Process -FilePath $bin -ArgumentList @("-config", $cfg, "-token-file", $tok) -WindowStyle Hidden -RedirectStandardOutput $log -RedirectStandardError $log -PassThru
Set-Content -Path $pidFile -Value $p.Id
`, pidFile, absBin, configPath, tokenPath, logFile)
		if err := os.WriteFile(scriptPath, []byte(psScript), 0o600); err != nil {
			return report, err
		}
		report.EnsureScript = scriptPath
		report.Methods = append(report.Methods, "ensure_script")

		if homeOverride == "" {
			if schtasksPath, err := exec.LookPath("schtasks"); err == nil {
				taskName := "MuseBridgeListener_" + safeName
				cmdLine := fmt.Sprintf(`powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%s"`, scriptPath)
				if out, err := exec.Command(schtasksPath, "/Create", "/SC", "ONLOGON", "/TN", taskName, "/TR", cmdLine, "/F").CombinedOutput(); err == nil {
					report.Methods = append(report.Methods, "schtasks_onlogon")
				} else {
					report.Warnings = append(report.Warnings, fmt.Sprintf("schtasks: %v (%s)", err, strings.TrimSpace(string(out))))
				}
			}
			if startNow {
				if err := exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", scriptPath).Run(); err == nil {
					report.Started = true
				}
			}
		}
		return report, nil
	}

	// Linux / macOS
	scriptPath := filepath.Join(absQueue, "ensure_listener.sh")
	pidFile := filepath.Join(absQueue, "listener.pid")
	logFile := filepath.Join(absQueue, "listener.log")
	lockDir := filepath.Join(absQueue, ".start.lock")
	sh := fmt.Sprintf(`#!/usr/bin/env sh
set -eu
QUEUE_DIR=%s
BIN=%s
CFG=%s
TOKEN_FILE=%s
PID_FILE=%s
LOG_FILE=%s
LOCK_DIR=%s

if [ ! -x "$BIN" ]; then
  exit 1
fi
if [ -f "$PID_FILE" ]; then
  OLD_PID=$(cat "$PID_FILE" 2>/dev/null || true)
  if [ -n "${OLD_PID:-}" ] && kill -0 "$OLD_PID" 2>/dev/null; then
    exit 0
  fi
fi
if ! mkdir "$LOCK_DIR" 2>/dev/null; then
  exit 0
fi
trap 'rmdir "$LOCK_DIR" 2>/dev/null || true' EXIT

if [ -f "$PID_FILE" ]; then
  OLD_PID=$(cat "$PID_FILE" 2>/dev/null || true)
  if [ -n "${OLD_PID:-}" ] && kill -0 "$OLD_PID" 2>/dev/null; then
    exit 0
  fi
fi

nohup "$BIN" -config "$CFG" -token-file "$TOKEN_FILE" >> "$LOG_FILE" 2>&1 </dev/null &
echo $! > "$PID_FILE"
`, shellQuote(absQueue), shellQuote(absBin), shellQuote(configPath), shellQuote(tokenPath), shellQuote(pidFile), shellQuote(logFile), shellQuote(lockDir))
	if err := os.WriteFile(scriptPath, []byte(sh), 0o700); err != nil {
		return report, err
	}
	_ = os.Chmod(scriptPath, 0o700)
	report.EnsureScript = scriptPath
	report.Methods = append(report.Methods, "ensure_script")

	marker := "# muse-bridge-listener-" + safeName
	if homeDir != "" {
		// 1) systemd --user service (if user home available)
		systemdDir := filepath.Join(homeDir, ".config", "systemd", "user")
		serviceName := "muse-bridge-listener-" + safeName + ".service"
		servicePath := filepath.Join(systemdDir, serviceName)
		if err := os.MkdirAll(systemdDir, 0o755); err == nil {
			unit := fmt.Sprintf(`[Unit]
Description=Muse Bridge Listener (%s)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=%s
ExecStart=%s -config %s -token-file %s
Restart=always
RestartSec=5
StartLimitIntervalSec=0

[Install]
WantedBy=default.target
`, cfg.DeviceID, absQueue, absBin, configPath, tokenPath)
			if os.WriteFile(servicePath, []byte(unit), 0o644) == nil {
				report.Methods = append(report.Methods, "systemd_user_unit")
				if homeOverride == "" {
					if sysctl, err := exec.LookPath("systemctl"); err == nil {
						_ = exec.Command(sysctl, "--user", "daemon-reload").Run()
						if out, err := exec.Command(sysctl, "--user", "enable", "--now", serviceName).CombinedOutput(); err == nil {
							report.Methods = append(report.Methods, "systemd_user_active")
							if startNow {
								report.Started = true
							}
						} else {
							report.Warnings = append(report.Warnings, "systemd --user unavailable: "+strings.TrimSpace(string(out)))
						}
					}
					if loginctl, err := exec.LookPath("loginctl"); err == nil {
						_ = exec.Command(loginctl, "enable-linger").Run()
					}
				}
			}
		}

		// 3) Shell startup hooks (~/.bashrc and ~/.profile) so container resets restart listener on first shell turn
		hookLine := fmt.Sprintf(`[ -x %s ] && %s >/dev/null 2>&1 || true %s`, shellQuote(scriptPath), shellQuote(scriptPath), marker)
		for _, rc := range []string{".bashrc", ".profile"} {
			if err := upsertMarkedLine(filepath.Join(homeDir, rc), marker, hookLine); err == nil {
				report.Methods = append(report.Methods, "shell_"+rc)
			}
		}
	}

	// 2) Crontab (@reboot + */2 watchdog) when crontab binary exists in real host
	if homeOverride == "" {
		if crontabBin, err := exec.LookPath("crontab"); err == nil {
			existingRaw, _ := exec.Command(crontabBin, "-l").CombinedOutput()
			existing := strings.ReplaceAll(string(existingRaw), "\r\n", "\n")
			if strings.Contains(existing, "no crontab for") {
				existing = ""
			}
			var kept []string
			for _, l := range strings.Split(existing, "\n") {
				if strings.Contains(l, marker) || strings.TrimSpace(l) == "" {
					continue
				}
				kept = append(kept, l)
			}
			kept = append(kept,
				fmt.Sprintf("@reboot %s %s", shellQuote(scriptPath), marker),
				fmt.Sprintf("*/2 * * * * %s %s", shellQuote(scriptPath), marker),
			)
			newCron := strings.Join(kept, "\n") + "\n"
			cmd := exec.Command(crontabBin, "-")
			cmd.Stdin = strings.NewReader(newCron)
			if out, err := cmd.CombinedOutput(); err == nil {
				report.Methods = append(report.Methods, "crontab")
			} else {
				report.Warnings = append(report.Warnings, "crontab: "+strings.TrimSpace(string(out)))
			}
		}
		if startNow && !report.Started {
			if err := exec.Command("sh", scriptPath).Run(); err != nil {
				return report, errors.Join(err, fmt.Errorf("failed to run %s", scriptPath))
			}
			report.Started = true
		}
	}
	return report, nil
}
