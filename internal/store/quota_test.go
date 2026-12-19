package store

import (
	"encoding/json"
	"testing"
	"time"

	"musestudio-bridge/internal/protocol"
)

func TestVideoQuotaReportReset(t *testing.T) {
	now := time.Date(2026, 12, 19, 7, 30, 0, 0, time.UTC)
	for _, tc := range []struct{ name, payload, wantUTC string }{
		{"missing", `{"error_code":"video_weekly_limit"}`, ""},
		{"null", `{"error_code":"video_weekly_limit","quota_reset_at":null}`, ""},
		{"wrong type", `{"error_code":"video_weekly_limit","quota_reset_at":42}`, ""},
		{"no timezone", `{"error_code":"video_weekly_limit","quota_reset_at":"2026-12-21T07:00:00"}`, ""},
		{"invalid offset", `{"error_code":"video_weekly_limit","quota_reset_at":"2026-12-21T07:00:00+24:00"}`, ""},
		{"invalid date", `{"error_code":"video_weekly_limit","quota_reset_at":"2026-13-21T07:00:00Z"}`, ""},
		{"numeric offset", `{"error_code":"video_weekly_limit","quota_reset_at":"2026-12-21T07:00:00+07:00"}`, "2026-12-21T00:00:00Z"},
		{"utc with fraction", `{"error_code":"video_weekly_limit","quota_reset_at":"2026-12-21T07:00:00.123Z"}`, "2026-12-21T07:00:00.123Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := protocol.Envelope{Type: protocol.TypeJobFailed, SourceDevice: "muse-one", Payload: json.RawMessage(tc.payload)}
			report, ok := videoQuotaReport(env, now)
			if !ok || !report.ReportedAt.Equal(now) {
				t.Fatalf("expected a report at %s, got %+v", now, report)
			}
			if tc.wantUTC == "" {
				if !report.ResetAt.IsZero() {
					t.Fatalf("expected unknown reset; got %s", report.ResetAt)
				}
			} else if reset := report.ResetAt.Format(time.RFC3339Nano); reset != tc.wantUTC {
				t.Fatalf("expected reset %s, got %s", tc.wantUTC, reset)
			}
		})
	}
}
