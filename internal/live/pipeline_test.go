package live

import (
	"context"
	"errors"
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

	"okyeame/internal/audio"
	"okyeame/internal/connectors"
	"okyeame/internal/meetings"
)

type fakeASR struct {
	mu     sync.Mutex
	calls  int
	wavs   [][]byte
	script func(call int, wav []byte) (*connectors.Transcript, error)
}

func (f *fakeASR) Transcribe(ctx context.Context, wav []byte) (*connectors.Transcript, error) {
	f.mu.Lock()
	f.calls++
	call := f.calls
	f.wavs = append(f.wavs, append([]byte(nil), wav...))
	f.mu.Unlock()
	if f.script != nil {
		return f.script(call, wav)
	}
	return wordsTranscript(w("hello", 0.2, 0.5), w("everyone.", 0.5, 0.9)), nil
}

func (f *fakeASR) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

type fakeChat struct {
	mu      sync.Mutex
	replies []string
	err     error
	systems []string
	users   []string
	maxToks []int
}

func (f *fakeChat) Chat(ctx context.Context, system, user string, maxTokens int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.systems = append(f.systems, system)
	f.users = append(f.users, user)
	f.maxToks = append(f.maxToks, maxTokens)
	if f.err != nil {
		return "", f.err
	}
	if len(f.replies) == 0 {
		return "", errors.New("no scripted reply")
	}
	reply := f.replies[0]
	if len(f.replies) > 1 {
		f.replies = f.replies[1:]
	}
	return reply, nil
}

func (f *fakeChat) lastUser() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.users) == 0 {
		return ""
	}
	return f.users[len(f.users)-1]
}

func (f *fakeChat) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.users)
}

type fakeTTS struct {
	mu     sync.Mutex
	audio  []byte
	mime   string
	err    error
	spoken []string
}

func (f *fakeTTS) Speak(ctx context.Context, text string) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spoken = append(f.spoken, text)
	if f.err != nil {
		return nil, "", f.err
	}
	return f.audio, f.mime, nil
}

func w(text string, start, end float64) connectors.Word {
	return connectors.Word{Word: strings.ToLower(strings.Trim(text, ".,!?")), Punctuated: text, Start: start, End: end}
}

func diff(a, b float64) float64 {
	if a > b {
		return a - b
	}
	return b - a
}

func wordsTranscript(words ...connectors.Word) *connectors.Transcript {
	var text []string
	for _, word := range words {
		text = append(text, word.Punctuated)
	}
	return &connectors.Transcript{Text: strings.Join(text, " "), Words: words}
}

func newTestPipeline(t *testing.T, opts Options) *Pipeline {
	t.Helper()
	store, err := meetings.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	opts.Store = store
	if opts.Logf == nil {
		opts.Logf = t.Logf
	}
	return NewPipeline(opts)
}

// pcmForMillis returns ms milliseconds of silent 16-bit PCM.
func pcmForMillis(ms int) []byte {
	return make([]byte, sampleRate*ms/1000*2)
}

// voicedPCM returns ms milliseconds of a 220 Hz tone loud enough to pass the
// live transcriber's energy gate.
func voicedPCM(ms int) []byte {
	n := sampleRate * ms / 1000
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		sample := int16(6000 * math.Sin(2*math.Pi*220*float64(i)/sampleRate))
		out[2*i] = byte(uint16(sample))
		out[2*i+1] = byte(uint16(sample) >> 8)
	}
	return out
}

// feedVoiced feeds ms milliseconds of voiced audio in 100ms chunks.
func feedVoiced(t *testing.T, p *Pipeline, id, source string, ms int) {
	t.Helper()
	for done := 0; done < ms; done += 100 {
		step := 100
		if done+step > ms {
			step = ms - done
		}
		if err := p.Audio(context.Background(), id, source, voicedPCM(step)); err != nil {
			t.Fatal(err)
		}
	}
}

