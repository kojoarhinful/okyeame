// okyeame is the desktop app (default) or the meeting server (okyeame server).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"okyeame/internal/analysis"
	"okyeame/internal/connectors"
	"okyeame/internal/desktop"
	"okyeame/internal/live"
	"okyeame/internal/meetings"
	"okyeame/internal/server"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "server" {
		if err := runServer(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "okyeame:", err)
			os.Exit(1)
		}
		return
	}
	if err := desktop.Main(args); err != nil {
		fmt.Fprintln(os.Stderr, "okyeame:", err)
		os.Exit(1)
	}
}

func runServer(args []string) error {
	fs := flag.NewFlagSet("okyeame server", flag.ContinueOnError)
	addr := fs.String("addr", defaultAddr(), "address to listen on (default :$PORT or 127.0.0.1:8080)")
	dataDir := fs.String("data", defaultDataDir(), "folder for meeting history, notes, and recordings")
	if err := fs.Parse(args); err != nil {
		return err
	}

	logger := log.New(os.Stderr, "okyeame ", log.LstdFlags|log.Lmsgprefix)
	logf := logger.Printf

	store, err := meetings.NewStore(*dataDir)
	if err != nil {
		return fmt.Errorf("open data folder %s: %w", *dataDir, err)
	}
	if n, err := store.MarkInterrupted(); err != nil {
		logf("could not close interrupted meetings: %v", err)
	} else if n > 0 {
		logf("marked %d interrupted meeting(s) as incomplete", n)
	}

	gw := connectors.NewGateway()
	deepgram := connectors.NewDeepgram(gw)
	openrouter := connectors.NewOpenRouter(gw)
	agentmail := connectors.NewAgentMail(gw)
	box := connectors.NewBox(gw)
	pinecone := connectors.NewPinecone(gw)

	pipeline := live.NewPipeline(live.Options{
		Store:    store,
		Analyzer: analysis.New(openrouter, logf),
		ASR:      deepgram,
		Streamer: deepgram,
		Preview:  true,
		TTS:      deepgram,
		Chat:     openrouter,
		Pinecone: pinecone,
		Box:      box,
		Logf:     logf,
	})

	token := strings.TrimSpace(os.Getenv("OKYEAME_TOKEN"))
	if len(token) > 0 && len(token) < 16 {
		return errors.New("OKYEAME_TOKEN must be at least 16 characters")
	}
	if token == "" && !strings.HasPrefix(*addr, "127.0.0.1:") && !strings.HasPrefix(*addr, "localhost:") {
		return errors.New("set OKYEAME_TOKEN before listening on a non-local address")
	}

	srv, err := server.New(server.Options{
		Token:      token,
		LocalOnly:  token == "",
		Store:      store,
		Pipeline:   pipeline,
		Gateway:    gw,
		Deepgram:   deepgram,
		OpenRouter: openrouter,
		AgentMail:  agentmail,
		Box:        box,
		Pinecone:   pinecone,
		Logf:       logf,
	})
	if err != nil {
		return err
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	checks := []struct {
		name string
		fn   func() bool
	}{
		{"deepgram", func() bool { return deepgram.Connected(ctx) }},
		{"openrouter", func() bool { return openrouter.Connected(ctx) }},
		{"agentmail", func() bool { return agentmail.Connected(ctx) }},
		{"box", func() bool { return box.Connected(ctx) }},
		{"pinecone", func() bool { return pinecone.Connected(ctx) }},
	}
	results := make(chan struct {
		name string
		on   bool
	}, len(checks))
	for _, c := range checks {
		go func(c struct {
			name string
			fn   func() bool
		}) {
			results <- struct {
				name string
				on   bool
			}{c.name, c.fn()}
		}(c)
	}
	ready := map[string]bool{}
	for range checks {
		r := <-results
		ready[r.name] = r.on
	}
	cancel()

	fmt.Printf("Okyeame is listening on http://%s\n", displayAddr(*addr))
	fmt.Printf("  Data folder: %s\n", *dataDir)
	fmt.Printf("  Deepgram:    %s (model %s, voice %s)\n", onOff(ready["deepgram"]), envOr("DEEPGRAM_MODEL", "nova-3"), envOr("DEEPGRAM_TTS_MODEL", "aura-2-thalia-en"))
	if deepgram.StreamEnabled() {
		fmt.Println("  Transcription: realtime WebSocket streaming")
	} else {
		fmt.Println("  Transcription: REST utterances with live previews (set DEEPGRAM_API_KEY for WebSocket streaming)")
	}
	fmt.Printf("  OpenRouter:  %s (model %s)\n", onOff(ready["openrouter"]), envOr("OPENROUTER_MODEL", "google/gemini-3.5-flash"))
	fmt.Printf("  AgentMail:   %s (inbox %s)\n", onOff(ready["agentmail"]), envOr("AGENTMAIL_INBOX", "not set"))
	fmt.Printf("  Box:         %s\n", onOff(ready["box"]))
	fmt.Printf("  Pinecone:    %s\n", onOff(ready["pinecone"]))
	if !ready["deepgram"] {
		fmt.Println("  Note: live transcription needs the Deepgram connector. Attach it to this Sprite before starting a meeting.")
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.ListenAndServe()
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-sig:
		logf("shutting down")
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 20*time.Second)
		pipeline.StopAll(stopCtx)
		stopCancel()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(ctx); err != nil {
			return err
		}
		return nil
	}
}

func defaultAddr() string {
	if v := strings.TrimSpace(os.Getenv("OKYEAME_ADDR")); v != "" {
		return v
	}
	if port := strings.TrimSpace(os.Getenv("PORT")); port != "" {
		return ":" + port
	}
	return "127.0.0.1:8080"
}

func defaultDataDir() string {
	if v := strings.TrimSpace(os.Getenv("OKYEAME_DATA_DIR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("DATA_DIR")); v != "" {
		return v
	}
	return "data"
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func onOff(on bool) string {
	if on {
		return "connected"
	}
	return "not connected"
}

func displayAddr(addr string) string {
	switch {
	case strings.HasPrefix(addr, ":"):
		return "127.0.0.1" + addr
	case strings.HasPrefix(addr, "0.0.0.0:"):
		return "127.0.0.1:" + strings.TrimPrefix(addr, "0.0.0.0:")
	default:
		return addr
	}
}
