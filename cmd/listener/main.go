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
	wakeCmd := flag.String("wake-cmd", os.Getenv("BRIDGE_WAKE_CMD"), "Optional wake command when inbox has pending jobs")
	mockMuse := flag.Bool("mock-muse", false, "Simulate Muse execution for local end-to-end testing")
	benchPings := flag.Int("benchmark-pings", 0, "Run N ping roundtrips to measure p50/p95 latency and exit")
	flag.Parse()

	l, err := listener.New(listener.Config{
		RelayURL:  *relayURL,
		Token:     *token,
		DeviceID:  *deviceID,
		QueueDir:  *queueDir,
		PollEvery: time.Duration(*pollSecs) * time.Second,
		Heartbeat: time.Duration(*hbSecs) * time.Second,
		WakeCmd:   *wakeCmd,
		MockMuse:  *mockMuse,
	})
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
