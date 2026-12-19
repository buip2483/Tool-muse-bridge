package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"musestudio-bridge/internal/protocol"
)

const (
	DirToMuse = "to_muse"
	DirToTool = "to_tool"

	maxSeenEntries = 10000
	seenTTL        = 24 * time.Hour
)

type persistedState struct {
	AdminContent      AdminContent                `json:"admin_content,omitzero"`
	ToMuse            []protocol.Envelope         `json:"to_muse"`
	ToTool            []protocol.Envelope         `json:"to_tool"`
	Seen              map[string]int64            `json:"seen"`
	VideoQuotaReports map[string]VideoQuotaReport `json:"video_quota_reports,omitempty"`
}

type QueueStore struct {
	mu      sync.Mutex
	dataDir string
	state   persistedState
}

func NewQueueStore(dataDir string) (*QueueStore, error) {
	s := &QueueStore{
		dataDir: dataDir,
		state: persistedState{
			Seen: make(map[string]int64),
		},
	}
	if dataDir != "" {
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			return nil, err
		}
		if err := s.load(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *QueueStore) statePath() string {
	return filepath.Join(s.dataDir, "relay_state.json")
}

func (s *QueueStore) load() error {
	raw, err := os.ReadFile(s.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var loaded persistedState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return err
	}
	if loaded.Seen == nil {
		loaded.Seen = make(map[string]int64)
	}
	s.state = loaded
	return nil
}

func (s *QueueStore) saveLocked() error {
	if s.dataDir == "" {
		return nil
	}
	raw, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.statePath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.statePath())
}

func (s *QueueStore) pruneSeenLocked(now time.Time) {
	cutoff := now.Add(-seenTTL).Unix()
	for id, ts := range s.state.Seen {
		if ts < cutoff {
			delete(s.state.Seen, id)
		}
	}
	if len(s.state.Seen) <= maxSeenEntries {
		return
	}
	type pair struct {
		id string
		ts int64
	}
	all := make([]pair, 0, len(s.state.Seen))
	for id, ts := range s.state.Seen {
		all = append(all, pair{id, ts})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ts < all[j].ts })
	excess := len(all) - maxSeenEntries
	for i := 0; i < excess; i++ {
		delete(s.state.Seen, all[i].id)
	}
}

func (s *QueueStore) Enqueue(direction string, env protocol.Envelope) (duplicate bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	s.pruneSeenLocked(now)

	if env.ID != "" {
		if _, exists := s.state.Seen[env.ID]; exists {
			return true, nil
		}
		s.state.Seen[env.ID] = now.Unix()
	}

	var previousReport VideoQuotaReport
	var hadReport, changedReport bool
	if direction == DirToMuse {
		s.state.ToMuse = append(s.state.ToMuse, env)
	} else {
		s.state.ToTool = append(s.state.ToTool, env)
		if report, ok := videoQuotaReport(env, now); ok {
			if s.state.VideoQuotaReports == nil {
				s.state.VideoQuotaReports = make(map[string]VideoQuotaReport)
			}
			previousReport, hadReport = s.state.VideoQuotaReports[env.SourceDevice]
			s.state.VideoQuotaReports[env.SourceDevice] = report
			changedReport = true
		}
	}
	if err := s.saveLocked(); err != nil {
		// A rejected message can be retried; do not leave its queue entry or report in memory.
		if env.ID != "" {
			delete(s.state.Seen, env.ID)
		}
		if direction == DirToMuse {
			s.state.ToMuse = s.state.ToMuse[:len(s.state.ToMuse)-1]
		} else {
			s.state.ToTool = s.state.ToTool[:len(s.state.ToTool)-1]
		}
		if changedReport {
			if hadReport {
				s.state.VideoQuotaReports[env.SourceDevice] = previousReport
			} else {
				delete(s.state.VideoQuotaReports, env.SourceDevice)
			}
		}
		return false, err
	}
	return false, nil
}

func (s *QueueStore) Pending(direction string) []protocol.Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()

	src := s.state.ToTool
	if direction == DirToMuse {
		src = s.state.ToMuse
	}
	out := make([]protocol.Envelope, len(src))
	copy(out, src)
	return out
}

func (s *QueueStore) PendingForDevice(direction, deviceID string) []protocol.Envelope {
	if direction == DirToTool {
		return s.Pending(direction)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]protocol.Envelope, 0, len(s.state.ToMuse))
	for _, env := range s.state.ToMuse {
		if env.TargetDevice == "" || env.TargetDevice == deviceID {
			out = append(out, env)
		}
	}
	return out
}

func (s *QueueStore) Ack(direction, msgID string) bool {
	if msgID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var target *[]protocol.Envelope
	if direction == DirToMuse {
		target = &s.state.ToMuse
	} else {
		target = &s.state.ToTool
	}
	removed := false
	next := make([]protocol.Envelope, 0, len(*target))
	for _, env := range *target {
		if env.ID == msgID {
			removed = true
			continue
		}
		next = append(next, env)
	}
	if !removed {
		return false
	}
	*target = next
	_ = s.saveLocked()
	return true
}

func (s *QueueStore) Counts() (toMuse int, toTool int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.state.ToMuse), len(s.state.ToTool)
}
