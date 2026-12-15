package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"musestudio-bridge/internal/listener"
)

func envStr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func main() {
	relayURL := flag.String("relay-url", envStr("BRIDGE_RELAY_URL", "ws://127.0.0.1:8080"), "Relay URL (ws://, wss://, http://, https://)")
	token := flag.String("token", os.Getenv("BRIDGE_TOKEN"), "Auth token")
	deviceID := flag.String("device-id", envStr("BRIDGE_DEVICE_ID", "muse-node-1"), "Device ID")
	queueDir := flag.String("queue-dir", envStr("BRIDGE_QUEUE_DIR", "./muse_queue"), "Local queue directory")
	pollSecs := flag.Int("poll-secs", envInt("BRIDGE_POLL_SECS", 5), "Inbox poll interval in seconds")
	hbSecs := flag.Int("heartbeat-secs", envInt("BRIDGE_HEARTBEAT_SECS", 25), "Heartbeat interval in seconds")
	wakeCmd := flag.String("wake-cmd", envStr("BRIDGE_WAKE_CMD", ""), "Optional wake command when inbox has pending jobs")
	configFile := flag.String("config", os.Getenv("BRIDGE_CONFIG_FILE"), "Optional saved config JSON path")
	tokenFile := flag.String("token-file", os.Getenv("BRIDGE_TOKEN_FILE"), "Optional token file path")
	installAutostart := flag.Bool("install-autostart", false, "Register auto-restart on boot/reset, start daemon and exit")
	saveToken := flag.Bool("save-token", false, "Save token into <queue-dir>/.bridge_token (0600) during -install-autostart")
	noStart := flag.Bool("no-start", false, "Skip starting background daemon during -install-autostart")
	mockMuse := flag.Bool("mock-muse", false, "Simulate Muse execution for local end-to-end testing")
	benchPings := flag.Int("benchmark-pings", 0, "Run N ping roundtrips to measure p50/p95 latency and exit")
	flag.Parse()

	explicitFlags := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) { explicitFlags[f.Name] = true })

	effRelay := *relayURL
	effDevice := *deviceID
	effQueue := *queueDir
	effPoll := *pollSecs
	effHB := *hbSecs
	effWake := *wakeCmd

	if strings.TrimSpace(*configFile) != "" {
		sc, err := listener.LoadSavedConfig(*configFile)
		if err != nil {
			log.Fatalf("load config %s failed: %v", *configFile, err)
		}
		if !explicitFlags["relay-url"] && sc.RelayURL != "" {
			effRelay = sc.RelayURL
		}
		if !explicitFlags["device-id"] && sc.DeviceID != "" {
			effDevice = sc.DeviceID
		}
		if !explicitFlags["queue-dir"] && sc.QueueDir != "" {
			effQueue = sc.QueueDir
		}
		if !explicitFlags["poll-secs"] && sc.PollSecs > 0 {
			effPoll = sc.PollSecs
		}
		if !explicitFlags["heartbeat-secs"] && sc.HeartbeatSecs > 0 {
			effHB = sc.HeartbeatSecs
		}
		if !explicitFlags["wake-cmd"] && sc.WakeCmd != "" {
			effWake = sc.WakeCmd
		}
	}

	effToken := strings.TrimSpace(*token)
	if effToken == "" && strings.TrimSpace(*tokenFile) != "" {
		effToken = listener.ReadTokenFile(*tokenFile)
	}

	cfg := listener.Config{
		RelayURL:  effRelay,
		Token:     effToken,
		DeviceID:  effDevice,
		QueueDir:  effQueue,
		PollEvery: time.Duration(effPoll) * time.Second,
		Heartbeat: time.Duration(effHB) * time.Second,
		WakeCmd:   effWake,
		MockMuse:  *mockMuse,
	}

	if *installAutostart {
		exePath, err := os.Executable()
		if err != nil || exePath == "" {
			exePath = os.Args[0]
		}
		rep, err := listener.InstallAutostart(cfg, exePath, *saveToken, !*noStart, "")
		if err != nil {
			log.Fatalf("install autostart failed: %v", err)
		}
		out, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(out))
		return
	}

	l, err := listener.New(cfg)
	if err != nil {
		log.Fatalf("init listener failed: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *benchPings > 0 {
		rep, err := l.BenchmarkPings(ctx, *benchPings)
		if err != nil {
			log.Fatalf("benchmark failed: %v", err)
		}
		out, _ := json.MarshalIndent(rep, "", "  ")
		fmt.Println(string(out))
		return
	}

	log.Printf("MuseListener starting (relay=%s, queue=%s, poll=%ds, mock=%v)", *relayURL, *queueDir, *pollSecs, *mockMuse)
	if err := l.Run(ctx); err != nil && err != context.Canceled {
		log.Fatalf("listener exited: %v", err)
	}
}
