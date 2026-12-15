package listener

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"musestudio-bridge/internal/protocol"
	"musestudio-bridge/internal/ws"
)

type Config struct {
	RelayURL   string
	Token      string
	DeviceID   string
	QueueDir   string
	PollEvery  time.Duration
	Heartbeat  time.Duration
	WakeCmd    string
	MockMuse   bool
	MockDelay  time.Duration
}

type Listener struct {
	cfg       Config
	inboxDir  string
	procDir   string
	outboxDir string
	sentDir   string
	seenPath  string

	mu      sync.Mutex
	seen    map[string]int64
	wakeMu  sync.Mutex
	ackMu   sync.Mutex
	ackWait map[string]chan protocol.AckPayload
	pongMu  sync.Mutex
	pongCh  map[string]chan time.Time
}

func New(cfg Config) (*Listener, error) {
	if cfg.DeviceID == "" {
		cfg.DeviceID = "muse-node-1"
	}
	if cfg.QueueDir == "" {
		cfg.QueueDir = "./muse_queue"
	}
	if cfg.PollEvery <= 0 {
		cfg.PollEvery = 5 * time.Second
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 25 * time.Second
	}
	if cfg.MockDelay <= 0 {
		cfg.MockDelay = 150 * time.Millisecond
	}

	l := &Listener{
		cfg:       cfg,
		inboxDir:  filepath.Join(cfg.QueueDir, "inbox"),
		procDir:   filepath.Join(cfg.QueueDir, "processing"),
		outboxDir: filepath.Join(cfg.QueueDir, "outbox"),
		sentDir:   filepath.Join(cfg.QueueDir, "sent"),
		seenPath:  filepath.Join(cfg.QueueDir, "seen.json"),
		seen:      make(map[string]int64),
		ackWait:   make(map[string]chan protocol.AckPayload),
		pongCh:    make(map[string]chan time.Time),
	}
	for _, dir := range []string{l.inboxDir, l.procDir, l.outboxDir, l.sentDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	l.loadSeen()
	return l, nil
}

func (l *Listener) loadSeen() {
	raw, err := os.ReadFile(l.seenPath)
	if err != nil {
		return
	}
	var m map[string]int64
	if json.Unmarshal(raw, &m) == nil && m != nil {
		l.seen = m
	}
}

func (l *Listener) saveSeenLocked() {
	raw, err := json.Marshal(l.seen)
	if err != nil {
		return
	}
	tmp := l.seenPath + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, l.seenPath)
	}
}

func BuildWSURL(relayURL, deviceID string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(relayURL))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("invalid relay URL scheme: %s", u.Scheme)
	}
	basePath := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(basePath, "/ws") {
		basePath += "/ws"
	}
	u.Path = basePath
	q := u.Query()
	q.Set("role", "muse")
	q.Set("device_id", deviceID)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (l *Listener) dial(ctx context.Context) (*ws.Conn, error) {
	wsURL, err := BuildWSURL(l.cfg.RelayURL, l.cfg.DeviceID)
	if err != nil {
		return nil, err
	}
	hdr := make(http.Header)
	if l.cfg.Token != "" {
		hdr.Set("Authorization", "Bearer "+l.cfg.Token)
	}
	conn, _, err := ws.Dial(ctx, wsURL, hdr)
	return conn, err
}

func (l *Listener) Run(ctx context.Context) error {
	go l.wakePollLoop(ctx)

	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		conn, err := l.dial(ctx)
		if err != nil {
			log.Printf("listener connect error: %v (retry in %s)", err, backoff)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
			continue
		}
		backoff = time.Second
		log.Printf("listener connected to relay as %s", l.cfg.DeviceID)
		go l.processInboxOnce()
		_ = l.serveConnection(ctx, conn)
		_ = conn.Close()
	}
}

