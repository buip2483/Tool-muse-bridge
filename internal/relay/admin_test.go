package relay_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"musestudio-bridge/internal/protocol"
	"musestudio-bridge/internal/relay"
	"musestudio-bridge/internal/ws"
)

func adminRequest(handler http.Handler, method, path, user, password string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	return resp
}

func TestAdminRequiresSeparatePassword(t *testing.T) {
	for _, tc := range []struct {
		name, configured, path, method, user, password string
		status                                         int
	}{
		{"disabled", "", "/admin/", "GET", "admin", "", 404},
		{"whitespace disabled", "  ", "/admin/", "GET", "admin", "  ", 404},
		{"missing auth", "admin-password", "/admin/", "GET", "", "", 401},
		{"bridge token", "admin-password", "/admin/", "GET", "admin", "bridge-token", 401},
		{"wrong username", "admin-password", "/admin/", "GET", "muse", "admin-password", 401},
		{"read-only", "admin-password", "/admin/", "POST", "admin", "admin-password", 405},
		{"other path", "admin-password", "/admin/extra", "GET", "admin", "admin-password", 404},
		{"authenticated", "admin-password", "/admin/", "GET", "admin", "admin-password", 200},
		{"head", "admin-password", "/admin/", "HEAD", "admin", "admin-password", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, err := relay.NewServer(relay.Config{SharedToken: "bridge-token", AdminPassword: tc.configured, AdminAccounts: []string{"<script>alert(1)</script>"}})
			if err != nil {
				t.Fatal(err)
			}
			resp := adminRequest(srv.Handler(), tc.method, tc.path, tc.user, tc.password)
			if resp.Code != tc.status {
				t.Fatalf("got %d, want %d", resp.Code, tc.status)
			}
			body := resp.Body.String()
			if tc.status == 200 && resp.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("dashboard response is cacheable")
			}
			if tc.status == 200 && tc.method == "GET" {
				if !strings.Contains(body, `&lt;script&gt;alert(1)&lt;/script&gt;`) || strings.Contains(body, "<script>") {
					t.Fatalf("account ID was not HTML-escaped: %s", body)
				}
			} else if strings.Contains(body, "alert(1)") || (tc.method == "HEAD" && body != "") {
				t.Fatal("returned dashboard content unexpectedly")
			}
			if tc.status == 401 && resp.Header().Get("WWW-Authenticate") == "" {
				t.Fatal("missing basic-auth challenge")
			}
			if tc.status == 405 && resp.Header().Get("Allow") != "GET, HEAD" {
				t.Fatal("missing allowed methods")
			}
		})
	}
}

