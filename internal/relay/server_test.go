package relay_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	pongRaw, err := toolConn.ReadText()
	if err != nil {
		t.Fatal(err)
	}
	var pong protocol.Envelope
	if err := json.Unmarshal(pongRaw, &pong); err != nil || pong.Type != protocol.TypePong || pong.ID != "p1" {
		t.Fatalf("unexpected pong: %s", string(pongRaw))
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
	ackRaw, err := toolConn.ReadText()
	if err != nil {
		t.Fatal(err)
	}
	var ackEnv protocol.Envelope
	_ = json.Unmarshal(ackRaw, &ackEnv)
	var ackPayload protocol.AckPayload
	_ = json.Unmarshal(ackEnv.Payload, &ackPayload)
	if ackPayload.Status != "received" {
		t.Fatalf("expected received ack, got %#v", ackPayload)
	}

	// Duplicate send -> duplicate ack
	_ = toolConn.WriteText(raw)
	dupRaw, _ := toolConn.ReadText()
	_ = json.Unmarshal(dupRaw, &ackEnv)
	_ = json.Unmarshal(ackEnv.Payload, &ackPayload)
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
	expAckRaw, _ := toolConn.ReadText()
	_ = json.Unmarshal(expAckRaw, &ackEnv)
	_ = json.Unmarshal(ackEnv.Payload, &ackPayload)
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
	hResp, _ := http.Get(ts2.URL + "/health")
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
