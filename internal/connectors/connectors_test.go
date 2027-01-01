package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestGatewayDoThroughEnvOverrideWithoutAuth(t *testing.T) {
	var (
		mu       sync.Mutex
		gotPath  string
		gotQuery string
		gotBody  string
		gotAuth  string
		gotTest  string
		gotCT    string
		gotMeth  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotMeth = r.Method
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotBody = string(body)
		gotAuth = r.Header.Get("Authorization")
		gotTest = r.Header.Get("X-Test")
		gotCT = r.Header.Get("Content-Type")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	t.Setenv("CONNECTOR_DEMO_GATEWAY_URL", srv.URL+"/")

	gw := NewGateway()
	var out struct {
		OK bool `json:"ok"`
	}
	if err := gw.DoJSON(testContext(t), "demo", http.MethodPost, "/v1/things?x=1", map[string]string{"X-Test": "yes"}, map[string]any{"a": 1}, &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK {
		t.Fatal("response was not decoded")
	}
	mu.Lock()
	defer mu.Unlock()
	if gotMeth != http.MethodPost || gotPath != "/v1/things" || gotQuery != "x=1" {
		t.Fatalf("request = %s %s?%s", gotMeth, gotPath, gotQuery)
	}
	if gotAuth != "" {
		t.Fatalf("gateway request must not carry Authorization, got %q", gotAuth)
	}
	if gotTest != "yes" || gotCT != "application/json" {
		t.Fatalf("headers: X-Test=%q Content-Type=%q", gotTest, gotCT)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(gotBody), &sent); err != nil || sent["a"] != float64(1) {
		t.Fatalf("body = %q err=%v", gotBody, err)
	}
}

func TestGatewayErrorIncludesProviderAndBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "  bad\n request  ", http.StatusUnauthorized)
	}))
	defer srv.Close()
	t.Setenv("CONNECTOR_BROKEN_GATEWAY_URL", srv.URL)
	gw := NewGateway()
	_, err := gw.Do(testContext(t), "broken", http.MethodGet, "/x", "", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "broken gateway returned 401") || !strings.Contains(err.Error(), "bad request") {
		t.Fatalf("err = %v", err)
	}
}

func TestGatewayCachesFailedLookup(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("SPRITES_GATEWAY_BASE", srv.URL)
	t.Setenv("PATH", "")
	t.Setenv("CONNECTOR_NOPE_GATEWAY_URL", "")
	t.Setenv("CONNECTOR_NOPE_ID", "")
	t.Setenv("SPRITES_VERSION", "")

	gw := NewGateway()
	_, err1 := gw.Resolve(testContext(t), "nope")
	_, err2 := gw.Resolve(testContext(t), "nope")
	if !errors.Is(err1, ErrNotConnected) || !errors.Is(err2, ErrNotConnected) {
		t.Fatalf("errors = %v / %v", err1, err2)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("gateway lookup ran %d times, want 1 (negative results should be cached)", n)
	}
	if gw.Connected(testContext(t), "nope") {
		t.Fatal("Connected should be false for a missing connector")
	}
}

func TestOpenRouterChatThroughGateway(t *testing.T) {
	var (
		mu       sync.Mutex
		gotPath  string
		gotAuth  string
		gotBody  map[string]any
		reply    = "  We agreed on January 15.  "
		finish   = "stop"
		status   = http.StatusOK
		respBody = ""
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotBody = parsed
		m, fi, st, rb := reply, finish, status, respBody
		mu.Unlock()
		if st != http.StatusOK {
			http.Error(w, rb, st)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message":       map[string]any{"content": m},
				"finish_reason": fi,
			}},
		})
	}))
	defer srv.Close()
	t.Setenv("CONNECTOR_OPENROUTER_GATEWAY_URL", srv.URL+"/v1/gateway/openrouter/abc")
	t.Setenv("OPENROUTER_MODEL", "test/model")

	or := NewOpenRouter(NewGateway())
	answer, err := or.Chat(testContext(t), "system prompt", "user prompt", 123)
	if err != nil {
		t.Fatal(err)
	}
	if answer != "We agreed on January 15." {
		t.Fatalf("answer = %q", answer)
	}
	mu.Lock()
	if gotPath != "/v1/gateway/openrouter/abc/v1/chat/completions" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "" {
		t.Fatalf("gateway call carried Authorization %q", gotAuth)
	}
	if gotBody["model"] != "test/model" || gotBody["max_tokens"] != float64(123) {
		t.Fatalf("body = %+v", gotBody)
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %+v", gotBody["messages"])
	}
	mu.Unlock()

	// A truncated answer is an error, not a silently shortened answer.
	mu.Lock()
	finish = "length"
	mu.Unlock()
	if _, err := or.Chat(testContext(t), "s", "u", 10); err == nil || !strings.Contains(err.Error(), "cut off") {
		t.Fatalf("truncated err = %v", err)
	}

	// Upstream errors include the response body.
	mu.Lock()
	status = http.StatusTooManyRequests
	respBody = "slow down"
	mu.Unlock()
	if _, err := or.Chat(testContext(t), "s", "u", 10); err == nil || !strings.Contains(err.Error(), "429") || !strings.Contains(err.Error(), "slow down") {
		t.Fatalf("upstream err = %v", err)
	}
}

