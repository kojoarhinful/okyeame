// Package server exposes Okyeame's JSON API and the embedded web app.
package server

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"okyeame/internal/connectors"
	"okyeame/internal/live"
	"okyeame/internal/meetings"
)

var errAlreadySent = errors.New("this recap was already sent")

type Options struct {
	Store      *meetings.Store
	Pipeline   *live.Pipeline
	Gateway    *connectors.Gateway
	Deepgram   *connectors.Deepgram
	OpenRouter *connectors.OpenRouter
	AgentMail  *connectors.AgentMail
	Box        *connectors.Box
	Pinecone   *connectors.Pinecone
	Logf       func(string, ...any)
	Token      string
	// LocalOnly refuses requests that did not come from this computer.
	// The command sets it when no token is configured.
	LocalOnly bool
}

type Server struct {
	store      *meetings.Store
	pipeline   *live.Pipeline
	gw         *connectors.Gateway
	deepgram   *connectors.Deepgram
	openrouter *connectors.OpenRouter
	agentmail  *connectors.AgentMail
	box        *connectors.Box
	pinecone   *connectors.Pinecone
	logf       func(string, ...any)

	token   string
	mux     *http.ServeMux
	recapMu sync.Mutex

	localOnly bool

	rateMu   sync.Mutex
	rateHits map[string][]time.Time // simple per-token sliding window
}

func New(opts Options) (*Server, error) {
	if opts.Store == nil || opts.Pipeline == nil {
		return nil, errors.New("server needs a store and a pipeline")
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	s := &Server{
		store:      opts.Store,
		pipeline:   opts.Pipeline,
		gw:         opts.Gateway,
		deepgram:   opts.Deepgram,
		openrouter: opts.OpenRouter,
		agentmail:  opts.AgentMail,
		box:        opts.Box,
		pinecone:   opts.Pinecone,
		logf:       opts.Logf,
		token:      opts.Token,
		localOnly:  opts.LocalOnly,
		rateHits:   map[string][]time.Time{},
	}
	s.routes()
	return s, nil
}

func (s *Server) Handler() http.Handler {
	return s.recoverMiddleware(s.authMiddleware(s.mux))
}

// localRequest reports whether a request addresses this computer by a loopback
// name and, if a web page sent it, that the page came from the same address.
// Without a token this stops other websites from reaching the API.
func localRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	origin := r.Header.Get("Origin")
	return origin == "" || origin == "http://"+r.Host
}

// authMiddleware requires the shared token on every API request.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.localOnly && !localRequest(r) {
			writeError(w, http.StatusForbidden, "forbidden")
			return
		}
		if s.token != "" && strings.HasPrefix(r.URL.Path, "/api/") {
			got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(s.token)) != 1 {
				writeError(w, http.StatusUnauthorized, "wrong or missing token")
				return
			}
			if !s.allowRequest(got) {
				writeError(w, http.StatusTooManyRequests, "too many requests, slow down")
				return
			}
		} else if strings.HasPrefix(r.URL.Path, "/api/") && s.token == "" {
			if !s.allowRequest("local") {
				writeError(w, http.StatusTooManyRequests, "too many requests, slow down")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// allowRequest is a simple sliding-window limit (120 requests / minute per token).
func (s *Server) allowRequest(key string) bool {
	const window = time.Minute
	const maxHits = 120
	now := time.Now()
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.rateHits == nil {
		s.rateHits = map[string][]time.Time{}
	}
	hits := s.rateHits[key]
	cut := now.Add(-window)
	kept := hits[:0]
	for _, t := range hits {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxHits {
		s.rateHits[key] = kept
		return false
	}
	s.rateHits[key] = append(kept, now)
	return true
}

func (s *Server) routes() {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /api/status", s.handleStatus)
	mux.HandleFunc("GET /api/meetings", s.handleListMeetings)
	mux.HandleFunc("POST /api/meetings", s.handleStartMeeting)
	mux.HandleFunc("GET /api/meetings/{id}", s.handleGetMeeting)
	mux.HandleFunc("DELETE /api/meetings/{id}", s.handleDeleteMeeting)
	mux.HandleFunc("POST /api/meetings/{id}/audio/{source}", s.handleAudio)
	mux.HandleFunc("POST /api/meetings/{id}/stop", s.handleStop)
	mux.HandleFunc("POST /api/meetings/{id}/questions", s.handleQuestion)
	mux.HandleFunc("POST /api/memory/ask", s.handleMemoryAsk)
	mux.HandleFunc("PUT /api/meetings/{id}/recap", s.handleUpdateRecap)
	mux.HandleFunc("POST /api/meetings/{id}/recap/send", s.handleSendRecap)
	mux.HandleFunc("GET /api/meetings/{id}/files/{name...}", s.handleFile)

	mux.HandleFunc("GET /api/search", s.handleSearch)
	s.mux = mux
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				s.logf("panic serving %s %s: %v", r.Method, r.URL.Path, v)
				writeError(w, http.StatusInternalServerError, "unexpected server error")
			}
		}()
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "service": "okyeame"})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"hits": s.store.Search(r.URL.Query().Get("q"), "", 20)})
}

