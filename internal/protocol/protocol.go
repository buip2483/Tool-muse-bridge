package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

const (
	TypeJobPrepare   = "job_prepare"
	TypeJobSubmit    = "job_submit"
	TypeJobRevise    = "job_revise"
	TypeJobStatus    = "job_status"
	TypeJobResult    = "job_result"
	TypeJobFailed    = "job_failed"
	TypeCaptionReady = "caption_ready"
	TypePresence     = "presence"
	TypePing         = "ping"
	TypePong         = "pong"
	TypeAck          = "ack"
)

type Envelope struct {
	ID           string          `json:"id"`
	Type         string          `json:"type"`
	JobID        string          `json:"job_id,omitempty"`
	TargetDevice string          `json:"target_device,omitempty"`
	SourceDevice string          `json:"source_device,omitempty"`
	SentAt       string          `json:"sent_at,omitempty"`
	ExpiresAt    string          `json:"expires_at,omitempty"`
	Payload      json.RawMessage `json:"payload,omitempty"`
}

type AckPayload struct {
	AckID  string `json:"ack_id"`
	Status string `json:"status"` // received | delivered | duplicate | expired | rejected
	Reason string `json:"reason,omitempty"`
}

type PongPayload struct {
	ToolOnline        bool     `json:"tool_online"`
	MuseOnline        bool     `json:"muse_online"`
	OnlineMuseDevices []string `json:"online_muse_devices,omitempty"`
	ServerTime        string   `json:"server_time"`
}

type PresencePayload struct {
	ToolOnline        bool     `json:"tool_online"`
	MuseOnline        bool     `json:"muse_online"`
	OnlineMuseDevices []string `json:"online_muse_devices,omitempty"`
	ServerTime        string   `json:"server_time"`
}

func NewID(prefix string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return prefix + "_" + time.Now().UTC().Format("20060102150405.000000")
	}
	return prefix + "_" + hex.EncodeToString(buf[:])
}

func NowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func IsExpired(env Envelope, now time.Time) bool {
	if env.ExpiresAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, env.ExpiresAt)
	if err != nil {
		t, err = time.Parse(time.RFC3339, env.ExpiresAt)
		if err != nil {
			return false
		}
	}
	return now.After(t)
}

func IsToolToMuse(msgType string) bool {
	switch msgType {
	case TypeJobPrepare, TypeJobSubmit, TypeJobRevise:
		return true
	default:
		return false
	}
}

func IsMuseToTool(msgType string) bool {
	switch msgType {
	case TypeJobStatus, TypeJobResult, TypeJobFailed, TypeCaptionReady:
		return true
	default:
		return false
	}
}

func MakeAck(ackID, status, reason string) (Envelope, error) {
	raw, err := json.Marshal(AckPayload{
		AckID:  ackID,
		Status: status,
		Reason: reason,
	})
	if err != nil {
		return Envelope{}, err
	}
	return Envelope{
		ID:      NewID("ack"),
		Type:    TypeAck,
		SentAt:  NowRFC3339(),
		Payload: raw,
	}, nil
}