func TestOpenRouterLocalKeyFallback(t *testing.T) {
	var (
		gotPath string
		gotAuth string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	t.Setenv("SPRITES_GATEWAY_BASE", "http://127.0.0.1:1")
	t.Setenv("PATH", "")
	t.Setenv("CONNECTOR_OPENROUTER_GATEWAY_URL", "")
	t.Setenv("CONNECTOR_OPENROUTER_ID", "")
	t.Setenv("OPENROUTER_BASE_URL", srv.URL)
	t.Setenv("OPENROUTER_API_KEY", "local-test-key")
	t.Setenv("OPENROUTER_MODEL", "test/model")

	or := NewOpenRouter(NewGateway())
	answer, err := or.Chat(testContext(t), "s", "u", 10)
	if err != nil || answer != "ok" {
		t.Fatalf("answer=%q err=%v", answer, err)
	}
	if gotPath != "/api/v1/chat/completions" || gotAuth != "Bearer local-test-key" {
		t.Fatalf("local fallback request path=%q auth=%q", gotPath, gotAuth)
	}
}

func TestOpenRouterURL(t *testing.T) {
	cases := map[string]string{
		"":                                     "https://openrouter.ai/api/v1/chat/completions",
		"https://openrouter.ai/api/v1":         "https://openrouter.ai/api/v1/chat/completions",
		"https://openrouter.ai/api/v1/":        "https://openrouter.ai/api/v1/chat/completions",
		"http://gw/v1/gateway/openrouter/abc":  "http://gw/v1/gateway/openrouter/abc/v1/chat/completions",
		"http://gw/v1/gateway/openrouter/abc/": "http://gw/v1/gateway/openrouter/abc/v1/chat/completions",
		"https://example.test/custom":          "https://example.test/custom/api/v1/chat/completions",
	}
	for in, want := range cases {
		if got := openRouterURL(in); got != want {
			t.Errorf("openRouterURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeepgramTranscribeAndSpeak(t *testing.T) {
	var (
		mu         sync.Mutex
		listenQ    string
		listenCT   string
		listenAuth string
		listenBody []byte
		speakQ     string
		speakCT    string
		speakText  string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/v1/listen":
			listenQ = r.URL.RawQuery
			listenCT = r.Header.Get("Content-Type")
			listenAuth = r.Header.Get("Authorization")
			listenBody = body
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"results":{"channels":[{"alternatives":[{
					"transcript":"maybe we could launch",
					"words":[
						{"word":"maybe","punctuated_word":"Maybe","start":0.1,"end":0.3,"speaker":0},
						{"word":"launch","punctuated_word":"launch.","start":0.6,"end":0.9,"speaker":1}
					]
				}]}]}
			}`))
		case "/v1/speak":
			speakQ = r.URL.RawQuery
			speakCT = r.Header.Get("Content-Type")
			var doc struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(body, &doc)
			speakText = doc.Text
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = w.Write([]byte("mp3-audio"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("CONNECTOR_DEEPGRAM_GATEWAY_URL", srv.URL)
	t.Setenv("DEEPGRAM_MODEL", "nova-3")
	t.Setenv("DEEPGRAM_TTS_MODEL", "aura-2-thalia-en")
	t.Setenv("DEEPGRAM_LANGUAGE", "en")

	dg := NewDeepgram(NewGateway())
	if !dg.Connected(testContext(t)) {
		t.Fatal("Deepgram should resolve through the env override")
	}
	wav := []byte("RIFF-fake-wav")
	tr, err := dg.Transcribe(testContext(t), wav)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Text != "maybe we could launch" || len(tr.Words) != 2 {
		t.Fatalf("transcript = %+v", tr)
	}
	if tr.Words[1].Speaker == nil || *tr.Words[1].Speaker != 1 || tr.Words[1].Punctuated != "launch." {
		t.Fatalf("words = %+v", tr.Words)
	}
	mu.Lock()
	if !strings.Contains(listenQ, "model=nova-3") || !strings.Contains(listenQ, "diarize=true") || !strings.Contains(listenQ, "smart_format=true") || !strings.Contains(listenQ, "language=en") {
		t.Fatalf("listen query = %q", listenQ)
	}
	if listenCT != "audio/wav" || listenAuth != "" || string(listenBody) != string(wav) {
		t.Fatalf("listen request CT=%q auth=%q body=%q", listenCT, listenAuth, listenBody)
	}
	mu.Unlock()

	audioBytes, mime, err := dg.Speak(testContext(t), "  Hello there.  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(audioBytes) != "mp3-audio" || mime != "audio/mpeg" {
		t.Fatalf("speak returned %q %q", audioBytes, mime)
	}
	mu.Lock()
	if speakCT != "application/json" || !strings.Contains(speakQ, "model=aura-2-thalia-en") || speakText != "Hello there." {
		t.Fatalf("speak request CT=%q query=%q text=%q", speakCT, speakQ, speakText)
	}
	mu.Unlock()
	if _, _, err := dg.Speak(testContext(t), "   "); err == nil {
		t.Fatal("empty speech should fail")
	}
	if _, err := dg.Transcribe(testContext(t), nil); err == nil {
		t.Fatal("empty audio should fail")
	}
}

func TestAgentMailSendsThroughGateway(t *testing.T) {
	var (
		mu      sync.Mutex
		gotPath string
		gotAuth string
		gotBody map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotBody = parsed
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message_id":"msg_1","thread_id":"th_1"}`))
	}))
	defer srv.Close()
	t.Setenv("CONNECTOR_AGENTMAIL_GATEWAY_URL", srv.URL)
	t.Setenv("AGENTMAIL_INBOX", "okyeame@agentmail.to")

	am := NewAgentMail(NewGateway())
	if !am.Connected(testContext(t)) {
		t.Fatal("AgentMail should be connected with inbox and gateway")
	}
	res, err := am.Send(testContext(t), "boss@example.com", "Meeting recap: Launch", "Decisions...")
	if err != nil {
		t.Fatal(err)
	}
	if res.MessageID != "msg_1" || res.ThreadID != "th_1" {
		t.Fatalf("result = %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/v0/inboxes/okyeame@agentmail.to/messages/send" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "" {
		t.Fatalf("gateway call carried Authorization %q", gotAuth)
	}
	if gotBody["subject"] != "Meeting recap: Launch" || gotBody["text"] != "Decisions..." {
		t.Fatalf("body = %+v", gotBody)
	}
	to, _ := gotBody["to"].([]any)
	if len(to) != 1 || to[0] != "boss@example.com" {
		t.Fatalf("to = %+v", gotBody["to"])
	}

	// Without an inbox address it is not usable and must not call the gateway.
	t.Setenv("AGENTMAIL_INBOX", "")
	unset := NewAgentMail(NewGateway())
	if unset.Connected(testContext(t)) {
		t.Fatal("AgentMail without inbox must report not connected")
	}
	if _, err := unset.Send(testContext(t), "boss@example.com", "s", "t"); err == nil {
		t.Fatal("send without inbox should fail")
	}
}

func TestBoxUploadMultipart(t *testing.T) {
	var (
		mu        sync.Mutex
		gotPath   string
		gotAuth   string
		attrs     map[string]any
		fileName  string
		fileBytes []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var parsed map[string]any
		_ = json.Unmarshal([]byte(r.FormValue("attributes")), &parsed)
		f, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(f)
		mu.Lock()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		attrs = parsed
		fileName = hdr.Filename
		fileBytes = data
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entries":[{"id":"4242","name":"notes.md"}]}`))
	}))
	defer srv.Close()
	t.Setenv("CONNECTOR_BOX_GATEWAY_URL", srv.URL)
	t.Setenv("BOX_FOLDER_ID", "folder-7")

	bx := NewBox(NewGateway())
	if !bx.Connected(testContext(t)) {
		t.Fatal("Box should be connected")
	}
	filed, err := bx.Upload(testContext(t), "notes.md", []byte("# Notes\n"))
	if err != nil {
		t.Fatal(err)
	}
	if filed.Provider != "box" || filed.ID != "4242" || filed.Name != "notes.md" || filed.URL != "https://app.box.com/file/4242" {
		t.Fatalf("filed = %+v", filed)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/2.0/files/content" || gotAuth != "" {
		t.Fatalf("path=%q auth=%q", gotPath, gotAuth)
	}
	if attrs["name"] != "notes.md" {
		t.Fatalf("attributes = %+v", attrs)
	}
	parent, _ := attrs["parent"].(map[string]any)
	if parent["id"] != "folder-7" {
		t.Fatalf("parent = %+v", parent)
	}
	if fileName != "notes.md" || string(fileBytes) != "# Notes\n" {
		t.Fatalf("file = %q %q", fileName, fileBytes)
	}
	if _, err := bx.Upload(testContext(t), "empty.txt", nil); err == nil {
		t.Fatal("empty upload should fail")
	}
}