// speakAndPause feeds one utterance followed by enough silence to close it.
func speakAndPause(t *testing.T, p *Pipeline, id, source string, speechMS, pauseMS int) {
	t.Helper()
	feedVoiced(t, p, id, source, speechMS)
	feed(t, p, id, source, pauseMS)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// feed feeds ms milliseconds of audio in 100ms chunks.
func feed(t *testing.T, p *Pipeline, id, source string, ms int) {
	t.Helper()
	for done := 0; done < ms; done += 100 {
		chunk := pcmForMillis(100)
		if done+100 > ms {
			chunk = pcmForMillis(ms - done)
		}
		if err := p.Audio(context.Background(), id, source, chunk); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStreamsKeepSourcesAndQuestionsSeparate(t *testing.T) {
	asr := &fakeASR{script: func(call int, wav []byte) (*connectors.Transcript, error) {
		switch call {
		case 1:
			return wordsTranscript(w("hello", 0.2, 0.5), w("everyone.", 0.5, 0.9)), nil
		case 2:
			return wordsTranscript(w("thanks", 0.2, 0.5), w("team.", 0.5, 0.9)), nil
		default:
			return wordsTranscript(w("hello", 0.2, 0.5), w("everyone.", 0.5, 0.9)), nil
		}
	}}
	chat := &fakeChat{replies: []string{"We said hello."}}
	tts := &fakeTTS{audio: []byte("spoken-audio"), mime: "audio/mpeg"}
	p := newTestPipeline(t, Options{ASR: asr, Chat: chat, TTS: tts})

	m, err := p.Start(context.Background(), "Client sync")
	if err != nil {
		t.Fatal(err)
	}

	speakAndPause(t, p, m.ID, SourceTab, 1200, 700)
	waitFor(t, "tab transcription", func() bool { return asr.count() == 1 })
	speakAndPause(t, p, m.ID, SourceMic, 1200, 700)
	waitFor(t, "mic transcription", func() bool { return asr.count() == 2 })

	// A voice question is recorded in its own stream, not in either meeting feed.
	questionWAV := audio.WrapPCM(make([]byte, 1600), sampleRate)
	res, err := p.Ask(context.Background(), m.ID, questionWAV, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Question.InputMode != "voice" || res.Question.QuestionText != "hello everyone." {
		t.Fatalf("question = %+v", res.Question)
	}
	if string(res.AnswerAudio) != "spoken-audio" || res.AnswerMIME != "audio/mpeg" {
		t.Fatalf("spoken answer = %q mime=%q", res.AnswerAudio, res.AnswerMIME)
	}

	got, err := p.Stop(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Recordings) != 2 || got.Recordings[SourceTab] != "meeting-tab.wav" || got.Recordings[SourceMic] != "meeting-mic.wav" {
		t.Fatalf("recordings = %+v", got.Recordings)
	}
	dir, err := p.store.MeetingDir(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"meeting-tab.wav", "meeting-mic.wav", "questions/q001.wav"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Size() == 0 {
			t.Fatalf("missing recording %s: %v", name, err)
		}
	}
	savedQ, err := os.ReadFile(filepath.Join(dir, "questions/q001.wav"))
	if err != nil {
		t.Fatal(err)
	}
	if string(savedQ) != string(questionWAV) {
		t.Fatal("question audio was not stored byte-for-byte")
	}
	bySource := map[string]meetings.Segment{}
	for _, seg := range got.Segments {
		bySource[seg.Source] = seg
	}
	if bySource[SourceTab].Speaker != "Others" || bySource[SourceTab].Text != "hello everyone." {
		t.Fatalf("tab segment = %+v", bySource[SourceTab])
	}
	if bySource[SourceMic].Speaker != "You" || bySource[SourceMic].Text != "thanks team." {
		t.Fatalf("mic segment = %+v", bySource[SourceMic])
	}
	if len(got.Questions) != 1 || got.Questions[0].AudioFile != "questions/q001.wav" {
		t.Fatalf("questions = %+v", got.Questions)
	}
}

func TestEndpointedUtterancesUseAbsoluteTimestamps(t *testing.T) {
	asr := &fakeASR{}
	asr.script = func(call int, wav []byte) (*connectors.Transcript, error) {
		switch call {
		case 1:
			return wordsTranscript(w("one", 0.0, 0.3)), nil
		case 2:
			return wordsTranscript(w("two", 0.1, 0.4)), nil
		default:
			return wordsTranscript(), nil
		}
	}
	p := newTestPipeline(t, Options{ASR: asr})
	m, err := p.Start(context.Background(), "Utterance test")
	if err != nil {
		t.Fatal(err)
	}

	// Pure silence must not produce transcription calls.
	feed(t, p, m.ID, SourceMic, 1500)
	time.Sleep(40 * time.Millisecond)
	if asr.count() != 0 {
		t.Fatalf("silence triggered %d ASR calls", asr.count())
	}

	// 1.0s of speech, then 0.7s of silence closes the utterance.
	speakAndPause(t, p, m.ID, SourceMic, 1000, 700)
	waitFor(t, "first utterance", func() bool { return asr.count() == 1 })

	// More silence, then a second utterance starting at 2.2s.
	feed(t, p, m.ID, SourceMic, 500)
	speakAndPause(t, p, m.ID, SourceMic, 800, 700)
	waitFor(t, "second utterance", func() bool { return asr.count() == 2 })

	got, err := p.Stop(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if asr.count() != 2 {
		t.Fatalf("ASR calls = %d, want 2", asr.count())
	}
	// Each request carries one padded utterance, not a fixed rolling window.
	// First speech starts at 1.5s (after the initial silence), so the chunk
	// is [1.35s, 2.68s] = 21280 samples. The second starts 150ms before its
	// first voiced frame at 3.7s and ends at 4.5s + 0.18s trail:
	// [3.55s, 4.68s] = 18080 samples.
	wantSamples := []int{21280, 18080}
	for i, wav := range asr.wavs {
		if len(wav) != 44+wantSamples[i]*2 {
			t.Fatalf("call %d wav bytes = %d, want %d", i+1, len(wav), 44+wantSamples[i]*2)
		}
	}

	if len(got.Segments) != 2 {
		t.Fatalf("segments = %+v", got.Segments)
	}
	want := []struct {
		text  string
		start float64
		end   float64
	}{
		{"one", 1.35, 1.65},
		{"two", 3.65, 3.95},
	}
	for i, w := range want {
		seg := got.Segments[i]
		if seg.Text != w.text || diff(seg.Start, w.start) > 1e-6 || diff(seg.End, w.end) > 1e-6 {
			t.Fatalf("segment %d = %+v, want %+v", i, seg, w)
		}
		if seg.Source != SourceMic || seg.Speaker != "You" {
			t.Fatalf("segment %d labels = %+v", i, seg)
		}
	}
}

func TestLongMonologueSplitsWithoutOverlap(t *testing.T) {
	asr := &fakeASR{}
	asr.script = func(call int, wav []byte) (*connectors.Transcript, error) {
		if call == 1 {
			return wordsTranscript(w("first", 0.1, 0.4)), nil
		}
		return wordsTranscript(w("second", 0.1, 0.4)), nil
	}
	p := newTestPipeline(t, Options{ASR: asr})
	m, err := p.Start(context.Background(), "Long speech")
	if err != nil {
		t.Fatal(err)
	}
	// 7.5s of continuous speech: the first 7s chunk is emitted while speech
	// continues, and Stop flushes the remaining 0.5s (plus trail padding).
	feedVoiced(t, p, m.ID, SourceMic, 7500)
	waitFor(t, "first chunk", func() bool { return asr.count() == 1 })
	got, err := p.Stop(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if asr.count() != 2 {
		t.Fatalf("ASR calls = %d, want 2", asr.count())
	}
	if len(asr.wavs[0]) != 44+int(maxUtteranceSamples)*2 {
		t.Fatalf("first chunk bytes = %d", len(asr.wavs[0]))
	}
	// Stop clamps the final chunk to the received audio: only the 0.5s after
	// the 7s cut is left, with no trailing silence to pad it.
	if len(asr.wavs[1]) != 44+8000*2 {
		t.Fatalf("second chunk bytes = %d", len(asr.wavs[1]))
	}
	if len(got.Segments) != 2 {
		t.Fatalf("segments = %+v", got.Segments)
	}
	if got.Segments[0].Text != "first" || diff(got.Segments[0].Start, 0.1) > 1e-6 {
		t.Fatalf("first segment = %+v", got.Segments[0])
	}
	if got.Segments[1].Text != "second" || diff(got.Segments[1].Start, 7.1) > 1e-6 {
		t.Fatalf("second segment = %+v", got.Segments[1])
	}
}

func TestAskUsesHistoricalContextAndStoresQuestionSeparately(t *testing.T) {
	asr := &fakeASR{script: func(call int, wav []byte) (*connectors.Transcript, error) {
		if call == 1 {
			return &connectors.Transcript{Text: "What did we quote Acme last time?"}, nil
		}
		return &connectors.Transcript{Text: "And what did we agree today?"}, nil
	}}
	chat := &fakeChat{replies: []string{
		"We quoted Acme forty thousand dollars for the annual plan.",
		"Today you agreed to send the proposal by Friday.",
	}}
	tts := &fakeTTS{audio: []byte("mp3-bytes"), mime: "audio/mpeg"}
	p := newTestPipeline(t, Options{ASR: asr, Chat: chat, TTS: tts})

	earlier := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	prior := &meetings.Meeting{
		ID:        p.store.NewID(earlier),
		Title:     "Acme pricing call",
		Status:    meetings.StatusComplete,
		StartedAt: earlier,
		Segments: []meetings.Segment{
			{Start: 3, End: 8, Speaker: "Other", Source: "tab", Text: "We quoted Acme forty thousand dollars for the annual plan."},
		},
	}
	if err := p.store.Create(prior); err != nil {
		t.Fatal(err)
	}

	m, err := p.Start(context.Background(), "Acme follow-up")
	if err != nil {
		t.Fatal(err)
	}
	wav := audio.WrapPCM(pcmForMillis(300), sampleRate)
	res, err := p.Ask(context.Background(), m.ID, wav, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Question.InputMode != "voice" || res.Question.QuestionText != "What did we quote Acme last time?" {
		t.Fatalf("question = %+v", res.Question)
	}
	if res.Question.Answer != "We quoted Acme forty thousand dollars for the annual plan." {
		t.Fatalf("answer = %q", res.Question.Answer)
	}
	if !strings.Contains(strings.Join(res.Question.Sources, ","), prior.ID) {
		t.Fatalf("sources = %+v, want prior meeting %s", res.Question.Sources, prior.ID)
	}
	if string(res.AnswerAudio) != "mp3-bytes" || res.AnswerMIME != "audio/mpeg" {
		t.Fatalf("spoken answer = %q %q", res.AnswerAudio, res.AnswerMIME)
	}
	prompt := chat.lastUser()
	if !strings.Contains(prompt, "Acme pricing call") || !strings.Contains(prompt, "forty thousand dollars") {
		t.Fatalf("answer prompt did not include historical context:\n%s", prompt)
	}
	if !strings.Contains(chat.systems[0], "typed") {
		t.Fatalf("system prompt = %q", chat.systems[0])
	}
	if len(tts.spoken) != 1 || tts.spoken[0] != res.Question.Answer {
		t.Fatalf("TTS spoke %+v", tts.spoken)
	}

	// A typed question uses the same flow but creates no question audio file.
	res2, err := p.Ask(context.Background(), m.ID, nil, "And what did we agree today?")
	if err != nil {
		t.Fatal(err)
	}
	if res2.Question.ID != "q002" || res2.Question.InputMode != "text" || res2.Question.AudioFile != "" {
		t.Fatalf("text question = %+v", res2.Question)
	}
	dir, _ := p.store.MeetingDir(m.ID)
	entries, err := os.ReadDir(filepath.Join(dir, "questions"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "q001.wav" {
		t.Fatalf("question folder = %+v", entries)
	}
	stored, err := p.store.Get(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Questions) != 2 || stored.Questions[0].AudioFile != "questions/q001.wav" || stored.Recordings != nil && len(stored.Recordings) != 0 {
		t.Fatalf("stored meeting = %+v", stored)
	}
}

func TestAskFallsBackToTranscriptWhenNoModel(t *testing.T) {
	asr := &fakeASR{script: func(call int, wav []byte) (*connectors.Transcript, error) {
		return wordsTranscript(
			w("We", 0.0, 0.1), w("agreed", 0.1, 0.3), w("the", 0.3, 0.4),
			w("launch", 0.4, 0.6), w("date", 0.6, 0.8), w("is", 0.8, 0.9),
			w("January", 0.9, 1.1), w("15.", 1.1, 1.3),
		), nil
	}}
	p := newTestPipeline(t, Options{ASR: asr})
	m, err := p.Start(context.Background(), "Launch planning")
	if err != nil {
		t.Fatal(err)
	}
	speakAndPause(t, p, m.ID, SourceMic, 1200, 700)
	waitFor(t, "transcript", func() bool { return asr.count() == 1 })

	res, err := p.Ask(context.Background(), m.ID, nil, "What did we agree about the launch date?")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Question.Answer, "launch date is January 15") {
		t.Fatalf("fallback answer = %q", res.Question.Answer)
	}
	if len(res.Question.Sources) != 1 || res.Question.Sources[0] != "current-meeting" {
		t.Fatalf("sources = %+v", res.Question.Sources)
	}
	if len(res.AnswerAudio) != 0 {
		t.Fatalf("expected no TTS audio without a TTS provider")
	}
	unknown, err := p.Ask(context.Background(), m.ID, nil, "What is the marketing budget for billboards?")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(unknown.Question.Answer), "do not have enough") {
		t.Fatalf("unknown answer = %q", unknown.Question.Answer)
	}
	if _, err := p.Ask(context.Background(), m.ID, nil, "   "); !errors.Is(err, ErrEmptyQuestion) {
		t.Fatalf("empty question err = %v", err)
	}
}

func TestStopProducesDraftAndFallsBackWhenAnalysisFails(t *testing.T) {
	asr := &fakeASR{}
	chat := &fakeChat{err: errors.New("model offline")}
	p := newTestPipeline(t, Options{ASR: asr, Chat: chat})
	m, err := p.Start(context.Background(), "Website launch")
	if err != nil {
		t.Fatal(err)
	}
	speakAndPause(t, p, m.ID, SourceMic, 1200, 700)
	waitFor(t, "live transcript", func() bool { return asr.count() == 1 })

	got, err := p.Stop(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != meetings.StatusComplete || got.EndedAt == nil {
		t.Fatalf("status = %s ended=%v", got.Status, got.EndedAt)
	}
	if got.Analysis.GeneratedBy != "local-fallback" || got.Analysis.Summary == "" {
		t.Fatalf("analysis = %+v", got.Analysis)
	}
	if got.Recap.Subject != "Meeting recap: Website launch" || !strings.Contains(got.Recap.Body, "Confirmed decisions") || !strings.Contains(got.Recap.Body, "Proposed, not yet confirmed") {
		t.Fatalf("recap = %+v", got.Recap)
	}
	if got.Recap.SentAt != nil || got.Recap.Delivery != "" {
		t.Fatalf("recap must remain an unsent draft: %+v", got.Recap)
	}
	if len(got.Warnings) == 0 {
		t.Fatal("expected a warning about the failed analysis model")
	}

	// Stopping again returns the finished meeting; the session no longer takes audio.
	again, err := p.Stop(context.Background(), m.ID)
	if err != nil || again.Status != meetings.StatusComplete {
		t.Fatalf("second stop = %+v err=%v", again, err)
	}
	if err := p.Audio(context.Background(), m.ID, SourceMic, pcmForMillis(100)); !errors.Is(err, ErrNotLive) {
		t.Fatalf("audio after stop err = %v", err)
	}
	if _, err := p.Ask(context.Background(), m.ID, nil, "Anything?"); err != nil {
		t.Fatalf("ask after stop err = %v", err)
	}
}

func TestStopUsesModelDraftAndIndexesAndArchives(t *testing.T) {
	var (
		mu          sync.Mutex
		boxUploads  int
		pineUpserts int
		pineBody    string
		pineCT      string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/records/namespaces/"):
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/upsert") {
				pineUpserts++
				pineBody = string(body)
				pineCT = r.Header.Get("Content-Type")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":{}}`))
		case strings.HasPrefix(r.URL.Path, "/2.0/files/content"):
			boxUploads++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"entries":[{"id":"box-file-` + r.URL.Path + `","name":"file"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("CONNECTOR_PINECONE_GATEWAY_URL", server.URL)
	t.Setenv("CONNECTOR_BOX_GATEWAY_URL", server.URL)
	t.Setenv("CONNECTOR_AGENTMAIL_GATEWAY_URL", server.URL)

	gw := connectors.NewGateway()
	asr := &fakeASR{}
	chat := &fakeChat{replies: []string{`{
		"summary": "The team agreed to launch on January 15.",
		"decisions": [
			{"text": "Launch on January 15", "status": "confirmed", "evidence": "We agreed the launch date is January 15."},
			{"text": "Add a launch banner", "status": "confirmed", "evidence": "Maybe add a launch banner."}
		],
		"action_items": [{"task": "Send the staging link", "owner": "You", "deadline": "Friday", "evidence": "I will send the staging link by Friday."}],
		"unanswered_questions": ["Who updates the pricing page?"]
	}`}}
	p := newTestPipeline(t, Options{
		ASR:      asr,
		Chat:     chat,
		Pinecone: connectors.NewPinecone(gw),
		Box:      connectors.NewBox(gw),
	})
	m, err := p.Start(context.Background(), "Website launch")
	if err != nil {
		t.Fatal(err)
	}
	speakAndPause(t, p, m.ID, SourceMic, 1200, 700)
	waitFor(t, "live transcript", func() bool { return asr.count() == 1 })

	got, err := p.Stop(context.Background(), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != meetings.StatusComplete || got.Analysis.GeneratedBy != "openrouter" {
		t.Fatalf("meeting = %+v", got)
	}
	if len(got.Analysis.Decisions) != 2 || got.Analysis.Decisions[0].Status != "confirmed" || got.Analysis.Decisions[1].Status != "proposed" {
		t.Fatalf("decisions = %+v", got.Analysis.Decisions)
	}
	if !strings.Contains(got.Recap.Body, "Add a launch banner [PROPOSED]") || got.Recap.SentAt != nil {
		t.Fatalf("recap = %+v", got.Recap)
	}
	if !got.HistoryIndexed {
		t.Fatalf("history was not indexed; warnings=%v", got.Warnings)
	}
	if len(got.Archive) != 2 {
		t.Fatalf("archive = %+v, warnings=%v", got.Archive, got.Warnings)
	}
	for _, f := range got.Archive {
		if f.Provider != "box" || f.ID == "" {
			t.Fatalf("archive entry = %+v", f)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if boxUploads != 2 || pineUpserts != 1 {
		t.Fatalf("box uploads=%d pinecone upserts=%d", boxUploads, pineUpserts)
	}
	if pineCT != "application/x-ndjson" {
		t.Fatalf("Pinecone content type = %q", pineCT)
	}
	if !strings.Contains(pineBody, `"meeting_id":"`+m.ID+`"`) || !strings.Contains(pineBody, `"chunk_text"`) || !strings.Contains(pineBody, "January 15") {
		t.Fatalf("Pinecone body = %s", pineBody)
	}
}

func TestHistoryRecordsChunksTranscript(t *testing.T) {
	m := &meetings.Meeting{
		ID:        "m1",
		Title:     "Long call",
		StartedAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
		Segments: []meetings.Segment{
			{Start: 0, End: 2, Speaker: "Other", Text: strings.Repeat("pricing details ", 20)},
			{Start: 3, End: 5, Speaker: "You", Text: "We agreed to send the proposal."},
		},
		Analysis: meetings.Analysis{Summary: "Pricing was discussed."},
	}
	recs := historyRecords(m)
	if len(recs) < 2 {
		t.Fatalf("records = %+v", recs)
	}
	var foundSummary, foundTranscript bool
	for _, r := range recs {
		if r.Fields["meeting_id"] != "m1" || r.Fields["title"] != "Long call" {
			t.Fatalf("record fields = %+v", r.Fields)
		}
		if r.Fields["kind"] == "summary" && strings.Contains(r.Text, "Pricing was discussed.") {
			foundSummary = true
		}
		if r.Fields["kind"] == "transcript" && strings.Contains(r.Text, "[00:00] Other:") {
			foundTranscript = true
		}
	}
	if !foundSummary || !foundTranscript {
		t.Fatalf("records missing summary/transcript: %+v", recs)
	}
}

func TestAnalysisPromptFormattingForAnswers(t *testing.T) {
	m := &meetings.Meeting{Title: "Call", Segments: []meetings.Segment{{Start: 65, End: 70, Speaker: "You", Text: "We agreed on Friday."}}}
	prompt := buildAnswerPrompt(m, []meetings.HistoryHit{{MeetingID: "old", Title: "Earlier call", Date: "2026-12-01T09:00:00Z", Snippet: "We quoted forty thousand."}}, "When?")
	for _, want := range []string{"[01:05] You: We agreed on Friday.", "1 Dec 2026", "Earlier call", "We quoted forty thousand.", "QUESTION\nWhen?"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestRESTPreviewShowsInterimAndClearsOnFinal(t *testing.T) {
	asr := &fakeASR{}
	asr.script = func(call int, wav []byte) (*connectors.Transcript, error) {
		if len(wav) < 28000 {
			return wordsTranscript(w("partial", 0.1, 0.3), w("preview", 0.3, 0.6)), nil
		}
		return wordsTranscript(w("final", 0.1, 0.4), w("words.", 0.4, 0.7)), nil
	}
	p := newTestPipeline(t, Options{ASR: asr, Preview: true})
	m, err := p.Start(context.Background(), "Live preview")
	if err != nil {
		t.Fatal(err)
	}
	feedVoiced(t, p, m.ID, SourceMic, 700)
	waitFor(t, "interim preview", func() bool {
		snap, err := p.Meeting(m.ID)
		if err != nil {
			return false
		}
		in, ok := snap.Interim[SourceMic]
		return ok && in.Text == "partial preview" && in.Speaker == "You"
	})
	if snap, _ := p.Meeting(m.ID); len(snap.Segments) != 0 {
		t.Fatalf("preview should not commit final segments: %+v", snap.Segments)
	}
	feed(t, p, m.ID, SourceMic, 700)
	waitFor(t, "final segment", func() bool {
		snap, err := p.Meeting(m.ID)
		return err == nil && len(snap.Segments) == 1 && len(snap.Interim) == 0
	})
	snap, err := p.Meeting(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Segments[0].Text != "final words." {
		t.Fatalf("segment = %+v", snap.Segments[0])
	}
	if _, err := p.Stop(context.Background(), m.ID); err != nil {
		t.Fatal(err)
	}
}
