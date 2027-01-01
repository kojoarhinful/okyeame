package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"okyeame/internal/analysis"
	"okyeame/internal/connectors"
	"okyeame/internal/live"
	"okyeame/internal/meetings"
)

type stubASR struct {
	mu     sync.Mutex
	texts  []string
	answer string
}

func (s *stubASR) Transcribe(ctx context.Context, wav []byte) (*connectors.Transcript, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	text := s.answer
	if len(s.texts) > 0 {
		text = s.texts[0]
		if len(s.texts) > 1 {
			s.texts = s.texts[1:]
		}
	}
	if text == "" {
		text = "We agreed to launch on Friday."
	}
	return &connectors.Transcript{
		Text: text,
		Words: []connectors.Word{
			{Word: "we", Punctuated: "We", Start: 0.2, End: 0.3},
			{Word: "agreed", Punctuated: "agreed", Start: 0.3, End: 0.5},
			{Word: "launch", Punctuated: "to launch on Friday.", Start: 0.5, End: 0.9},
		},
	}, nil
}

type stubChat struct {
	mu       sync.Mutex
	analysis string
	answer   string
}

func (c *stubChat) Chat(ctx context.Context, system, user string, maxTokens int) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.Contains(system, "careful meeting scribe") {
		if c.analysis != "" {
			return c.analysis, nil
		}
		return `{
			"summary":"The team agreed to launch on Friday and discussed a pricing page.",
			"decisions":[
				{"text":"Launch on Friday.","status":"confirmed","evidence":"We agreed to launch on Friday."},
				{"text":"Add a pricing page before launch.","status":"proposed","owner":"Kofi"}
			],
			"action_items":[{"task":"Send the signed contract to Acme.","owner":"Ama","deadline":"Thursday"}],
			"unanswered_questions":["Who will own the pricing page?"]
		}`, nil
	}
	if c.answer != "" {
		return c.answer, nil
	}
	return "We agreed to launch on Friday.", nil
}

type testEnv struct {
	t          *testing.T
	store      *meetings.Store
	gateway    *connectors.Gateway
	deepgram   *connectors.Deepgram
	openrouter *connectors.OpenRouter
	agentmail  *connectors.AgentMail
	box        *connectors.Box
	pinecone   *connectors.Pinecone
	pipeline   *live.Pipeline
	handler    http.Handler
	dataDir    string
}

type testOptions struct {
	chat    live.Chat
	asr     live.ASR
	deepURL string
}

