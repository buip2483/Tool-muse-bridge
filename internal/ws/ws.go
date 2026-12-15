package ws

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	opContinuation byte = 0x0
	opText         byte = 0x1
	opBinary       byte = 0x2
	opClose        byte = 0x8
	opPing         byte = 0x9
	opPong         byte = 0xA

	wsGUID              = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	defaultMaxFrameSize = 2 * 1024 * 1024 // 2 MiB
)

var ErrClosed = errors.New("websocket closed")

type Conn struct {
	netConn  net.Conn
	br       *bufio.Reader
	isClient bool
	writeMu  sync.Mutex
	closeMu  sync.Mutex
	closed   bool
	maxSize  uint64
}

func computeAccept(key string) string {
	h := sha1.New()
	h.Write([]byte(strings.TrimSpace(key) + wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// Upgrade upgrades an HTTP server request to an RFC 6455 WebSocket connection.
func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "upgrade required", http.StatusBadRequest)
		return nil, errors.New("missing Upgrade: websocket")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, errors.New("missing Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return nil, errors.New("response writer does not implement http.Hijacker")
	}
	netConn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	accept := computeAccept(key)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil {
		netConn.Close()
		return nil, err
	}
	if err := rw.Flush(); err != nil {
		netConn.Close()
		return nil, err
	}
	return &Conn{
		netConn:  netConn,
		br:       rw.Reader,
		isClient: false,
		maxSize:  defaultMaxFrameSize,
	}, nil
}

// Dial establishes an RFC 6455 WebSocket client connection over ws:// or wss://.
func Dial(ctx context.Context, rawURL string, headers http.Header) (*Conn, *http.Response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, err
	}
	var useTLS bool
	switch strings.ToLower(u.Scheme) {
	case "ws":
		useTLS = false
	case "wss":
		useTLS = true
	default:
		return nil, nil, fmt.Errorf("unsupported websocket scheme: %s", u.Scheme)
	}

	host := u.Host
	if !strings.Contains(host, ":") {
		if useTLS {
			host += ":443"
		} else {
			host += ":80"
		}
	}

	dialer := &net.Dialer{Timeout: 15 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, nil, err
	}

	if useTLS {
		serverName := u.Hostname()
		tlsConn := tls.Client(rawConn, &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12})
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			rawConn.Close()
			return nil, nil, err
		}
		rawConn = tlsConn
	}

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		rawConn.Close()
		return nil, nil, err
	}
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	reqPath := u.EscapedPath()
	if reqPath == "" {
		reqPath = "/"
	}
	if u.RawQuery != "" {
		reqPath += "?" + u.RawQuery
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		rawConn.Close()
		return nil, nil, err
	}
	req.RequestURI = reqPath
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", wsKey)

	if err := req.Write(rawConn); err != nil {
		rawConn.Close()
		return nil, nil, err
	}

	br := bufio.NewReader(rawConn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		rawConn.Close()
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		rawConn.Close()
		return nil, resp, fmt.Errorf("unexpected handshake status %d", resp.StatusCode)
	}
	if strings.TrimSpace(resp.Header.Get("Sec-WebSocket-Accept")) != computeAccept(wsKey) {
		rawConn.Close()
		return nil, resp, errors.New("invalid Sec-WebSocket-Accept")
	}

	return &Conn{
		netConn:  rawConn,
		br:       br,
		isClient: true,
		maxSize:  defaultMaxFrameSize,
	}, resp, nil
}

func (c *Conn) SetReadDeadline(t time.Time) error {
	return c.netConn.SetReadDeadline(t)
}

func (c *Conn) Close() error {
	c.closeMu.Lock()
	if c.closed {
		c.closeMu.Unlock()
		return nil
	}
	c.closed = true
	c.closeMu.Unlock()
	_ = c.writeFrame(opClose, nil)
	return c.netConn.Close()
}

func (c *Conn) WriteText(data []byte) error {
	return c.writeFrame(opText, data)
}

func (c *Conn) WritePing(data []byte) error {
	return c.writeFrame(opPing, data)
}

func (c *Conn) WritePong(data []byte) error {
	return c.writeFrame(opPong, data)
}

func (c *Conn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	c.closeMu.Lock()
	isClosed := c.closed && opcode != opClose
	c.closeMu.Unlock()
	if isClosed {
		return ErrClosed
	}

	_ = c.netConn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	defer func() { _ = c.netConn.SetWriteDeadline(time.Time{}) }()

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	n := len(payload)
	idx := 2
	maskBit := byte(0)
	if c.isClient {
		maskBit = 0x80
	}

	switch {
	case n <= 125:
		hdr[1] = maskBit | byte(n)
	case n <= 65535:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}

	var maskKey [4]byte
	if c.isClient {
		if _, err := rand.Read(maskKey[:]); err != nil {
			return err
		}
		copy(hdr[idx:idx+4], maskKey[:])
		idx += 4
	}

	if _, err := c.netConn.Write(hdr[:idx]); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	if c.isClient {
		masked := make([]byte, n)
		for i := 0; i < n; i++ {
			masked[i] = payload[i] ^ maskKey[i%4]
		}
		_, err := c.netConn.Write(masked)
		return err
	}
	_, err := c.netConn.Write(payload)
	return err
}

func (c *Conn) readSingleFrame() (fin bool, opcode byte, payload []byte, err error) {
	var first2 [2]byte
	if _, err = io.ReadFull(c.br, first2[:]); err != nil {
		return false, 0, nil, err
	}
	fin = (first2[0] & 0x80) != 0
	opcode = first2[0] & 0x0F
	masked := (first2[1] & 0x80) != 0
	length := uint64(first2[1] & 0x7F)

	if length == 126 {
		var ext [2]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	if length > c.maxSize {
		return false, 0, nil, fmt.Errorf("frame size %d exceeds max %d", length, c.maxSize)
	}

	var maskKey [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}

	payload = make([]byte, length)
	if length > 0 {
		if _, err = io.ReadFull(c.br, payload); err != nil {
			return false, 0, nil, err
		}
		if masked {
			for i := uint64(0); i < length; i++ {
				payload[i] ^= maskKey[i%4]
			}
		}
	}
	return fin, opcode, payload, nil
}

// ReadText reads the next complete text/binary message, handling control frames (ping/pong/close) automatically.
func (c *Conn) ReadText() ([]byte, error) {
	var msgBuf []byte
	var activeOpcode byte

	for {
		fin, opcode, payload, err := c.readSingleFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case opPing:
			_ = c.WritePong(payload)
			continue
		case opPong:
			continue
		case opClose:
			_ = c.Close()
			return nil, ErrClosed
		case opText, opBinary:
			if fin {
				return payload, nil
			}
			activeOpcode = opcode
			msgBuf = append(msgBuf[:0], payload...)
		case opContinuation:
			if activeOpcode == 0 {
				continue
			}
			if uint64(len(msgBuf)+len(payload)) > c.maxSize {
				return nil, errors.New("fragmented message exceeds max size")
			}
			msgBuf = append(msgBuf, payload...)
			if fin {
				out := make([]byte, len(msgBuf))
				copy(out, msgBuf)
				return out, nil
			}
		default:
			continue
		}
	}
}