func TestAdminQuotaReportSurvivesAcknowledgementAndRestart(t *testing.T) {
	cfg := relay.Config{DataDir: t.TempDir(), SharedToken: "bridge-token", AdminPassword: "admin-password", AdminAccounts: []string{"offline-account", "future-account", "past-account", "other-account"}}
	srv, err := relay.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	defer srv.CloseAll()
	dial := func(role, id string) *ws.Conn {
		t.Helper()
		h := http.Header{"Authorization": {"Bearer bridge-token"}}
		conn, _, err := ws.Dial(context.Background(), toWSURL(ts.URL, role, id), h)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	tool := dial("tool", "tool-device")
	write := func(conn *ws.Conn, env protocol.Envelope) {
		t.Helper()
		raw, err := json.Marshal(env)
		if err == nil {
			err = conn.WriteText(raw)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	report := func(muse *ws.Conn, deviceID, id, payload string) {
		t.Helper()
		write(muse, protocol.Envelope{ID: id, Type: protocol.TypeJobFailed, SourceDevice: "other-account", Payload: json.RawMessage(payload)})
		ack := readUntilType(t, muse, protocol.TypeAck, 2*time.Second)
		var outcome protocol.AckPayload
		if err := json.Unmarshal(ack.Payload, &outcome); err != nil || outcome.Status != "received" {
			t.Fatalf("report ack: %s (%v)", ack.Payload, err)
		}
		forwarded := readUntilType(t, tool, protocol.TypeJobFailed, 2*time.Second)
		if forwarded.SourceDevice != deviceID || forwarded.ID != id {
			t.Fatalf("unexpected report source/id: %q / %q", forwarded.SourceDevice, forwarded.ID)
		}
		ack, err := protocol.MakeAck(id, "delivered", "")
		if err != nil {
			t.Fatal(err)
		}
		write(tool, ack)
		// The pong confirms the tool's preceding acknowledgement was processed.
		write(tool, protocol.Envelope{ID: "ping-" + id, Type: protocol.TypePing})
		readUntilType(t, tool, protocol.TypePong, 2*time.Second)
	}
	future := time.Now().Add(time.Hour).Truncate(time.Second).In(time.FixedZone("UTC+7", 7*60*60))
	past := time.Now().Add(-time.Hour).Truncate(time.Second).UTC()
	futureMuse := dial("muse", "future-account")
	report(futureMuse, "future-account", "report-future", fmt.Sprintf(`{"error_code":"video_weekly_limit","quota_reset_at":%q,"error":"sensitive payload text"}`, future.Format(time.RFC3339)))
	report(dial("muse", "past-account"), "past-account", "report-past", fmt.Sprintf(`{"error_code":"video_weekly_limit","quota_reset_at":%q}`, past.Format(time.RFC3339)))
	report(dial("muse", "unknown-account"), "unknown-account", "report-unknown", `{"error_code":"video_weekly_limit","quota_reset_at":"2050-01-02T03:04:05"}`)
	report(dial("muse", "other-account"), "other-account", "report-other", `{"error_code":"render_failed","error":"video_weekly_limit"}`)
	write(futureMuse, protocol.Envelope{ID: "report-future", Type: protocol.TypeJobFailed, Payload: json.RawMessage(`{"error_code":"video_weekly_limit"}`)})
	var outcome protocol.AckPayload
	if ack := readUntilType(t, futureMuse, protocol.TypeAck, 2*time.Second); json.Unmarshal(ack.Payload, &outcome) != nil || outcome.Status != "duplicate" {
		t.Fatalf("expected duplicate, got %+v", outcome)
	}

	verify := func(handler http.Handler, connection string) {
		t.Helper()
		page := adminRequest(handler, "GET", "/admin/", "admin", "admin-password")
		if page.Code != 200 {
			t.Fatalf("admin response: %d", page.Code)
		}
		body := page.Body.String()
		online := "false"
		if connection == "Trực tuyến" {
			online = "true"
		}
		for _, want := range []string{
			`data-account="offline-account" data-connected="false" data-quota=""`,
			`data-account="other-account" data-connected="` + online + `" data-quota=""`,
			`data-account="future-account" data-connected="` + online + `" data-quota="limited"`,
			`data-account="past-account" data-connected="` + online + `" data-quota="past"`,
			`data-account="unknown-account" data-connected="` + online + `" data-quota="limited"`,
			`datetime="` + future.UTC().Format(time.RFC3339) + `">` + future.Format("15:04 · 02/01/2006"),
			`datetime="` + past.Format(time.RFC3339) + `">` + past.In(future.Location()).Format("15:04 · 02/01/2006"),
			"Báo hết hạn mức — tạm giữ đến khi xác minh", "Chưa rõ", "Giờ Việt Nam (UTC+7)",
			"Tổng tài khoản", `data-filter="limited"`, `id="account-search"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("expected %q in dashboard", want)
			}
		}
		for _, forbidden := range []string{"sensitive payload text", "bridge-token", "admin-password", "report-future", "tool-device"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("dashboard unexpectedly exposed %q", forbidden)
			}
		}
	}
	verify(srv.Handler(), "Trực tuyến")
	srv.CloseAll()
	restarted, err := relay.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	verify(restarted.Handler(), "Ngoại tuyến")
}
