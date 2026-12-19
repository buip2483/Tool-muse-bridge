package relay

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"musestudio-bridge/internal/protocol"
	"musestudio-bridge/internal/store"
	"musestudio-bridge/internal/ws"
)

type Config struct {
	SharedToken    string
	ToolToken      string
	MuseToken      string
	RevokedDevices map[string]bool
	Heartbeat      time.Duration
	DataDir        string
	DownloadsDir   string
	AdminPassword  string
	AdminAccounts  []string
}

type peerConn struct {
	role     string
	deviceID string
	conn     *ws.Conn
}

type Server struct {
	cfg       Config
	store     *store.QueueStore
	startedAt time.Time
	adminCSRF string
	mu        sync.Mutex
	toolPeer  *peerConn
	musePeers map[string]*peerConn // keyed by deviceID
}

func NewServer(cfg Config) (*Server, error) {
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 25 * time.Second
	}
	st, err := store.NewQueueStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	var csrf [32]byte
	if strings.TrimSpace(cfg.AdminPassword) != "" {
		if _, err := rand.Read(csrf[:]); err != nil {
			return nil, err
		}
	}
	return &Server{
		adminCSRF: hex.EncodeToString(csrf[:]),
		cfg:       cfg,
		store:     st,
		startedAt: time.Now().UTC(),
		musePeers: make(map[string]*peerConn),
	}, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/downloads/", s.handleDownloads)
	mux.HandleFunc("/admin/{$}", s.handleAdmin)
	mux.HandleFunc("/admin/content", s.handleAdminContent)
	mux.HandleFunc("/admin/copy", s.handleAdminCopy)
	mux.HandleFunc("/admin/clipboard.js", s.handleAdminClipboard)
	mux.HandleFunc("/admin/ui.css", s.handleAdminCSS)
	return mux
}

var allowedDownloads = map[string]bool{
	"muse-bridge-listener-linux-amd64":       true,
	"muse-bridge-listener-linux-arm64":       true,
	"muse-bridge-listener-windows-amd64.exe": true,
}

func (s *Server) handleDownloads(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/downloads/")
	if !allowedDownloads[name] {
		http.NotFound(w, r)
		return
	}
	candidates := []string{}
	if strings.TrimSpace(s.cfg.DownloadsDir) != "" {
		candidates = append(candidates, filepath.Join(s.cfg.DownloadsDir, name))
	}
	candidates = append(candidates,
		filepath.Join("/usr/local/share/muse-bridge-downloads", name),
		filepath.Join(".", "dist", name),
	)
	for _, fullPath := range candidates {
		info, err := os.Stat(fullPath)
		if err == nil && !info.IsDir() {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", "attachment; filename=\""+name+"\"")
			http.ServeFile(w, r, fullPath)
			return
		}
	}
	http.NotFound(w, r)
}

func (s *Server) onlineMuseDevicesLocked() []string {
	devices := make([]string, 0, len(s.musePeers))
	for id := range s.musePeers {
		devices = append(devices, id)
	}
	sort.Strings(devices)
	return devices
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	toolOnline := s.toolPeer != nil
	museDevices := s.onlineMuseDevicesLocked()
	s.mu.Unlock()
	museOnline := len(museDevices) > 0
	toMuse, toTool := s.store.Counts()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":             true,
		"app":            "MuseBridgeRelay",
		"version":        "1.1.0",
		"tool_connected": toolOnline,
		"muse_connected": museOnline,
		"muse_devices":   museDevices,
		"muse_count":     len(museDevices),
		"queued_to_muse": toMuse,
		"queued_to_tool": toTool,
		"uptime_secs":    int(time.Since(s.startedAt).Seconds()),
	})
}

