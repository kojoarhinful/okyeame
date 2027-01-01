package connectors

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// StreamOptions describes the audio format sent to a live speech stream.
type StreamOptions struct {
	SampleRate int
	Diarize    bool
}

// StreamEvent is one message from a live speech stream. Start, Duration and
// each word's timestamps are seconds from the start of this connection's audio.
type StreamEvent struct {
	Type        string
	Transcript  string
	Words       []Word
	Start       float64
	Duration    float64
	IsFinal     bool
	SpeechFinal bool
}

// AudioStream is a live, bidirectional speech-to-text connection. The caller
// writes raw 16-bit little-endian PCM and receives events through the callback
// passed to OpenStream until Close returns.
type AudioStream interface {
	WriteAudio(pcm []byte) error
	Close() error
}

// StreamEnabled reports whether a direct Deepgram WebSocket stream can be
// opened. The Sprites connector gateway only allows prerecorded REST calls, so
// streaming needs DEEPGRAM_API_KEY (or a test DEEPGRAM_WS_URL).
func (d *Deepgram) StreamEnabled() bool {
	return d != nil && (d.apiKey != "" || d.wsURL != "")
}

// OpenStream connects to Deepgram's realtime transcription WebSocket and
// starts delivering results through onEvent.
func (d *Deepgram) OpenStream(ctx context.Context, opts StreamOptions, onEvent func(StreamEvent)) (AudioStream, error) {
	if !d.StreamEnabled() {
		return nil, errors.New("Deepgram streaming is not configured")
	}
	rawURL := d.wsURL
	if rawURL == "" {
		rawURL = "wss://api.deepgram.com/v1/listen"
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("bad Deepgram stream URL: %w", err)
	}
	q := u.Query()
	q.Set("model", d.model)
	q.Set("encoding", "linear16")
	q.Set("sample_rate", fmt.Sprintf("%d", opts.SampleRate))
	q.Set("channels", "1")
	q.Set("smart_format", "true")
	q.Set("punctuate", "true")
	q.Set("interim_results", "true")
	q.Set("endpointing", "300")
	q.Set("utterance_end_ms", "1200")
	q.Set("filler_words", "false")
	if opts.Diarize {
		q.Set("diarize", "true")
	}
	if d.language != "" && d.language != "auto" {
		q.Set("language", d.language)
	}
	for _, term := range d.keyterms {
		q.Add("keyterm", term)
	}
	u.RawQuery = q.Encode()

	conn, err := dialWebSocket(ctx, u, d.apiKey)
	if err != nil {
		return nil, err
	}
	ws := &dgStream{
		conn:     conn,
		br:       bufio.NewReaderSize(conn, 32*1024),
		onEvent:  onEvent,
		done:     make(chan struct{}),
		closedCh: make(chan struct{}),
	}
	go ws.readLoop()
	return ws, nil
}

