package relay_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"musestudio-bridge/internal/listener"
	"musestudio-bridge/internal/protocol"
	"musestudio-bridge/internal/relay"
	"musestudio-bridge/internal/ws"
)

func toWSURL(httpURL, role, deviceID string) string {
	u := strings.Replace(httpURL, "http://", "ws://", 1)
	return u + "/ws?role=" + role + "&device_id=" + deviceID
}

func TestRelayAuthAndRevocation(t *testing.T) {
	srv, err := relay.NewServer(relay.Config{
		SharedToken:    "secret-123",
		RevokedDevices: map[string]bool{"revoked-dev": true},
		Heartbeat:      2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.CloseAll()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Missing token -> 401
	_, resp, err := ws.Dial(context.Background(), toWSURL(ts.URL, "tool", "win-1"), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthorized, got resp=%v err=%v", resp, err)
	}

	// Revoked device -> 403
	hdr := http.Header{"Authorization": {"Bearer secret-123"}}
	_, resp, err = ws.Dial(context.Background(), toWSURL(ts.URL, "muse", "revoked-dev"), hdr)
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 forbidden, got resp=%v err=%v", resp, err)
	}

	// Valid connection + ping/pong + /health check
	toolConn, _, err := ws.Dial(context.Background(), toWSURL(ts.URL, "tool", "win-1"), hdr)
	if err != nil {
		t.Fatalf("tool dial failed: %v", err)
	}
	defer toolConn.Close()

	pingRaw, _ := json.Marshal(protocol.Envelope{ID: "p1", Type: protocol.TypePing, SentAt: protocol.NowRFC3339()})
	if err := toolConn.WriteText(pingRaw); err != nil {
		t.Fatal(err)
	}
	pong := readUntilType(t, toolConn, protocol.TypePong, 2*time.Second)
	if pong.ID != "p1" {
		t.Fatalf("unexpected pong: %#v", pong)
	}

	hResp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer hResp.Body.Close()
	var health map[string]any
	_ = json.NewDecoder(hResp.Body).Decode(&health)
	if health["tool_connected"] != true || health["muse_connected"] != false {
		t.Fatalf("unexpected health: %#v", health)
	}
}

func TestRelayPersistenceDedupAndExpiry(t *testing.T) {
	dataDir := t.TempDir()
	cfg := relay.Config{
		SharedToken: "tok",
		DataDir:     dataDir,
		Heartbeat:   2 * time.Second,
	}
	srv1, err := relay.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts1 := httptest.NewServer(srv1.Handler())

	hdr := http.Header{"Authorization": {"Bearer tok"}}
	toolConn, _, err := ws.Dial(context.Background(), toWSURL(ts1.URL, "tool", "win-1"), hdr)
	if err != nil {
		t.Fatal(err)
	}

	// Send valid job_submit while muse is offline
	jobEnv := protocol.Envelope{
		ID:      "msg-job-1",
		Type:    protocol.TypeJobSubmit,
		JobID:   "job-1",
		SentAt:  protocol.NowRFC3339(),
		Payload: json.RawMessage(`{"script_kichban":"Scene 1"}`),
	}
	raw, _ := json.Marshal(jobEnv)
	if err := toolConn.WriteText(raw); err != nil {
		t.Fatal(err)
	}
	ackEnv := readUntilType(t, toolConn, protocol.TypeAck, 2*time.Second)
	var ackPayload protocol.AckPayload
	_ = json.Unmarshal(ackEnv.Payload, &ackPayload)
	if ackPayload.Status != "received" {
		t.Fatalf("expected received ack, got %#v", ackPayload)
	}

	// Duplicate send -> duplicate ack
	_ = toolConn.WriteText(raw)
	dupEnv := readUntilType(t, toolConn, protocol.TypeAck, 2*time.Second)
	_ = json.Unmarshal(dupEnv.Payload, &ackPayload)
	if ackPayload.Status != "duplicate" {
		t.Fatalf("expected duplicate ack, got %#v", ackPayload)
	}

	// Expired message -> expired ack
	expEnv := protocol.Envelope{
		ID:        "msg-exp-1",
		Type:      protocol.TypeJobSubmit,
		JobID:     "job-exp",
		SentAt:    protocol.NowRFC3339(),
		ExpiresAt: time.Now().Add(-1 * time.Minute).UTC().Format(time.RFC3339),
	}
	expRaw, _ := json.Marshal(expEnv)
	_ = toolConn.WriteText(expRaw)
	expAckEnv := readUntilType(t, toolConn, protocol.TypeAck, 2*time.Second)
	_ = json.Unmarshal(expAckEnv.Payload, &ackPayload)
	if ackPayload.Status != "expired" {
		t.Fatalf("expected expired ack, got %#v", ackPayload)
	}

	toolConn.Close()
	srv1.CloseAll()
	ts1.Close()

	// Restart relay with same dataDir -> muse connects and receives persisted msg-job-1!
	srv2, err := relay.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.CloseAll()
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()

	museConn, _, err := ws.Dial(context.Background(), toWSURL(ts2.URL, "muse", "muse-1"), hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer museConn.Close()

	deliveredRaw, err := museConn.ReadText()
	if err != nil {
		t.Fatal(err)
	}
	var delivered protocol.Envelope
	_ = json.Unmarshal(deliveredRaw, &delivered)
	if delivered.ID != "msg-job-1" || delivered.JobID != "job-1" {
		t.Fatalf("expected persisted job-1, got %#v", delivered)
	}

	// Muse ACKs delivery -> queue drains to 0
	museAck, _ := protocol.MakeAck(delivered.ID, "delivered", "")
	museAckRaw, _ := json.Marshal(museAck)
	_ = museConn.WriteText(museAckRaw)

	time.Sleep(100 * time.Millisecond)
	hResp, err := http.Get(ts2.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer hResp.Body.Close()
	var health map[string]any
	_ = json.NewDecoder(hResp.Body).Decode(&health)
	if health["queued_to_muse"] != float64(0) {
		t.Fatalf("expected drained queue, got %#v", health)
	}
}

func TestEndToEndRelayWithMockListener(t *testing.T) {
	srv, err := relay.NewServer(relay.Config{
		SharedToken: "e2e-tok",
		DataDir:     t.TempDir(),
		Heartbeat:   2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.CloseAll()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lst, err := listener.New(listener.Config{
		RelayURL:  ts.URL,
		Token:     "e2e-tok",
		DeviceID:  "muse-mock-1",
		QueueDir:  t.TempDir(),
		PollEvery: 200 * time.Millisecond,
		Heartbeat: 2 * time.Second,
		MockMuse:  true,
		MockDelay: 30 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Benchmark 5 pings before starting Run loop so they don't compete for the same role=muse slot
	rep, err := lst.BenchmarkPings(ctx, 5)
	if err != nil || rep.Count != 5 {
		t.Fatalf("benchmark failed: rep=%#v err=%v", rep, err)
	}

	go func() { _ = lst.Run(ctx) }()

	hdr := http.Header{"Authorization": {"Bearer e2e-tok"}}
	toolConn, _, err := ws.Dial(ctx, toWSURL(ts.URL, "tool", "win-e2e"), hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer toolConn.Close()

	jobEnv := protocol.Envelope{
		ID:      "msg-e2e-1",
		Type:    protocol.TypeJobSubmit,
		JobID:   "job-e2e-1",
		SentAt:  protocol.NowRFC3339(),
		Payload: json.RawMessage(`{"script_kichban":"Scene 1"}`),
	}
	raw, _ := json.Marshal(jobEnv)
	if err := toolConn.WriteText(raw); err != nil {
		t.Fatal(err)
	}

	var gotResult bool
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_ = toolConn.SetReadDeadline(deadline)
		inRaw, err := toolConn.ReadText()
		if err != nil {
			t.Fatalf("read from relay failed: %v", err)
		}
		var env protocol.Envelope
		_ = json.Unmarshal(inRaw, &env)
		if protocol.IsMuseToTool(env.Type) {
			ack, _ := protocol.MakeAck(env.ID, "delivered", "")
			ackRaw, _ := json.Marshal(ack)
			_ = toolConn.WriteText(ackRaw)
			if env.Type == protocol.TypeJobResult && env.JobID == "job-e2e-1" {
				gotResult = true
				break
			}
		}
	}
	if !gotResult {
		t.Fatal("did not receive job_result from mock listener")
	}
}

func readUntilType(t *testing.T, conn *ws.Conn, wantType string, timeout time.Duration) protocol.Envelope {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		raw, err := conn.ReadText()
		if err != nil {
			t.Fatalf("readUntilType(%s) failed: %v", wantType, err)
		}
		var env protocol.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		if env.Type == wantType {
			return env
		}
	}
	t.Fatalf("timed out waiting for %s", wantType)
	return protocol.Envelope{}
}

func TestRelayMultiAccountRoutingAndIsolation(t *testing.T) {
	srv, err := relay.NewServer(relay.Config{
		SharedToken: "multi-tok",
		DataDir:     t.TempDir(),
		Heartbeat:   2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.CloseAll()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx := context.Background()
	hdr := http.Header{"Authorization": {"Bearer multi-tok"}}

	toolConn, _, err := ws.Dial(ctx, toWSURL(ts.URL, "tool", "win-1"), hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer toolConn.Close()
	_ = readUntilType(t, toolConn, protocol.TypePresence, 2*time.Second)

	m1Conn, _, err := ws.Dial(ctx, toWSURL(ts.URL, "muse", "MUSE_01"), hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer m1Conn.Close()
	_ = readUntilType(t, toolConn, protocol.TypePresence, 2*time.Second)

	m2Conn, _, err := ws.Dial(ctx, toWSURL(ts.URL, "muse", "MUSE_02"), hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer m2Conn.Close()
	presEnv := readUntilType(t, toolConn, protocol.TypePresence, 2*time.Second)
	var pres protocol.PresencePayload
	_ = json.Unmarshal(presEnv.Payload, &pres)
	if len(pres.OnlineMuseDevices) != 2 || pres.OnlineMuseDevices[0] != "MUSE_01" || pres.OnlineMuseDevices[1] != "MUSE_02" {
		t.Fatalf("unexpected online muse devices: %#v", pres.OnlineMuseDevices)
	}

	// /health reflects muse_count == 2 and both devices
	hResp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer hResp.Body.Close()
	var health map[string]any
	_ = json.NewDecoder(hResp.Body).Decode(&health)
	if health["muse_count"] != float64(2) {
		t.Fatalf("expected muse_count=2, got %#v", health)
	}

	// Targeted job for MUSE_01 goes ONLY to MUSE_01
	job1Raw, _ := json.Marshal(protocol.Envelope{
		ID:           "msg-m1",
		Type:         protocol.TypeJobSubmit,
		JobID:        "job-m1",
		TargetDevice: "MUSE_01",
		SentAt:       protocol.NowRFC3339(),
		Payload:      json.RawMessage(`{"account_bridge_id":"MUSE_01"}`),
	})
	_ = toolConn.WriteText(job1Raw)
	_ = readUntilType(t, toolConn, protocol.TypeAck, 2*time.Second)

	gotM1 := readUntilType(t, m1Conn, protocol.TypeJobSubmit, 2*time.Second)
	if gotM1.JobID != "job-m1" || gotM1.TargetDevice != "MUSE_01" {
		t.Fatalf("unexpected envelope at MUSE_01: %#v", gotM1)
	}

	// Targeted job for offline MUSE_03 stays queued and must NOT hit MUSE_01 or MUSE_02
	job3Raw, _ := json.Marshal(protocol.Envelope{
		ID:           "msg-m3",
		Type:         protocol.TypeJobSubmit,
		JobID:        "job-m3",
		TargetDevice: "MUSE_03",
		SentAt:       protocol.NowRFC3339(),
		Payload:      json.RawMessage(`{"account_bridge_id":"MUSE_03"}`),
	})
	_ = toolConn.WriteText(job3Raw)
	_ = readUntilType(t, toolConn, protocol.TypeAck, 2*time.Second)

	_ = m2Conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if stray, err := m2Conn.ReadText(); err == nil {
		t.Fatalf("MUSE_02 should NOT receive jobs for MUSE_01 or MUSE_03, got: %s", string(stray))
	}

	// When MUSE_03 connects later, it receives job-m3 immediately
	m3Conn, _, err := ws.Dial(ctx, toWSURL(ts.URL, "muse", "MUSE_03"), hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer m3Conn.Close()
	gotM3 := readUntilType(t, m3Conn, protocol.TypeJobSubmit, 2*time.Second)
	if gotM3.JobID != "job-m3" {
		t.Fatalf("expected job-m3 at MUSE_03, got %#v", gotM3)
	}

	// MUSE_01 replies -> arrives at tool with SourceDevice == MUSE_01
	resRaw, _ := json.Marshal(protocol.Envelope{
		ID:      "res-m1",
		Type:    protocol.TypeJobResult,
		JobID:   "job-m1",
		SentAt:  protocol.NowRFC3339(),
		Payload: json.RawMessage(`{"drive_file_id":"1DriveResM1"}`),
	})
	_ = m1Conn.WriteText(resRaw)
	_ = readUntilType(t, m1Conn, protocol.TypeAck, 2*time.Second)
	toTool := readUntilType(t, toolConn, protocol.TypeJobResult, 2*time.Second)
	if toTool.JobID != "job-m1" || toTool.SourceDevice != "MUSE_01" {
		t.Fatalf("expected source_device=MUSE_01 at tool, got %#v", toTool)
	}
}

func TestRelayDownloadsEndpoint(t *testing.T) {
	dlDir := t.TempDir()
	binPath := filepath.Join(dlDir, "muse-bridge-listener-linux-amd64")
	if err := os.WriteFile(binPath, []byte("ELF_MOCK"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv, err := relay.NewServer(relay.Config{
		SharedToken:  "tok",
		DownloadsDir: dlDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.CloseAll()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/downloads/muse-bridge-listener-linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for allowed binary, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ELF_MOCK" {
		t.Fatalf("unexpected body: %q", string(body))
	}

	// Disallowed / traversal path must 404
	badResp, err := http.Get(ts.URL + "/downloads/../secret.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer badResp.Body.Close()
	if badResp.StatusCode != http.StatusNotFound && badResp.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("expected 404 for disallowed file, got %d", badResp.StatusCode)
	}
}