// newTestEnv sets up a server whose only connected provider is Deepgram (via a
// dummy gateway URL) unless a test overrides it. Provider lookups for the
// others fail fast instead of shelling out to the Sprites CLI.
func newTestEnv(t *testing.T, opts testOptions) *testEnv {
	t.Helper()
	dataDir := t.TempDir()
	store, err := meetings.NewStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"CONNECTOR_OPENROUTER_GATEWAY_URL", "CONNECTOR_OPENROUTER_ID",
		"CONNECTOR_AGENTMAIL_GATEWAY_URL", "CONNECTOR_AGENTMAIL_ID",
		"CONNECTOR_BOX_GATEWAY_URL", "CONNECTOR_BOX_ID",
		"CONNECTOR_PINECONE_GATEWAY_URL", "CONNECTOR_PINECONE_ID",
		"CONNECTOR_DEEPGRAM_ID",
		"OPENROUTER_API_KEY", "AGENTMAIL_INBOX", "RECAP_TO",
		"SPRITES_VERSION",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("PATH", "")
	t.Setenv("SPRITES_GATEWAY_BASE", "http://127.0.0.1:1")
	if opts.deepURL == "" {
		opts.deepURL = "http://127.0.0.1:1"
	}
	t.Setenv("CONNECTOR_DEEPGRAM_GATEWAY_URL", opts.deepURL)

	gw := connectors.NewGateway()
	dg := connectors.NewDeepgram(gw)
	or := connectors.NewOpenRouter(gw)
	am := connectors.NewAgentMail(gw)
	bx := connectors.NewBox(gw)
	pc := connectors.NewPinecone(gw)

	asr := opts.asr
	if asr == nil {
		asr = &stubASR{answer: "We will launch on Friday."}
	}
	chat := opts.chat
	if chat == nil {
		chat = &stubChat{}
	}
	pipe := live.NewPipeline(live.Options{
		Store:    store,
		Analyzer: analysis.New(chat, t.Logf),
		ASR:      asr,
		Chat:     chat,
		Pinecone: pc,
		Box:      bx,
		Logf:     t.Logf,
	})
	srv, err := New(Options{
		Store:      store,
		Pipeline:   pipe,
		Gateway:    gw,
		Deepgram:   dg,
		OpenRouter: or,
		AgentMail:  am,
		Box:        bx,
		Pinecone:   pc,
		Logf:       t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{
		t:          t,
		store:      store,
		gateway:    gw,
		deepgram:   dg,
		openrouter: or,
		agentmail:  am,
		box:        bx,
		pinecone:   pc,
		pipeline:   pipe,
		handler:    srv.Handler(),
		dataDir:    dataDir,
	}
}

func (e *testEnv) do(method, path, contentType string, body []byte) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func (e *testEnv) json(method, path string, in any, wantStatus int, out any) {
	e.t.Helper()
	var body []byte
	if in != nil {
		var err error
		body, err = json.Marshal(in)
		if err != nil {
			e.t.Fatal(err)
		}
	}
	rec := e.do(method, path, "application/json", body)
	if rec.Code != wantStatus {
		e.t.Fatalf("%s %s = %d, want %d; body: %s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			e.t.Fatalf("%s %s: decode response: %v; body: %s", method, path, err, rec.Body.String())
		}
	}
}

func TestStatusStaticAndErrors(t *testing.T) {
	env := newTestEnv(t, testOptions{})
	t.Setenv("RECAP_TO", "boss@example.com")

	rec := env.do(http.MethodGet, "/health", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("health = %d %s", rec.Code, rec.Body.String())
	}

	var status capabilitiesResponse
	env.json(http.MethodGet, "/api/status", nil, http.StatusOK, &status)
	if !status.Deepgram {
		t.Fatal("Deepgram should be reported connected through the env override")
	}
	if status.OpenRouter || status.AgentMail || status.Box || status.Pinecone {
		t.Fatalf("only Deepgram should be connected: %+v", status)
	}
	if status.RecapTo != "boss@example.com" {
		t.Fatalf("recap_to = %q", status.RecapTo)
	}
	if status.Model == "" || status.TTSModel == "" {
		t.Fatalf("model defaults missing: %+v", status)
	}

	rec = env.do(http.MethodGet, "/nope", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path = %d", rec.Code)
	}

	var mem live.MemoryAnswer
	env.json(http.MethodPost, "/api/memory/ask", map[string]string{"question": "   "}, http.StatusBadRequest, nil)
	env.json(http.MethodPost, "/api/memory/ask", map[string]string{"question": "What did we quote Acme?"}, http.StatusOK, &mem)
	if mem.Answer == "" {
		t.Fatal("memory answer should not be empty even without history")
	}
	if mem.Sources == nil {
		t.Fatal("memory sources should be an empty list, not null")
	}

	env.json(http.MethodGet, "/api/meetings/does-not-exist", nil, http.StatusNotFound, nil)
	env.json(http.MethodPost, "/api/meetings/does-not-exist/stop", nil, http.StatusNotFound, nil)
	env.json(http.MethodPost, "/api/meetings/does-not-exist/questions", map[string]string{"text": "hi"}, http.StatusNotFound, nil)
	rec = env.do(http.MethodPost, "/api/meetings/does-not-exist/audio/tab", "application/octet-stream", []byte{0, 0})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("audio for unknown meeting = %d", rec.Code)
	}
	rec = env.do(http.MethodGet, "/api/meetings/does-not-exist/files/notes.md", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("file for unknown meeting = %d", rec.Code)
	}
	rec = env.do(http.MethodPost, "/api/meetings", "application/json", []byte("{bad"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON = %d", rec.Code)
	}
}

func TestMeetingLifecycleRecapDraftAndOutboxSend(t *testing.T) {
	asr := &stubASR{texts: []string{"We agreed to launch on Friday.", "When do we launch?"}}
	env := newTestEnv(t, testOptions{asr: asr})

	// Start
	var m meetings.Meeting
	env.json(http.MethodPost, "/api/meetings", map[string]string{"title": "Acme launch"}, http.StatusCreated, &m)
	if m.ID == "" || m.Title != "Acme launch" || m.Status != meetings.StatusRecording {
		t.Fatalf("started meeting = %+v", m)
	}
	id := m.ID

	// Bad audio is rejected.
	rec := env.do(http.MethodPost, "/api/meetings/"+id+"/audio/tab", "application/octet-stream", []byte{1, 2, 3})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("odd-length PCM = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodPost, "/api/meetings/"+id+"/audio/nope", "application/octet-stream", []byte{0, 0})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown source = %d %s", rec.Code, rec.Body.String())
	}

	// Stream one spoken utterance (voiced tone) followed by enough silence to
	// close it, then wait for the utterance to be transcribed.
	pcm := append(serverVoicedPCM(1200), make([]byte, 16000*2*8/10)...)
	rec = env.do(http.MethodPost, "/api/meetings/"+id+"/audio/mic", "application/octet-stream", pcm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("audio upload = %d %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	var liveMeeting meetings.Meeting
	for {
		env.json(http.MethodGet, "/api/meetings/"+id, nil, http.StatusOK, &liveMeeting)
		if len(liveMeeting.Segments) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("live transcript never received a segment")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if liveMeeting.Segments[0].Source != "mic" || liveMeeting.Segments[0].Speaker != "You" {
		t.Fatalf("segment = %+v", liveMeeting.Segments[0])
	}

	// Typed question.
	var qResp questionResponse
	env.json(http.MethodPost, "/api/meetings/"+id+"/questions", map[string]string{"text": "When do we launch?"}, http.StatusOK, &qResp)
	if qResp.Question.ID != "q001" || qResp.Question.InputMode != "text" || !strings.Contains(qResp.Question.Answer, "Friday") {
		t.Fatalf("typed question response = %+v", qResp)
	}
	if qResp.AnswerAudioBase64 != "" {
		t.Fatal("no TTS is configured, so no answer audio should be returned")
	}
	env.json(http.MethodPost, "/api/meetings/"+id+"/questions", map[string]string{"text": ""}, http.StatusBadRequest, nil)
	env.json(http.MethodPost, "/api/meetings/"+id+"/questions", map[string]string{"text": strings.Repeat("a", 2100)}, http.StatusBadRequest, nil)

	// Voice question body.
	rec = env.do(http.MethodPost, "/api/meetings/"+id+"/questions", "audio/wav", []byte("RIFF-fake-question-wav"))
	if rec.Code != http.StatusOK {
		t.Fatalf("voice question = %d %s", rec.Code, rec.Body.String())
	}
	var voiceResp questionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &voiceResp); err != nil {
		t.Fatal(err)
	}
	if voiceResp.Question.ID != "q002" || voiceResp.Question.InputMode != "voice" || voiceResp.Question.AudioFile != "questions/q002.wav" {
		t.Fatalf("voice question = %+v", voiceResp.Question)
	}
	if voiceResp.Question.QuestionText != "When do we launch?" || !strings.Contains(voiceResp.Question.Answer, "Friday") {
		t.Fatalf("voice question content = %+v", voiceResp.Question)
	}

	// The question audio is served from its own file, not from the meeting recordings.
	rec = env.do(http.MethodGet, "/api/meetings/"+id+"/files/questions/q002.wav", "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "RIFF-fake-question-wav" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "audio/wav") {
		t.Fatalf("question file = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	// Non-allowlisted files are never served.
	for _, bad := range []string{"meeting.json", "questions/q1.wav", "notes.txt", "recap.eml"} {
		rec = env.do(http.MethodGet, "/api/meetings/"+id+"/files/"+bad, "", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("file %q = %d, want 404", bad, rec.Code)
		}
	}
	for _, name := range []string{"../meeting.json", "questions/../meeting.json", "meeting-mic.wav/../../x", "questions/q001.wav/"} {
		if allowedMeetingFile(name) {
			t.Fatalf("allowedMeetingFile(%q) should be false", name)
		}
	}
	for _, name := range []string{"meeting-tab.wav", "meeting-mic.wav", "meeting-room.wav", "notes.md", "recap.eml", "questions/q001.wav", "questions/q12345.wav"} {
		if !allowedMeetingFile(name) {
			t.Fatalf("allowedMeetingFile(%q) should be true", name)
		}
	}

	// Stop finalizes analysis, notes, and a recap draft without sending anything.
	var stopped meetings.Meeting
	env.json(http.MethodPost, "/api/meetings/"+id+"/stop", nil, http.StatusOK, &stopped)
	if stopped.Status != meetings.StatusComplete || stopped.EndedAt == nil {
		t.Fatalf("stopped meeting = %+v", stopped)
	}
	if stopped.Analysis.GeneratedBy != "openrouter" || stopped.Analysis.Summary == "" {
		t.Fatalf("analysis = %+v", stopped.Analysis)
	}
	var confirmed, proposed int
	for _, d := range stopped.Analysis.Decisions {
		switch d.Status {
		case "confirmed":
			confirmed++
		case "proposed":
			proposed++
		}
	}
	if confirmed != 1 || proposed != 1 {
		t.Fatalf("decisions = %+v", stopped.Analysis.Decisions)
	}
	if len(stopped.Analysis.ActionItems) != 1 || stopped.Analysis.ActionItems[0].Owner != "Ama" || len(stopped.Analysis.Unanswered) != 1 {
		t.Fatalf("analysis follow-through = %+v", stopped.Analysis)
	}
	if stopped.Recap.Subject == "" || stopped.Recap.Body == "" || stopped.Recap.SentAt != nil {
		t.Fatalf("recap draft = %+v", stopped.Recap)
	}
	if stopped.NotesFile != "notes.md" {
		t.Fatalf("notes file = %q", stopped.NotesFile)
	}
	if len(stopped.Recordings) != 1 || stopped.Recordings["mic"] != "meeting-mic.wav" {
		t.Fatalf("recordings = %+v", stopped.Recordings)
	}

	// Stopping again returns the completed meeting; asking after stop conflicts.
	env.json(http.MethodPost, "/api/meetings/"+id+"/stop", nil, http.StatusOK, &stopped)
	env.json(http.MethodPost, "/api/meetings/"+id+"/questions", map[string]string{"text": "one more"}, http.StatusOK, nil)
	rec = env.do(http.MethodPost, "/api/meetings/"+id+"/audio/mic", "application/octet-stream", []byte{0, 0})
	if rec.Code != http.StatusConflict {
		t.Fatalf("audio after stop = %d", rec.Code)
	}

	// Notes and recording files are available.
	rec = env.do(http.MethodGet, "/api/meetings/"+id+"/files/notes.md", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Acme launch") {
		t.Fatalf("notes.md = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/markdown") {
		t.Fatalf("notes content type = %q", rec.Header().Get("Content-Type"))
	}
	rec = env.do(http.MethodGet, "/api/meetings/"+id+"/files/meeting-mic.wav", "", nil)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "RIFF") {
		t.Fatalf("meeting recording = %d (len %d)", rec.Code, rec.Body.Len())
	}

	// Recap draft edit.
	var edited meetings.Meeting
	env.json(http.MethodPut, "/api/meetings/"+id+"/recap", map[string]string{"subject": "", "body": "x"}, http.StatusBadRequest, nil)
	env.json(http.MethodPut, "/api/meetings/"+id+"/recap", map[string]string{"subject": "a\nb", "body": "x"}, http.StatusBadRequest, nil)
	env.json(http.MethodPut, "/api/meetings/"+id+"/recap", map[string]string{
		"subject": "Acme launch recap",
		"body":    "Confirmed: launch on Friday. Ama sends the contract. Open: pricing page owner.",
	}, http.StatusOK, &edited)
	if edited.Recap.Subject != "Acme launch recap" || !edited.Recap.Edited || edited.Recap.SentAt != nil {
		t.Fatalf("edited recap = %+v", edited.Recap)
	}

	// Send with a bad recipient is rejected, and nothing is marked sent.
	env.json(http.MethodPost, "/api/meetings/"+id+"/recap/send", map[string]string{"to": "not-an-email"}, http.StatusBadRequest, nil)
	env.json(http.MethodPost, "/api/meetings/"+id+"/recap/send", map[string]string{"to": "bad@example.com\r\nBcc: x"}, http.StatusBadRequest, nil)
	var still meetings.Meeting
	env.json(http.MethodGet, "/api/meetings/"+id, nil, http.StatusOK, &still)
	if still.Recap.SentAt != nil {
		t.Fatal("invalid send must not mark the recap sent")
	}

	// AgentMail is not connected, so Send writes a local outbox file instead.
	// outbox is not treated as a real email send (SentAt stays nil).
	var sent meetings.Meeting
	env.json(http.MethodPost, "/api/meetings/"+id+"/recap/send", map[string]string{
		"to":      "boss@example.com",
		"subject": "Acme launch recap",
		"body":    "Confirmed: launch on Friday.",
	}, http.StatusOK, &sent)
	if sent.Recap.SentAt != nil || sent.Recap.SentTo != "boss@example.com" || sent.Recap.Delivery != "outbox" || sent.Recap.MessageID != "" {
		t.Fatalf("sent recap = %+v", sent.Recap)
	}
	dir, err := env.store.MeetingDir(id)
	if err != nil {
		t.Fatal(err)
	}
	eml, err := os.ReadFile(filepath.Join(dir, "recap.eml"))
	if err != nil {
		t.Fatalf("outbox recap.eml: %v", err)
	}
	if !strings.Contains(string(eml), "To: boss@example.com") || !strings.Contains(string(eml), "Subject: Acme launch recap") || !strings.Contains(string(eml), "Confirmed: launch on Friday.") {
		t.Fatalf("recap.eml = %q", eml)
	}
	rec = env.do(http.MethodGet, "/api/meetings/"+id+"/files/recap.eml?download=1", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("recap.eml download = %d %q", rec.Code, rec.Header().Get("Content-Disposition"))
	}

	// outbox can be written again; only a real AgentMail send sets SentAt and the conflict guards.
	env.json(http.MethodPost, "/api/meetings/"+id+"/recap/send", map[string]any{"to": "boss@example.com", "resend": true}, http.StatusOK, &sent)
	if sent.Recap.Delivery != "outbox" || sent.Recap.SentAt != nil {
		t.Fatalf("outbox resend = %+v", sent.Recap)
	}
	env.json(http.MethodPut, "/api/meetings/"+id+"/recap", map[string]string{"subject": "Changed", "body": "Changed"}, http.StatusOK, nil)

	// History list reflects the finished meeting.
	var list struct {
		Meetings []meetings.Summary `json:"meetings"`
	}
	env.json(http.MethodGet, "/api/meetings", nil, http.StatusOK, &list)
	if len(list.Meetings) != 1 || list.Meetings[0].RecapSent || list.Meetings[0].Status != meetings.StatusComplete || list.Meetings[0].DecisionCount != 2 {
		t.Fatalf("list = %+v", list.Meetings)
	}
}

func TestSendRecapThroughAgentMailAndFailureKeepsDraftUnsent(t *testing.T) {
	var (
		mu       sync.Mutex
		fail     = true
		requests []map[string]any
	)
	mailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/v0/inboxes/okyeame@agentmail.to/messages/send" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "gateway call must not carry Authorization", http.StatusBadRequest)
			return
		}
		if fail {
			http.Error(w, "mailbox unavailable", http.StatusServiceUnavailable)
			return
		}
		requests = append(requests, payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message_id":"msg_42","thread_id":"th_42"}`))
	}))
	defer mailSrv.Close()

	env := newTestEnvWithMail(t, mailSrv.URL)

	var status capabilitiesResponse
	env.json(http.MethodGet, "/api/status", nil, http.StatusOK, &status)
	if !status.AgentMail {
		t.Fatalf("AgentMail should be connected: %+v", status)
	}

	now := time.Now().UTC()
	ended := now.Add(time.Minute)
	m := &meetings.Meeting{
		ID:        "20261230-100000-abcd",
		Title:     "Pricing call",
		Status:    meetings.StatusComplete,
		StartedAt: now,
		EndedAt:   &ended,
		Segments:  []meetings.Segment{},
		Questions: []meetings.Question{},
		Recap: meetings.Recap{
			Subject: "Pricing call recap",
			Body:    "We quoted forty thousand dollars.",
		},
	}
	if err := env.store.Create(m); err != nil {
		t.Fatal(err)
	}

	// First attempt: AgentMail fails. The draft must stay unsent.
	var errResp map[string]string
	env.json(http.MethodPost, "/api/meetings/"+m.ID+"/recap/send", map[string]string{"to": "boss@example.com"}, http.StatusBadGateway, &errResp)
	if !strings.Contains(errResp["error"], "AgentMail") {
		t.Fatalf("error response = %+v", errResp)
	}
	var afterFail meetings.Meeting
	env.json(http.MethodGet, "/api/meetings/"+m.ID, nil, http.StatusOK, &afterFail)
	if afterFail.Recap.SentAt != nil {
		t.Fatalf("failed send marked recap sent: %+v", afterFail.Recap)
	}
	if _, err := os.Stat(filepath.Join(mustDir(t, env.store, m.ID), "recap.eml")); !os.IsNotExist(err) {
		t.Fatalf("AgentMail failure should not write an outbox file: %v", err)
	}

	mu.Lock()
	fail = false
	mu.Unlock()

	var sent meetings.Meeting
	env.json(http.MethodPost, "/api/meetings/"+m.ID+"/recap/send", map[string]string{
		"to":      "boss@example.com",
		"subject": "Edited subject",
		"body":    "Edited body",
	}, http.StatusOK, &sent)
	if sent.Recap.SentAt == nil || sent.Recap.Delivery != "agentmail" || sent.Recap.MessageID != "msg_42" || sent.Recap.SentTo != "boss@example.com" || sent.Recap.Subject != "Edited subject" || !sent.Recap.Edited {
		t.Fatalf("sent recap = %+v", sent.Recap)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 1 {
		t.Fatalf("AgentMail requests = %d", len(requests))
	}
	if requests[0]["subject"] != "Edited subject" || requests[0]["text"] != "Edited body" {
		t.Fatalf("payload = %+v", requests[0])
	}
	to, _ := requests[0]["to"].([]any)
	if len(to) != 1 || to[0] != "boss@example.com" {
		t.Fatalf("to = %+v", requests[0]["to"])
	}
	if _, err := os.Stat(filepath.Join(mustDir(t, env.store, m.ID), "recap.eml")); !os.IsNotExist(err) {
		t.Fatalf("AgentMail send should not write an outbox file: %v", err)
	}
}

// newTestEnvWithMail is a variant of newTestEnv that keeps AgentMail pointed at
// a test gateway while other providers stay disconnected.
func newTestEnvWithMail(t *testing.T, mailURL string) *testEnv {
	t.Helper()
	env := newTestEnv(t, testOptions{})
	// newTestEnv clears the env vars, so set them and swap in a fresh AgentMail
	// plus a server wired to it.
	t.Setenv("CONNECTOR_AGENTMAIL_GATEWAY_URL", mailURL)
	t.Setenv("AGENTMAIL_INBOX", "okyeame@agentmail.to")
	am := connectors.NewAgentMail(env.gateway)
	srv, err := New(Options{
		Store:      env.store,
		Pipeline:   env.pipeline,
		Gateway:    env.gateway,
		Deepgram:   env.deepgram,
		OpenRouter: env.openrouter,
		AgentMail:  am,
		Box:        env.box,
		Pinecone:   env.pinecone,
		Logf:       t.Logf,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.agentmail = am
	env.handler = srv.Handler()
	return env
}

// serverVoicedPCM returns ms milliseconds of a 220 Hz tone that the live
// transcriber's energy gate treats as speech.
func serverVoicedPCM(ms int) []byte {
	n := 16000 * ms / 1000
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		sample := int16(6000 * math.Sin(2*math.Pi*220*float64(i)/16000))
		out[2*i] = byte(uint16(sample))
		out[2*i+1] = byte(uint16(sample) >> 8)
	}
	return out
}

func mustDir(t *testing.T, store *meetings.Store, id string) string {
	t.Helper()
	dir, err := store.MeetingDir(id)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTokenIsRequired(t *testing.T) {
	s := &Server{token: "secret"}
	h := s.authMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for header, want := range map[string]int{"": 401, "Bearer nope": 401, "secret": 401, "Bearer secret": 200} {
		req := httptest.NewRequest(http.MethodGet, "/api/meetings", nil)
		req.Header.Set("Authorization", header)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%q = %d, want %d", header, rec.Code, want)
		}
	}
}
