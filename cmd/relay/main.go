package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"musestudio-bridge/internal/relay"
)

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseRevoked(raw string) map[string]bool {
	out := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		clean := strings.TrimSpace(part)
		if clean != "" {
			out[clean] = true
		}
	}
	return out
}

func main() {
	defaultPort := envOr("PORT", "8080")
	defaultListen := envOr("BRIDGE_LISTEN", "0.0.0.0:"+defaultPort)
	defaultHB := 25
	if rawHB := strings.TrimSpace(os.Getenv("BRIDGE_HEARTBEAT_SECS")); rawHB != "" {
		if parsed, err := strconv.Atoi(rawHB); err == nil && parsed > 0 {
			defaultHB = parsed
		}
	}

	listenAddr := flag.String("listen", defaultListen, "Listen address (host:port)")
	sharedToken := flag.String("token", os.Getenv("BRIDGE_TOKEN"), "Shared auth token")
	toolToken := flag.String("tool-token", os.Getenv("BRIDGE_TOOL_TOKEN"), "Optional tool-only token")
	museToken := flag.String("muse-token", os.Getenv("BRIDGE_MUSE_TOKEN"), "Optional muse-only token")
	revoked := flag.String("revoked-devices", os.Getenv("BRIDGE_REVOKED_DEVICES"), "Comma-separated revoked device IDs")
	dataDir := flag.String("data-dir", os.Getenv("BRIDGE_DATA_DIR"), "Optional durable queue directory")
	downloadsDir := flag.String("downloads-dir", os.Getenv("BRIDGE_DOWNLOADS_DIR"), "Optional directory serving prebuilt listener binaries at /downloads/")
	hbSecs := flag.Int("heartbeat-secs", defaultHB, "WebSocket heartbeat interval in seconds")
	tlsCert := flag.String("tls-cert", os.Getenv("TLS_CERT_FILE"), "Optional TLS cert file")
	tlsKey := flag.String("tls-key", os.Getenv("TLS_KEY_FILE"), "Optional TLS key file")
	flag.Parse()

	if *sharedToken == "" && *toolToken == "" && *museToken == "" {
		log.Println("WARNING: BRIDGE_TOKEN is empty; relay is running without authentication (dev mode only)")
	}

	srv, err := relay.NewServer(relay.Config{
		SharedToken:    *sharedToken,
		ToolToken:      *toolToken,
		MuseToken:      *museToken,
		RevokedDevices: parseRevoked(*revoked),
		Heartbeat:      time.Duration(*hbSecs) * time.Second,
		DataDir:        *dataDir,
		DownloadsDir:   *downloadsDir,
		AdminPassword:  os.Getenv("BRIDGE_ADMIN_PASSWORD"),
		AdminAccounts:  strings.Split(os.Getenv("BRIDGE_ADMIN_ACCOUNTS"), ","),
	})
	if err != nil {
		log.Fatalf("init relay failed: %v", err)
	}

	httpSrv := &http.Server{
		Addr:              *listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		log.Println("shutting down relay...")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.CloseAll()
		_ = httpSrv.Shutdown(ctx)
	}()

	log.Printf("MuseBridgeRelay listening on %s (data_dir=%q)", *listenAddr, *dataDir)
	if *tlsCert != "" && *tlsKey != "" {
		err = httpSrv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		err = httpSrv.ListenAndServe()
	}
	if err != nil && err != http.ErrServerClosed {
		log.Fatalf("relay exited: %v", err)
	}
}
