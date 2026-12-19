package store

import (
	"encoding/json"
	"regexp"
	"time"

	"musestudio-bridge/internal/protocol"
)

// time.Parse alone accepts some invalid timezone offsets and non-RFC3339 forms.
var quotaResetFormat = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

// VideoQuotaReport is the last weekly-limit report received from a Muse device.
// A zero reset time means the device did not provide a usable timestamp.
type VideoQuotaReport struct {
	ReportedAt time.Time `json:"reported_at"`
	ResetAt    time.Time `json:"reset_at,omitzero"`
}

func videoQuotaReport(env protocol.Envelope, now time.Time) (VideoQuotaReport, bool) {
	if env.Type != protocol.TypeJobFailed || env.SourceDevice == "" {
		return VideoQuotaReport{}, false
	}
	var payload struct {
		ErrorCode string          `json:"error_code"`
		ResetAt   json.RawMessage `json:"quota_reset_at"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil || payload.ErrorCode != "video_weekly_limit" {
		return VideoQuotaReport{}, false
	}
	report := VideoQuotaReport{ReportedAt: now}
	var raw string
	if json.Unmarshal(payload.ResetAt, &raw) == nil && quotaResetFormat.MatchString(raw) {
		if resetAt, err := time.Parse(time.RFC3339, raw); err == nil {
			report.ResetAt = resetAt.UTC()
		}
	}
	return report, true
}

func (s *QueueStore) VideoQuotaReports() map[string]VideoQuotaReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	reports := make(map[string]VideoQuotaReport, len(s.state.VideoQuotaReports))
	for id, report := range s.state.VideoQuotaReports {
		reports[id] = report
	}
	return reports
}