func tokenMatch(provided, expected string) bool {
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func (s *Server) authorize(role, token, deviceID string) (int, string) {
	if deviceID != "" && s.cfg.RevokedDevices[deviceID] {
		return http.StatusForbidden, "device revoked"
	}
	expectedRoleToken := s.cfg.ToolToken
	if role == "muse" {
		expectedRoleToken = s.cfg.MuseToken
	}
	if s.cfg.SharedToken == "" && s.cfg.ToolToken == "" && s.cfg.MuseToken == "" {
		return http.StatusOK, ""
	}
	if tokenMatch(token, expectedRoleToken) || tokenMatch(token, s.cfg.SharedToken) {
		return http.StatusOK, ""
	}
	return http.StatusUnauthorized, "unauthorized"
}

func extractToken(r *http.Request) string {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	role := strings.TrimSpace(r.URL.Query().Get("role"))
	if role != "tool" && role != "muse" {
		http.Error(w, "role must be tool or muse", http.StatusBadRequest)
		return
	}
	deviceID := strings.TrimSpace(r.URL.Query().Get("device_id"))
	if role == "muse" && deviceID == "" {
		deviceID = "muse-default"
	}
	token := extractToken(r)
	if code, msg := s.authorize(role, token, deviceID); code != http.StatusOK {
		http.Error(w, msg, code)
		return
	}

	conn, err := ws.Upgrade(w, r)
	if err != nil {
		log.Printf("ws upgrade error (%s): %v", role, err)
		return
	}

	peer := &peerConn{role: role, deviceID: deviceID, conn: conn}
	var prev *peerConn
	s.mu.Lock()
	if role == "tool" {
		prev = s.toolPeer
		s.toolPeer = peer
	} else {
		prev = s.musePeers[deviceID]
		s.musePeers[deviceID] = peer
	}
	s.mu.Unlock()
	if prev != nil {
		_ = prev.conn.Close()
	}

	defer func() {
		s.mu.Lock()
		changed := false
		if role == "tool" {
			if s.toolPeer == peer {
				s.toolPeer = nil
			}
		} else if s.musePeers[deviceID] == peer {
			delete(s.musePeers, deviceID)
			changed = true
		}
		s.mu.Unlock()
		_ = conn.Close()
		if changed {
			s.notifyToolPresence()
		}
	}()

	inboundDir := store.DirToTool
	var pending []protocol.Envelope
	if role == "muse" {
		inboundDir = store.DirToMuse
		pending = s.store.PendingForDevice(inboundDir, deviceID)
	} else {
		pending = s.store.Pending(inboundDir)
	}

	// Flush pending messages stored while this peer was offline.
	for _, item := range pending {
		if err := sendEnvelope(conn, item); err != nil {
			return
		}
	}

	if role == "tool" {
		s.sendPresenceTo(conn)
	} else {
		s.notifyToolPresence()
	}

	stopHB := make(chan struct{})
	defer close(stopHB)
	go func() {
		ticker := time.NewTicker(s.cfg.Heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stopHB:
				return
			case <-ticker.C:
				if err := conn.WritePing([]byte("hb")); err != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()

	readTimeout := s.cfg.Heartbeat*3 + 10*time.Second
	for {
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		raw, err := conn.ReadText()
		if err != nil {
			return
		}
		var env protocol.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		s.dispatchInbound(peer, inboundDir, env)
	}
}

func sendEnvelope(conn *ws.Conn, env protocol.Envelope) error {
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	return conn.WriteText(raw)
}

func (s *Server) sendAck(conn *ws.Conn, ackID, status, reason string) {
	if ackID == "" {
		return
	}
	ackEnv, err := protocol.MakeAck(ackID, status, reason)
	if err != nil {
		return
	}
	_ = sendEnvelope(conn, ackEnv)
}

func (s *Server) sendPresenceTo(conn *ws.Conn) {
	if conn == nil {
		return
	}
	s.mu.Lock()
	toolOnline := s.toolPeer != nil
	museDevices := s.onlineMuseDevicesLocked()
	s.mu.Unlock()
	payload, _ := json.Marshal(protocol.PresencePayload{
		ToolOnline:        toolOnline,
		MuseOnline:        len(museDevices) > 0,
		OnlineMuseDevices: museDevices,
		ServerTime:        protocol.NowRFC3339(),
	})
	_ = sendEnvelope(conn, protocol.Envelope{
		ID:      protocol.NewID("pres"),
		Type:    protocol.TypePresence,
		SentAt:  protocol.NowRFC3339(),
		Payload: payload,
	})
}

func (s *Server) notifyToolPresence() {
	s.mu.Lock()
	tool := s.toolPeer
	s.mu.Unlock()
	if tool != nil {
		s.sendPresenceTo(tool.conn)
	}
}

func (s *Server) getToolPeer() *peerConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toolPeer
}

func (s *Server) getMusePeer(targetDevice string) *peerConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	if targetDevice != "" {
		return s.musePeers[targetDevice]
	}
	if len(s.musePeers) == 0 {
		return nil
	}
	devices := s.onlineMuseDevicesLocked()
	return s.musePeers[devices[0]]
}

func (s *Server) dispatchInbound(peer *peerConn, inboundDir string, env protocol.Envelope) {
	switch env.Type {
	case protocol.TypePing:
		s.mu.Lock()
		toolOnline := s.toolPeer != nil
		museDevices := s.onlineMuseDevicesLocked()
		s.mu.Unlock()
		payload, _ := json.Marshal(protocol.PongPayload{
			ToolOnline:        toolOnline,
			MuseOnline:        len(museDevices) > 0,
			OnlineMuseDevices: museDevices,
			ServerTime:        protocol.NowRFC3339(),
		})
		_ = sendEnvelope(peer.conn, protocol.Envelope{
			ID:      env.ID,
			Type:    protocol.TypePong,
			SentAt:  protocol.NowRFC3339(),
			Payload: payload,
		})
		return

	case protocol.TypeAck:
		var ack protocol.AckPayload
		if err := json.Unmarshal(env.Payload, &ack); err == nil && ack.AckID != "" {
			s.store.Ack(inboundDir, ack.AckID)
		}
		return
	}

	if protocol.IsExpired(env, time.Now().UTC()) {
		s.sendAck(peer.conn, env.ID, "expired", "message expired")
		return
	}

	if peer.role == "tool" && protocol.IsToolToMuse(env.Type) {
		env.SourceDevice = peer.deviceID
		dup, err := s.store.Enqueue(store.DirToMuse, env)
		if err != nil {
			s.sendAck(peer.conn, env.ID, "rejected", err.Error())
			return
		}
		if dup {
			s.sendAck(peer.conn, env.ID, "duplicate", "already seen")
			return
		}
		s.sendAck(peer.conn, env.ID, "received", "")
		if target := s.getMusePeer(strings.TrimSpace(env.TargetDevice)); target != nil {
			_ = sendEnvelope(target.conn, env)
		}
		return
	}

	if peer.role == "muse" && protocol.IsMuseToTool(env.Type) {
		env.SourceDevice = peer.deviceID
		dup, err := s.store.Enqueue(store.DirToTool, env)
		if err != nil {
			s.sendAck(peer.conn, env.ID, "rejected", err.Error())
			return
		}
		if dup {
			s.sendAck(peer.conn, env.ID, "duplicate", "already seen")
			return
		}
		s.sendAck(peer.conn, env.ID, "received", "")
		if target := s.getToolPeer(); target != nil {
			_ = sendEnvelope(target.conn, env)
		}
		return
	}

	s.sendAck(peer.conn, env.ID, "rejected", "unsupported message type for role")
}

func (s *Server) CloseAll() {
	s.mu.Lock()
	var peers []*peerConn
	if s.toolPeer != nil {
		peers = append(peers, s.toolPeer)
		s.toolPeer = nil
	}
	for _, p := range s.musePeers {
		peers = append(peers, p)
	}
	s.musePeers = make(map[string]*peerConn)
	s.mu.Unlock()
	for _, p := range peers {
		_ = p.conn.Close()
	}
}