func (l *Listener) serveConnection(ctx context.Context, conn *ws.Conn) error {
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	outErr := make(chan error, 2)

	// Heartbeat loop with active pong liveness check for fast reconnect after VM/network resets
	go func() {
		ticker := time.NewTicker(l.cfg.Heartbeat)
		defer ticker.Stop()
		pongWait := l.cfg.Heartbeat
		if pongWait > 15*time.Second {
			pongWait = 15 * time.Second
		}
		if pongWait < 3*time.Second {
			pongWait = 3 * time.Second
		}
		for {
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
				pingID := protocol.NewID("ping")
				ch := make(chan time.Time, 1)
				l.pongMu.Lock()
				l.pongCh[pingID] = ch
				l.pongMu.Unlock()

				pingEnv := protocol.Envelope{
					ID:     pingID,
					Type:   protocol.TypePing,
					SentAt: protocol.NowRFC3339(),
				}
				raw, _ := json.Marshal(pingEnv)
				if err := conn.WriteText(raw); err != nil {
					l.pongMu.Lock()
					delete(l.pongCh, pingID)
					l.pongMu.Unlock()
					outErr <- err
					return
				}
				select {
				case <-connCtx.Done():
					return
				case <-ch:
				case <-time.After(pongWait):
					l.pongMu.Lock()
					delete(l.pongCh, pingID)
					l.pongMu.Unlock()
					outErr <- errors.New("heartbeat pong timeout")
					return
				}
			}
		}
	}()

	// Outbox dispatcher loop
	go func() {
		ticker := time.NewTicker(400 * time.Millisecond)
		defer ticker.Stop()
		for {
			if err := l.flushOutbox(connCtx, conn); err != nil {
				outErr <- err
				return
			}
			select {
			case <-connCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()

	// Reader loop
	readTimeout := l.cfg.Heartbeat*3 + 10*time.Second
	for {
		if connCtx.Err() != nil {
			return connCtx.Err()
		}
		select {
		case err := <-outErr:
			return err
		default:
		}
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		raw, err := conn.ReadText()
		if err != nil {
			return err
		}
		var env protocol.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		l.handleInbound(conn, env)
	}
}

func (l *Listener) handleInbound(conn *ws.Conn, env protocol.Envelope) {
	switch env.Type {
	case protocol.TypePong:
		l.pongMu.Lock()
		ch := l.pongCh[env.ID]
		delete(l.pongCh, env.ID)
		l.pongMu.Unlock()
		if ch != nil {
			ch <- time.Now()
		}
		return

	case protocol.TypeAck:
		var ack protocol.AckPayload
		if json.Unmarshal(env.Payload, &ack) == nil && ack.AckID != "" {
			l.ackMu.Lock()
			ch := l.ackWait[ack.AckID]
			delete(l.ackWait, ack.AckID)
			l.ackMu.Unlock()
			if ch != nil {
				ch <- ack
			}
		}
		return
	}

	if !protocol.IsToolToMuse(env.Type) {
		return
	}

	l.mu.Lock()
	_, duplicate := l.seen[env.ID]
	if !duplicate {
		safeJob := strings.ReplaceAll(env.JobID, string(filepath.Separator), "_")
		if safeJob == "" {
			safeJob = "job"
		}
		fname := fmt.Sprintf("%d_%s_%s.json", time.Now().UTC().UnixNano(), safeJob, env.ID)
		dest := filepath.Join(l.inboxDir, fname)
		tmp := dest + ".tmp"
		raw, _ := json.MarshalIndent(env, "", "  ")
		if err := os.WriteFile(tmp, raw, 0o600); err != nil {
			l.mu.Unlock()
			log.Printf("write inbox error: %v", err)
			return
		}
		if err := os.Rename(tmp, dest); err != nil {
			_ = os.Remove(tmp)
			l.mu.Unlock()
			log.Printf("rename inbox error: %v", err)
			return
		}
		l.seen[env.ID] = time.Now().UTC().Unix()
		l.saveSeenLocked()
	}
	l.mu.Unlock()

	status := "delivered"
	if duplicate {
		status = "duplicate"
	}
	ackEnv, _ := protocol.MakeAck(env.ID, status, "")
	if raw, err := json.Marshal(ackEnv); err == nil {
		_ = conn.WriteText(raw)
	}
}

func (l *Listener) flushOutbox(ctx context.Context, conn *ws.Conn) error {
	entries, err := os.ReadDir(l.outboxDir)
	if err != nil {
		return nil
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)

	for _, name := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		full := filepath.Join(l.outboxDir, name)
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var env protocol.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		if env.ID == "" {
			env.ID = protocol.NewID("msg")
		}
		if env.SentAt == "" {
			env.SentAt = protocol.NowRFC3339()
		}
		if env.SourceDevice == "" {
			env.SourceDevice = l.cfg.DeviceID
		}

		ch := make(chan protocol.AckPayload, 1)
		l.ackMu.Lock()
		l.ackWait[env.ID] = ch
		l.ackMu.Unlock()

		encoded, _ := json.Marshal(env)
		if err := conn.WriteText(encoded); err != nil {
			l.ackMu.Lock()
			delete(l.ackWait, env.ID)
			l.ackMu.Unlock()
			return err
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
			_ = os.Rename(full, filepath.Join(l.sentDir, name))
		case <-time.After(10 * time.Second):
			l.ackMu.Lock()
			delete(l.ackWait, env.ID)
			l.ackMu.Unlock()
			return errors.New("timeout waiting relay ack for outbox item")
		}
	}
	return nil
}

func (l *Listener) wakePollLoop(ctx context.Context) {
	ticker := time.NewTicker(l.cfg.PollEvery)
	defer ticker.Stop()

	fastTick := time.NewTicker(150 * time.Millisecond)
	defer fastTick.Stop()

	for {
		if l.cfg.MockMuse {
			select {
			case <-ctx.Done():
				return
			case <-fastTick.C:
				l.processInboxOnce()
			}
		} else {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				l.processInboxOnce()
			}
		}
	}
}

