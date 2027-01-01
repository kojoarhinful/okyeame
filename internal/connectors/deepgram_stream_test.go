package connectors

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func writeServerWSFrame(w net.Conn, opcode byte, payload []byte) error {
	header := []byte{0x80 | opcode}
	switch {
	case len(payload) < 126:
		header = append(header, byte(len(payload)))
	case len(payload) <= 0xffff:
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(len(payload)))
		header = append(append(header, 126), ext[:]...)
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(len(payload)))
		header = append(append(header, 127), ext[:]...)
	}
	if _, err := w.Write(header); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// TestDeepgramOpenStreamHandshakeAndFrames checks the stdlib WebSocket client
// against a local mock Deepgram server: handshake, query parameters, masked
// audio frames, result parsing, and shutdown.
func TestDeepgramOpenStreamHandshakeAndFrames(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	serverErr := make(chan error, 1)
	receivedAudio := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			serverErr <- err
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		req, err := http.ReadRequest(br)
		if err != nil {
			serverErr <- err
			return
		}
		if req.URL.Path != "/v1/listen" {
			serverErr <- fmt.Errorf("path = %q", req.URL.Path)
			return
		}
		q := req.URL.Query()
		for k, want := range map[string]string{
			"encoding": "linear16", "sample_rate": "16000", "interim_results": "true", "diarize": "true", "model": "nova-3",
		} {
			if got := q.Get(k); got != want {
				serverErr <- fmt.Errorf("query %s = %q, want %q", k, got, want)
				return
			}
		}
		key := req.Header.Get("Sec-WebSocket-Key")
		if key == "" {
			serverErr <- fmt.Errorf("missing Sec-WebSocket-Key")
			return
		}
		resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + wsAccept(key) + "\r\n\r\n"
		if _, err := conn.Write([]byte(resp)); err != nil {
			serverErr <- err
			return
		}
		for {
			fin, opcode, payload, err := readWSFrame(br)
			if err != nil {
				serverErr <- nil
				return
			}
			if !fin {
				serverErr <- fmt.Errorf("client frame not final")
				return
			}
			switch opcode {
			case 0x2:
				receivedAudio <- payload
				msg := map[string]any{
					"type":     "Results",
					"is_final": false,
					"start":    0.0,
					"duration": 0.25,
					"channel": map[string]any{
						"alternatives": []any{map[string]any{
							"transcript": "hello there",
							"words": []any{
								map[string]any{"word": "hello", "punctuated_word": "Hello", "start": 0.0, "end": 0.1, "speaker": 0},
								map[string]any{"word": "there", "punctuated_word": "there", "start": 0.1, "end": 0.2, "speaker": 0},
							},
						}},
					},
				}
				data, _ := json.Marshal(msg)
				if err := writeServerWSFrame(conn, 0x1, data); err != nil {
					serverErr <- err
					return
				}
			case 0x1:
				if !strings.Contains(string(payload), "CloseStream") {
					serverErr <- fmt.Errorf("text frame = %q, want CloseStream", payload)
					return
				}
				serverErr <- nil
				return
			case 0x8:
				serverErr <- nil
				return
			}
		}
	}()

	d := &Deepgram{gw: &Gateway{}, model: "nova-3", language: "en", wsURL: "ws://" + ln.Addr().String() + "/v1/listen"}
	events := make(chan StreamEvent, 1)
	stream, err := d.OpenStream(context.Background(), StreamOptions{SampleRate: 16000, Diarize: true}, func(ev StreamEvent) {
		events <- ev
	})
	if err != nil {
		t.Fatal(err)
	}
	wantAudio := []byte{1, 2, 3, 4, 5, 6}
	if err := stream.WriteAudio(wantAudio); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-receivedAudio:
		if string(got) != string(wantAudio) {
			t.Fatalf("audio = %v, want %v", got, wantAudio)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive audio frame")
	}
	select {
	case ev := <-events:
		if ev.Transcript != "hello there" || ev.IsFinal || len(ev.Words) != 2 {
			t.Fatalf("event = %+v", ev)
		}
		if ev.Words[0].Punctuated != "Hello" || ev.Words[0].Speaker == nil || *ev.Words[0].Speaker != 0 {
			t.Fatalf("word = %+v", ev.Words[0])
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no stream event received")
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-serverErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not finish cleanly")
	}
}
