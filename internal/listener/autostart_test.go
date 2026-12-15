package listener_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"musestudio-bridge/internal/listener"
)

func TestInstallAutostartIdempotent(t *testing.T) {
	tmpHome := t.TempDir()
	queueDir := filepath.Join(t.TempDir(), "muse_queue_MUSE_01")

	cfg := listener.Config{
		RelayURL:  "wss://tool-muse-bridge.onrender.com",
		Token:     "tok-secret-123",
		DeviceID:  "MUSE_01",
		QueueDir:  queueDir,
		PollEvery: 5 * time.Second,
		Heartbeat: 25 * time.Second,
	}

	rep, err := listener.InstallAutostart(cfg, "/opt/bin/muse-bridge-listener-linux-amd64", true, false, tmpHome)
	if err != nil {
		t.Fatalf("InstallAutostart failed: %v", err)
	}
	if !rep.OK || rep.DeviceID != "MUSE_01" {
		t.Fatalf("unexpected report: %#v", rep)
	}

	sc, err := listener.LoadSavedConfig(filepath.Join(queueDir, "config.json"))
	if err != nil {
		t.Fatalf("LoadSavedConfig failed: %v", err)
	}
	if sc.RelayURL != cfg.RelayURL || sc.DeviceID != "MUSE_01" || sc.PollSecs != 5 || sc.HeartbeatSecs != 25 {
		t.Fatalf("unexpected saved config: %#v", sc)
	}

	tok := listener.ReadTokenFile(filepath.Join(queueDir, ".bridge_token"))
	if tok != "tok-secret-123" {
		t.Fatalf("expected token saved in .bridge_token, got %q", tok)
	}

	if _, err := os.Stat(rep.EnsureScript); err != nil {
		t.Fatalf("missing ensure script %s: %v", rep.EnsureScript, err)
	}

	// Re-run to ensure shell hooks and files remain idempotent (no duplicate marker lines)
	if _, err := listener.InstallAutostart(cfg, "/opt/bin/muse-bridge-listener-linux-amd64", true, false, tmpHome); err != nil {
		t.Fatalf("second InstallAutostart failed: %v", err)
	}
	if runtime.GOOS != "windows" {
		raw, err := os.ReadFile(filepath.Join(tmpHome, ".bashrc"))
		if err != nil {
			t.Fatalf("expected .bashrc hook: %v", err)
		}
		if count := strings.Count(string(raw), "# muse-bridge-listener-MUSE_01"); count != 1 {
			t.Fatalf("expected exactly 1 hook line in .bashrc, got %d", count)
		}
		if _, err := os.Stat(filepath.Join(tmpHome, ".config", "systemd", "user", "muse-bridge-listener-MUSE_01.service")); err != nil {
			t.Fatalf("expected systemd user unit: %v", err)
		}
	}
}