func (l *Listener) processInboxOnce() {
	l.wakeMu.Lock()
	defer l.wakeMu.Unlock()

	entries, err := os.ReadDir(l.inboxDir)
	if err != nil {
		return
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			files = append(files, e.Name())
		}
	}
	if len(files) == 0 {
		return
	}
	sort.Strings(files)

	if l.cfg.MockMuse {
		for _, name := range files {
			l.runMockJob(name)
		}
		return
	}

	if strings.TrimSpace(l.cfg.WakeCmd) == "" {
		return
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/C", l.cfg.WakeCmd)
	} else {
		cmd = exec.Command("sh", "-c", l.cfg.WakeCmd)
	}
	cmd.Env = append(os.Environ(),
		"MUSE_DEVICE_ID="+l.cfg.DeviceID,
		"MUSE_INBOX_DIR="+l.inboxDir,
		"MUSE_OUTBOX_DIR="+l.outboxDir,
		"MUSE_PENDING_COUNT="+strconv.Itoa(len(files)),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		log.Printf("wake-cmd failed: %v | %s", err, strings.TrimSpace(string(out)))
	}
}

func (l *Listener) writeOutboxEnvelope(env protocol.Envelope) error {
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	fname := fmt.Sprintf("%d_%s_%s.json", time.Now().UTC().UnixNano(), env.JobID, env.ID)
	dest := filepath.Join(l.outboxDir, fname)
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

func (l *Listener) runMockJob(name string) {
	src := filepath.Join(l.inboxDir, name)
	proc := filepath.Join(l.procDir, name)
	if err := os.Rename(src, proc); err != nil {
		return
	}
	raw, err := os.ReadFile(proc)
	if err != nil {
		return
	}
	var env protocol.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return
	}
	jobID := env.JobID
	if jobID == "" {
		jobID = "job-mock"
	}

	emitStatus := func(stage string, progress int, msg string) {
		p, _ := json.Marshal(map[string]any{
			"stage":         stage,
			"progress":      progress,
			"message":       msg,
			"source_device": l.cfg.DeviceID,
		})
		_ = l.writeOutboxEnvelope(protocol.Envelope{
			ID:           protocol.NewID("st"),
			Type:         protocol.TypeJobStatus,
			JobID:        jobID,
			SourceDevice: l.cfg.DeviceID,
			SentAt:       protocol.NowRFC3339(),
			Payload:      p,
		})
	}

	emitStatus("rendering", 65, "Mock Muse đang tạo video")
	time.Sleep(l.cfg.MockDelay)
	emitStatus("uploading_drive", 90, "Mock Muse đang upload Google Drive")
	time.Sleep(l.cfg.MockDelay)

	suffix := strings.ReplaceAll(strings.TrimPrefix(jobID, "job-"), "-", "")
	for len(suffix) < 12 {
		suffix += "123456789012"
	}
	fileID := "1MockDrive" + suffix[:12]
	resPayload, _ := json.Marshal(map[string]any{
		"drive_file_id":  fileID,
		"drive_url":      "https://drive.google.com/file/d/" + fileID + "/view?usp=sharing",
		"drive_filename": "muse_mock_" + jobID + ".mp4",
		"duration_secs":  30.0,
		"caption_tagged": "<caption>Video mô phỏng từ Muse Bridge #mock</caption>",
		"caption_plain":  "Video mô phỏng từ Muse Bridge #mock",
		"source_device":  l.cfg.DeviceID,
	})
	_ = l.writeOutboxEnvelope(protocol.Envelope{
		ID:           protocol.NewID("res"),
		Type:         protocol.TypeJobResult,
		JobID:        jobID,
		SourceDevice: l.cfg.DeviceID,
		SentAt:       protocol.NowRFC3339(),
		Payload:      resPayload,
	})
	_ = os.Rename(proc, filepath.Join(l.sentDir, "in_"+name))
}