func dialWebSocket(ctx context.Context, u *url.URL, apiKey string) (net.Conn, error) {
	host := u.Hostname()
	port := u.Port()
	secure := u.Scheme == "wss" || u.Scheme == "https"
	if port == "" {
		if secure {
			port = "443"
		} else {
			port = "80"
		}
	}
	addr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	var conn net.Conn
	var err error
	if secure {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("connect to Deepgram stream: %w", err)
	}

	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		conn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	path := u.RequestURI()
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\n", path)
	fmt.Fprintf(&b, "Host: %s\r\n", u.Host)
	b.WriteString("Upgrade: websocket\r\n")
	b.WriteString("Connection: Upgrade\r\n")
	fmt.Fprintf(&b, "Sec-WebSocket-Key: %s\r\n", key)
	b.WriteString("Sec-WebSocket-Version: 13\r\n")
	if apiKey != "" {
		fmt.Fprintf(&b, "Authorization: Token %s\r\n", apiKey)
	}
	b.WriteString("\r\n")

	_ = conn.SetDeadline(time.Now().Add(12 * time.Second))
	if _, err := io.WriteString(conn, b.String()); err != nil {
		conn.Close()
		return nil, fmt.Errorf("Deepgram stream handshake: %w", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("Deepgram stream handshake: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		conn.Close()
		return nil, fmt.Errorf("Deepgram stream refused (%s): %s", resp.Status, strings.TrimSpace(string(body)))
	}
	wantAccept := wsAccept(key)
	if got := resp.Header.Get("Sec-WebSocket-Accept"); got != "" && got != wantAccept {
		conn.Close()
		return nil, errors.New("Deepgram stream handshake returned an unexpected accept key")
	}
	_ = conn.SetDeadline(time.Time{})
	// The buffered reader may already hold the first frames. Hand it to the
	// stream by returning a conn wrapper is unnecessary: readLoop owns br.
	// dialWebSocket returns only the conn, so wrap it to keep br.
	return &bufferedConn{Conn: conn, br: br}, nil
}

// bufferedConn keeps handshake bytes that were already buffered so the frame
// reader does not lose them.
type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}

func wsAccept(key string) string {
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

type dgStream struct {
	conn     net.Conn
	br       *bufio.Reader
	onEvent  func(StreamEvent)
	writeMu  sync.Mutex
	done     chan struct{} // read loop exited
	closedCh chan struct{}
	closeOne sync.Once
}

func (s *dgStream) readLoop() {
	defer close(s.done)
	var msgBuf []byte
	msgOpcode := byte(0)
	for {
		fin, opcode, payload, err := readWSFrame(s.br)
		if err != nil {
			return
		}
		switch opcode {
		case 0x8: // close
			s.writeFrame(0x8, nil)
			return
		case 0x9: // ping
			s.writeFrame(0xA, payload)
			continue
		case 0xA: // pong
			continue
		case 0x1, 0x2:
			msgOpcode = opcode
			msgBuf = append(msgBuf[:0], payload...)
			if fin {
				s.handleMessage(msgOpcode, msgBuf)
			}
		case 0x0:
			if msgOpcode == 0 {
				continue
			}
			msgBuf = append(msgBuf, payload...)
			if len(msgBuf) > 4<<20 {
				return
			}
			if fin {
				s.handleMessage(msgOpcode, msgBuf)
				msgBuf = msgBuf[:0]
				msgOpcode = 0
			}
		}
	}
}

func (s *dgStream) handleMessage(opcode byte, data []byte) {
	if opcode != 0x1 || s.onEvent == nil {
		return
	}
	var msg struct {
		Type        string  `json:"type"`
		Start       float64 `json:"start"`
		Duration    float64 `json:"duration"`
		IsFinal     bool    `json:"is_final"`
		SpeechFinal bool    `json:"speech_final"`
		Channel     struct {
			Alternatives []struct {
				Transcript string `json:"transcript"`
				Words      []Word `json:"words"`
			} `json:"alternatives"`
		} `json:"channel"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	if msg.Type != "Results" {
		return
	}
	ev := StreamEvent{
		Type:        msg.Type,
		Start:       msg.Start,
		Duration:    msg.Duration,
		IsFinal:     msg.IsFinal,
		SpeechFinal: msg.SpeechFinal,
	}
	if len(msg.Channel.Alternatives) > 0 {
		alt := msg.Channel.Alternatives[0]
		ev.Transcript = strings.TrimSpace(alt.Transcript)
		ev.Words = alt.Words
	}
	s.onEvent(ev)
}

func (s *dgStream) WriteAudio(pcm []byte) error {
	if len(pcm) == 0 {
		return nil
	}
	select {
	case <-s.done:
		return errors.New("Deepgram stream is closed")
	default:
	}
	if err := s.writeFrame(0x2, pcm); err != nil {
		return err
	}
	return nil
}

func (s *dgStream) writeFrame(opcode byte, payload []byte) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	err := writeWSFrame(s.conn, opcode, payload)
	_ = s.conn.SetWriteDeadline(time.Time{})
	return err
}

func (s *dgStream) Close() error {
	s.closeOne.Do(func() {
		_ = s.writeFrame(0x1, []byte(`{"type":"CloseStream"}`))
		select {
		case <-s.done:
		case <-time.After(1200 * time.Millisecond):
		}
		_ = s.conn.Close()
		<-s.done
		close(s.closedCh)
	})
	return nil
}

func writeWSFrame(w io.Writer, opcode byte, payload []byte) error {
	var header [14]byte
	header[0] = 0x80 | (opcode & 0x0f)
	n := 2
	length := len(payload)
	switch {
	case length < 126:
		header[1] = 0x80 | byte(length)
	case length <= 0xffff:
		header[1] = 0x80 | 126
		binary.BigEndian.PutUint16(header[2:4], uint16(length))
		n = 4
	default:
		header[1] = 0x80 | 127
		binary.BigEndian.PutUint64(header[2:10], uint64(length))
		n = 10
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	copy(header[n:n+4], mask[:])
	n += 4
	masked := make([]byte, length)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	if _, err := w.Write(header[:n]); err != nil {
		return err
	}
	if length > 0 {
		if _, err := w.Write(masked); err != nil {
			return err
		}
	}
	return nil
}

func readWSFrame(r *bufio.Reader) (fin bool, opcode byte, payload []byte, err error) {
	var head [2]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return
	}
	fin = head[0]&0x80 != 0
	opcode = head[0] & 0x0f
	masked := head[1]&0x80 != 0
	length := uint64(head[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 16<<20 {
		err = errors.New("websocket frame too large")
		return
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(r, mask[:]); err != nil {
			return
		}
	}
	payload = make([]byte, length)
	if length > 0 {
		if _, err = io.ReadFull(r, payload); err != nil {
			return
		}
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return
}

func envStreamKey() string {
	return strings.TrimSpace(os.Getenv("DEEPGRAM_API_KEY"))
}