func TestPineconeUpsertAndSearch(t *testing.T) {
	var (
		mu            sync.Mutex
		upsertPath    string
		upsertCT      string
		upsertAuth    string
		upsertVersion string
		upsertBody    string
		searchBody    map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/upsert"):
			upsertPath = r.URL.Path
			upsertCT = r.Header.Get("Content-Type")
			upsertAuth = r.Header.Get("Authorization")
			upsertVersion = r.Header.Get("X-Pinecone-Api-Version")
			upsertBody = string(body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/search"):
			var parsed map[string]any
			_ = json.Unmarshal(body, &parsed)
			searchBody = parsed
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":{"hits":[
				{"id":"h1","_score":0.83,"fields":{"chunk_text":"We quoted forty thousand dollars.","meeting_id":"m1","title":"Acme pricing","date":"2026-12-01T09:00:00Z"}},
				{"id":"h2","_score":0.5,"fields":{"text":"Second hit","meeting_id":"m2"}}
			]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("CONNECTOR_PINECONE_GATEWAY_URL", srv.URL)
	t.Setenv("PINECONE_NAMESPACE", "okyeame-test")
	t.Setenv("PINECONE_API_VERSION", "2025-10")

	pc := NewPinecone(NewGateway())
	if !pc.Connected(testContext(t)) {
		t.Fatal("Pinecone should be connected")
	}
	if err := pc.Upsert(testContext(t), nil); err != nil {
		t.Fatalf("empty upsert should be a no-op: %v", err)
	}
	err := pc.Upsert(testContext(t), []PineconeRecord{
		{ID: "m1-transcript-00", Text: "We quoted forty thousand dollars.", Fields: map[string]any{"meeting_id": "m1", "title": "Acme pricing"}},
		{ID: "m1-summary", Text: "Pricing call summary.", Fields: map[string]any{"meeting_id": "m1", "_id": "ignored", "chunk_text": "ignored"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := pc.Search(testContext(t), "what did we quote Acme?", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].MeetingID != "m1" || hits[0].Text != "We quoted forty thousand dollars." || hits[0].Title != "Acme pricing" || hits[0].Score != 0.83 {
		t.Fatalf("hits = %+v", hits)
	}
	if hits[1].Text != "Second hit" || hits[1].MeetingID != "m2" {
		t.Fatalf("second hit = %+v", hits[1])
	}
	mu.Lock()
	defer mu.Unlock()
	if upsertPath != "/records/namespaces/okyeame-test/upsert" {
		t.Fatalf("upsert path = %q", upsertPath)
	}
	if upsertCT != "application/x-ndjson" || upsertAuth != "" || upsertVersion != "2025-10" {
		t.Fatalf("upsert CT=%q auth=%q version=%q", upsertCT, upsertAuth, upsertVersion)
	}
	lines := strings.Split(strings.TrimSpace(upsertBody), "\n")
	if len(lines) != 2 {
		t.Fatalf("upsert lines = %d: %s", len(lines), upsertBody)
	}
	var first, second map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	if first["_id"] != "m1-transcript-00" || first["chunk_text"] != "We quoted forty thousand dollars." || first["meeting_id"] != "m1" {
		t.Fatalf("first record = %+v", first)
	}
	if second["_id"] != "m1-summary" || second["chunk_text"] != "Pricing call summary." {
		t.Fatalf("second record should not let fields override _id/chunk_text: %+v", second)
	}
	if searchBody["fields"] == nil {
		t.Fatalf("search body = %+v", searchBody)
	}
}