type BenchmarkReport struct {
	Count int       `json:"count"`
	MinMs float64   `json:"min_ms"`
	P50Ms float64   `json:"p50_ms"`
	P95Ms float64   `json:"p95_ms"`
	MaxMs float64   `json:"max_ms"`
	AllMs []float64 `json:"all_ms"`
}

func (l *Listener) BenchmarkPings(ctx context.Context, count int) (BenchmarkReport, error) {
	if count <= 0 {
		count = 20
	}
	conn, err := l.dial(ctx)
	if err != nil {
		return BenchmarkReport{}, err
	}
	defer conn.Close()

	go func() {
		for {
			raw, err := conn.ReadText()
			if err != nil {
				return
			}
			var env protocol.Envelope
			if json.Unmarshal(raw, &env) == nil && env.Type == protocol.TypePong {
				l.pongMu.Lock()
				ch := l.pongCh[env.ID]
				delete(l.pongCh, env.ID)
				l.pongMu.Unlock()
				if ch != nil {
					ch <- time.Now()
				}
			}
		}
	}()

	samples := make([]float64, 0, count)
	for i := 0; i < count; i++ {
		id := protocol.NewID("bench")
		ch := make(chan time.Time, 1)
		l.pongMu.Lock()
		l.pongCh[id] = ch
		l.pongMu.Unlock()

		start := time.Now()
		raw, _ := json.Marshal(protocol.Envelope{
			ID:     id,
			Type:   protocol.TypePing,
			SentAt: protocol.NowRFC3339(),
		})
		if err := conn.WriteText(raw); err != nil {
			return BenchmarkReport{}, err
		}
		select {
		case done := <-ch:
			samples = append(samples, float64(done.Sub(start).Microseconds())/1000.0)
		case <-time.After(10 * time.Second):
			return BenchmarkReport{}, fmt.Errorf("ping %d timed out", i+1)
		case <-ctx.Done():
			return BenchmarkReport{}, ctx.Err()
		}
	}

	sorted := make([]float64, len(samples))
	copy(sorted, samples)
	sort.Float64s(sorted)
	p50Idx := (len(sorted) - 1) * 50 / 100
	p95Idx := (len(sorted) - 1) * 95 / 100
	return BenchmarkReport{
		Count: len(sorted),
		MinMs: sorted[0],
		P50Ms: sorted[p50Idx],
		P95Ms: sorted[p95Idx],
		MaxMs: sorted[len(sorted)-1],
		AllMs: samples,
	}, nil
}
