package relay

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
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
	mu        sync.Mutex
	peers     map[string]*peerConn // "tool" | "muse"
}

func NewServer(cfg Config) (*Server, error) {
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 25 * time.Second
	}
	st, err := store.NewQueueStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:       cfg,
		store:     st,
		startedAt: time.Now().UTC(),
		peers:     make(map[string]*peerConn),
	}, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/ws", s.handleWS)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	toolOnline := s.peers["tool"] != nil
	museOnline := s.peers["muse"] != nil
	s.mu.Unlock()
	toMuse, toTool := s.store.Counts()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":             true,
		"app":            "MuseBridgeRelay",
		"version":        "1.0.0",
		"tool_connected": toolOnline,
		"muse_connected": museOnline,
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
	s.mu.Lock()
	prev := s.peers[role]
	s.peers[role] = peer
	s.mu.Unlock()
	if prev != nil {
		_ = prev.conn.Close()
	}

	defer func() {
		s.mu.Lock()
		if s.peers[role] == peer {
			delete(s.peers, role)
		}
		s.mu.Unlock()
		_ = conn.Close()
	}()

	inboundDir := store.DirToTool
	if role == "muse" {
		inboundDir = store.DirToMuse
	}

	// Flush pending messages stored while this role was offline.
	for _, pending := range s.store.Pending(inboundDir) {
		if err := sendEnvelope(conn, pending); err != nil {
			return
		}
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

func (s *Server) getPeer(role string) *peerConn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peers[role]
}

func (s *Server) dispatchInbound(peer *peerConn, inboundDir string, env protocol.Envelope) {
	switch env.Type {
	case protocol.TypePing:
		s.mu.Lock()
		toolOnline := s.peers["tool"] != nil
		museOnline := s.peers["muse"] != nil
		s.mu.Unlock()
		payload, _ := json.Marshal(protocol.PongPayload{
			ToolOnline: toolOnline,
			MuseOnline: museOnline,
			ServerTime: protocol.NowRFC3339(),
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
		if target := s.getPeer("muse"); target != nil {
			_ = sendEnvelope(target.conn, env)
		}
		return
	}

	if peer.role == "muse" && protocol.IsMuseToTool(env.Type) {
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
		if target := s.getPeer("tool"); target != nil {
			_ = sendEnvelope(target.conn, env)
		}
		return
	}

	s.sendAck(peer.conn, env.ID, "rejected", "unsupported message type for role")
}

func (s *Server) CloseAll() {
	s.mu.Lock()
	peers := make([]*peerConn, 0, len(s.peers))
	for _, p := range s.peers {
		peers = append(peers, p)
	}
	s.peers = make(map[string]*peerConn)
	s.mu.Unlock()
	for _, p := range peers {
		_ = p.conn.Close()
	}
}