func (s *Server) handleListMeetings(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.List()
	if err != nil {
		s.internalError(w, "list meetings", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"meetings": list})
}

func (s *Server) handleStartMeeting(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title string `json:"title"`
	}
	if !decodeOptionalJSON(w, r, 64<<10, &req) {
		return
	}
	if s.pipeline.LiveCount() >= 3 {
		writeError(w, http.StatusTooManyRequests, "at most 3 meetings can record at once")
		return
	}
	m, err := s.pipeline.Start(r.Context(), req.Title)
	if err != nil {
		s.internalError(w, "start meeting", err)
		return
	}
	writeJSON(w, http.StatusCreated, m)
}

func (s *Server) handleGetMeeting(w http.ResponseWriter, r *http.Request) {
	m, err := s.pipeline.Meeting(r.PathValue("id"))
	if err != nil {
		s.pipelineError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) handleDeleteMeeting(w http.ResponseWriter, r *http.Request) {
	m, err := s.pipeline.Meeting(r.PathValue("id"))
	if err != nil {
		s.pipelineError(w, err)
		return
	}
	if m.Status == meetings.StatusRecording || m.Status == meetings.StatusProcessing {
		writeError(w, http.StatusConflict, "stop the meeting first")
		return
	}
	// best-effort remote cleanup before local delete
	s.pipeline.PurgeRemote(r.Context(), m)
	if err := s.store.Delete(m.ID); err != nil {
		s.internalError(w, "delete meeting", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAudio(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	source := r.PathValue("source")
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	pcm, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "audio chunk is too large")
			return
		}
		writeError(w, http.StatusBadRequest, "could not read audio chunk")
		return
	}
	if err := s.pipeline.Audio(r.Context(), id, source, pcm); err != nil {
		s.pipelineError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	m, err := s.pipeline.Stop(r.Context(), r.PathValue("id"))
	if err != nil {
		s.pipelineError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

type questionResponse struct {
	Question          meetings.Question `json:"question"`
	AnswerAudioBase64 string            `json:"answer_audio,omitempty"`
	AnswerMime        string            `json:"answer_mime,omitempty"`
}

func (s *Server) handleQuestion(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	var (
		res *live.AskResult
		err error
	)
	if strings.HasPrefix(ct, "audio/") || ct == "application/octet-stream" {
		r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
		wav, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(readErr, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "question recording is too large")
				return
			}
			writeError(w, http.StatusBadRequest, "could not read the question audio")
			return
		}
		res, err = s.pipeline.Ask(r.Context(), id, wav, "")
	} else {
		var req struct {
			Text string `json:"text"`
		}
		if !decodeJSON(w, r, 64<<10, &req) {
			return
		}
		res, err = s.pipeline.Ask(r.Context(), id, nil, req.Text)
	}
	if err != nil {
		s.pipelineError(w, err)
		return
	}
	out := questionResponse{Question: res.Question}
	if len(res.AnswerAudio) > 0 {
		out.AnswerAudioBase64 = base64.StdEncoding.EncodeToString(res.AnswerAudio)
		out.AnswerMime = res.AnswerMIME
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMemoryAsk(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Question string `json:"question"`
	}
	if !decodeJSON(w, r, 64<<10, &req) {
		return
	}
	res, err := s.pipeline.AskMemory(r.Context(), req.Question)
	if err != nil {
		s.pipelineError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpdateRecap(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	if !decodeJSON(w, r, 512<<10, &req) {
		return
	}
	subject := strings.TrimSpace(req.Subject)
	body := strings.TrimSpace(req.Body)
	if subject == "" || body == "" {
		writeError(w, http.StatusBadRequest, "the recap draft needs both a subject and a body")
		return
	}
	if strings.ContainsAny(subject, "\r\n") {
		writeError(w, http.StatusBadRequest, "the subject must be a single line")
		return
	}

	s.recapMu.Lock()
	defer s.recapMu.Unlock()

	id := r.PathValue("id")
	m, err := s.store.Get(id)
	if err != nil {
		s.pipelineError(w, err)
		return
	}
	if m.Recap.SentAt != nil {
		writeError(w, http.StatusConflict, "this recap was already sent, so its draft can no longer be edited")
		return
	}
	if m.Status != meetings.StatusComplete {
		writeError(w, http.StatusConflict, "finish the meeting before editing its recap")
		return
	}
	now := time.Now().UTC()
	updated, err := s.store.Update(id, func(mm *meetings.Meeting) error {
		if mm.Recap.SentAt != nil {
			return errAlreadySent
		}
		if mm.Recap.Subject != subject || mm.Recap.Body != body {
			mm.Recap.Edited = true
		}
		mm.Recap.Subject = subject
		mm.Recap.Body = body
		mm.Recap.DraftUpdatedAt = &now
		return nil
	})
	if err != nil {
		s.pipelineError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleSendRecap(w http.ResponseWriter, r *http.Request) {
	var req struct {
		To      string `json:"to"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
		Resend  bool   `json:"resend"`
	}
	if !decodeJSON(w, r, 512<<10, &req) {
		return
	}
	to := strings.TrimSpace(req.To)
	recipient, err := mail.ParseAddress(to)
	if err != nil || strings.ContainsAny(to, "\r\n") {
		writeError(w, http.StatusBadRequest, "enter a valid recipient email address")
		return
	}
	// Keep only the address, without any display name.
	to = recipient.Address
	subject := strings.TrimSpace(req.Subject)
	body := strings.TrimSpace(req.Body)
	if strings.ContainsAny(subject, "\r\n") {
		writeError(w, http.StatusBadRequest, "the subject must be a single line")
		return
	}

	s.recapMu.Lock()
	defer s.recapMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	id := r.PathValue("id")
	m, err := s.store.Get(id)
	if err != nil {
		s.pipelineError(w, err)
		return
	}
	if m.Status != meetings.StatusComplete {
		writeError(w, http.StatusConflict, "finish the meeting before sending its recap")
		return
	}
	if m.Recap.SentAt != nil && !req.Resend {
		writeError(w, http.StatusConflict, "this recap was already sent")
		return
	}
	if subject == "" {
		subject = m.Recap.Subject
	}
	if body == "" {
		body = m.Recap.Body
	}
	if subject == "" || body == "" {
		writeError(w, http.StatusBadRequest, "the recap draft is empty")
		return
	}

	// Persist the reviewed draft before attempting delivery, so any edits the
	// user made in the send dialog survive a failed send.
	now := time.Now().UTC()
	m, err = s.store.Update(id, func(mm *meetings.Meeting) error {
		if mm.Recap.SentAt != nil && !req.Resend {
			return errAlreadySent
		}
		if mm.Recap.Subject != subject || mm.Recap.Body != body {
			mm.Recap.Edited = true
		}
		mm.Recap.Subject = subject
		mm.Recap.Body = body
		mm.Recap.DraftUpdatedAt = &now
		return nil
	})
	if err != nil {
		s.pipelineError(w, err)
		return
	}

	delivery := "outbox"
	messageID := ""
	actuallySent := false
	if s.agentmail != nil && s.agentmail.Connected(ctx) {
		result, sendErr := s.agentmail.Send(ctx, to, subject, body)
		if sendErr != nil {
			s.logf("AgentMail send failed for meeting %s: %v", id, sendErr)
			writeError(w, http.StatusBadGateway, "AgentMail could not send the recap: "+sendErr.Error())
			return
		}
		delivery = "agentmail"
		messageID = result.MessageID
		actuallySent = true
	} else {
		dir, dirErr := s.store.MeetingDir(id)
		if dirErr != nil {
			s.internalError(w, "resolve meeting folder", dirErr)
			return
		}
		if outErr := writeOutbox(dir, to, subject, body, now); outErr != nil {
			s.internalError(w, "write local outbox", outErr)
			return
		}
	}

	sentAt := time.Now().UTC()
	updated, err := s.store.Update(id, func(mm *meetings.Meeting) error {
		if mm.Recap.SentAt != nil && !req.Resend && actuallySent {
			return errAlreadySent
		}
		if mm.Recap.SendCount == 0 && mm.Recap.SentAt != nil {
			mm.Recap.SendCount = 1
		}
		mm.Recap.SentTo = to
		mm.Recap.Delivery = delivery
		mm.Recap.MessageID = messageID
		if actuallySent {
			mm.Recap.SendCount++
			mm.Recap.SentAt = &sentAt
		}
		return nil
	})
	if err != nil {
		s.internalError(w, "record sent recap", err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

var questionFilePattern = regexp.MustCompile(`^questions/q[0-9]{3,6}\.wav$`)

func allowedMeetingFile(name string) bool {
	switch name {
	case "meeting-tab.wav", "meeting-mic.wav", "meeting-room.wav", "notes.md", "recap.eml":
		return true
	}
	return questionFilePattern.MatchString(name)
}

func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := r.PathValue("name")
	if !allowedMeetingFile(name) {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Get(id); err != nil {
		s.pipelineError(w, err)
		return
	}
	dir, err := s.store.MeetingDir(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(dir, filepath.FromSlash(name))
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	switch filepath.Ext(name) {
	case ".wav":
		w.Header().Set("Content-Type", "audio/wav")
	case ".md":
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	case ".eml":
		w.Header().Set("Content-Type", "message/rfc822; charset=utf-8")
	}
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(name)))
	}
	http.ServeFile(w, r, path)
}

type capabilitiesResponse struct {
	Deepgram   bool   `json:"deepgram"`
	Streaming  bool   `json:"streaming"`
	OpenRouter bool   `json:"openrouter"`
	AgentMail  bool   `json:"agentmail"`
	Box        bool   `json:"box"`
	Pinecone   bool   `json:"pinecone"`
	Model      string `json:"model"`
	TTSModel   string `json:"tts_model"`
	RecapTo    string `json:"recap_to,omitempty"`
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	resp := capabilitiesResponse{
		Model:     envOr("OPENROUTER_MODEL", "google/gemini-3.5-flash"),
		TTSModel:  envOr("DEEPGRAM_TTS_MODEL", "aura-2-thalia-en"),
		RecapTo:   strings.TrimSpace(os.Getenv("RECAP_TO")),
		Streaming: s.deepgram != nil && s.deepgram.StreamEnabled(),
	}
	checks := []struct {
		check func() bool
		set   func(bool)
	}{
		{func() bool { return s.deepgram != nil && s.deepgram.Connected(ctx) }, func(v bool) { resp.Deepgram = v }},
		{func() bool { return s.openrouter != nil && s.openrouter.Connected(ctx) }, func(v bool) { resp.OpenRouter = v }},
		{func() bool { return s.agentmail != nil && s.agentmail.Connected(ctx) }, func(v bool) { resp.AgentMail = v }},
		{func() bool { return s.box != nil && s.box.Connected(ctx) }, func(v bool) { resp.Box = v }},
		{func() bool { return s.pinecone != nil && s.pinecone.Connected(ctx) }, func(v bool) { resp.Pinecone = v }},
	}
	var wg sync.WaitGroup
	for _, c := range checks {
		wg.Add(1)
		go func(c struct {
			check func() bool
			set   func(bool)
		}) {
			defer wg.Done()
			c.set(c.check())
		}(c)
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) pipelineError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, meetings.ErrNotFound):
		writeError(w, http.StatusNotFound, "meeting not found")
	case errors.Is(err, live.ErrNotLive):
		writeError(w, http.StatusConflict, "this meeting is not live")
	case errors.Is(err, live.ErrEmptyQuestion):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, live.ErrQuestionTooLong):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, live.ErrBadAudio):
		writeError(w, http.StatusBadRequest, "audio must be 16 kHz mono 16-bit PCM")
	case errors.Is(err, errAlreadySent):
		writeError(w, http.StatusConflict, "this recap was already sent")
	case errors.Is(err, connectors.ErrNotConnected):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	default:
		s.logf("request error: %v", err)
		// Details such as file paths stay in the log.
		writeError(w, http.StatusInternalServerError, "something went wrong on the server")
	}
}

func (s *Server) internalError(w http.ResponseWriter, what string, err error) {
	s.logf("%s: %v", what, err)
	writeError(w, http.StatusInternalServerError, "could not "+what)
}

func writeOutbox(dir, to, subject, body string, at time.Time) error {
	var b strings.Builder
	fmt.Fprintf(&b, "From: Okyeame <okyeame@localhost>\r\n")
	fmt.Fprintf(&b, "To: %s\r\n", to)
	fmt.Fprintf(&b, "Subject: %s\r\n", subject)
	fmt.Fprintf(&b, "Date: %s\r\n", at.Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString(body)
	return os.WriteFile(filepath.Join(dir, "recap.eml"), []byte(b.String()), 0o600)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// decodeOptionalJSON accepts an empty body as an empty request.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	err := json.NewDecoder(r.Body).Decode(dst)
	if err == nil {
		return true
	}
	if errors.Is(err, io.EOF) {
		return true
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
		return false
	}
	writeError(w, http.StatusBadRequest, "invalid JSON body")
	return false
}
