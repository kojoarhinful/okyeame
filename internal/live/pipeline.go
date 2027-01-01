// Package live runs a meeting while it is happening: it accepts separate
// audio streams, transcribes rolling windows, answers spoken questions, and
// finalizes the meeting into notes, a recap draft, and searchable memory.
package live

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"okyeame/internal/analysis"
	"okyeame/internal/connectors"
	"okyeame/internal/meetings"
)

var (
	ErrNotLive       = errors.New("this meeting is not live")
	ErrBadAudio      = errors.New("audio must be 16 kHz mono 16-bit PCM")
	ErrEmptyQuestion = errors.New("the question is empty")
)

type Chat interface {
	Chat(ctx context.Context, system, user string, maxTokens int) (string, error)
}

type ASR interface {
	Transcribe(ctx context.Context, wav []byte) (*connectors.Transcript, error)
}

type TTS interface {
	Speak(ctx context.Context, text string) ([]byte, string, error)
}

// Streamer opens a realtime speech-to-text connection. Deepgram satisfies it
// when DEEPGRAM_API_KEY is set; otherwise live sessions fall back to REST.
type Streamer interface {
	StreamEnabled() bool
	OpenStream(ctx context.Context, opts connectors.StreamOptions, onEvent func(connectors.StreamEvent)) (connectors.AudioStream, error)
}

type Pipeline struct {
	store    *meetings.Store
	analyzer *analysis.Analyzer
	asr      ASR
	streamer Streamer
	tts      TTS
	chat     Chat
	pinecone *connectors.Pinecone
	box      *connectors.Box
	logf     func(string, ...any)
	now      func() time.Time
	preview  bool // rest-mode live previews while an utterance is still open

	mu         sync.Mutex
	sessions   map[string]*Session
	finalizing map[string]bool // one finalize at a time per meeting
}

type Options struct {
	Store    *meetings.Store
	Analyzer *analysis.Analyzer
	ASR      ASR
	Streamer Streamer
	Preview  bool // REST-mode live previews while an utterance is still open
	TTS      TTS
	Chat     Chat
	Pinecone *connectors.Pinecone
	Box      *connectors.Box
	Logf     func(string, ...any)
}

func NewPipeline(opts Options) *Pipeline {
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.Analyzer == nil {
		opts.Analyzer = analysis.New(opts.Chat, opts.Logf)
	}
	return &Pipeline{
		store:      opts.Store,
		analyzer:   opts.Analyzer,
		asr:        opts.ASR,
		streamer:   opts.Streamer,
		tts:        opts.TTS,
		chat:       opts.Chat,
		pinecone:   opts.Pinecone,
		box:        opts.Box,
		logf:       opts.Logf,
		now:        time.Now,
		preview:    opts.Preview,
		sessions:   map[string]*Session{},
		finalizing: map[string]bool{},
	}
}

// Start creates a meeting record and a live session for it.
func (p *Pipeline) Start(ctx context.Context, title string) (*meetings.Meeting, error) {
	now := p.now().UTC()
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Meeting " + now.Format("2 Jan 2006, 15:04")
	}
	m := &meetings.Meeting{
		ID:         p.store.NewID(now),
		Title:      title,
		Status:     meetings.StatusRecording,
		StartedAt:  now,
		Segments:   []meetings.Segment{},
		Questions:  []meetings.Question{},
		Recordings: map[string]string{},
		Warnings:   []string{},
		Analysis: meetings.Analysis{
			Decisions:   []meetings.Decision{},
			ActionItems: []meetings.ActionItem{},
			Unanswered:  []string{},
		},
	}
	if err := p.store.Create(m); err != nil {
		return nil, err
	}
	sctx, cancel := context.WithCancel(context.Background())
	s := &Session{
		p:           p,
		id:          m.ID,
		ctx:         sctx,
		cancel:      cancel,
		meeting:     m,
		streams:     map[string]*streamState{},
		warningSeen: map[string]bool{},
		interim:     map[string]meetings.Interim{},
	}
	p.mu.Lock()
	p.sessions[m.ID] = s
	p.mu.Unlock()
	return cloneMeeting(m), nil
}

// Audio appends raw PCM to one of the meeting's source streams. The source
// identifies who is talking: "tab" is the shared call audio, "mic" is the
// user's microphone when the tab is shared, and "room" is a microphone-only
// session where Deepgram's diarization labels the speakers.
func (p *Pipeline) Audio(ctx context.Context, id, source string, pcm []byte) error {
	if !validSource(source) {
		return fmt.Errorf("%w: unknown source %q", ErrBadAudio, source)
	}
	s := p.session(id)
	if s == nil {
		return p.notLiveError(id)
	}
	return s.appendAudio(source, pcm)
}

// Meeting returns the live in-memory snapshot (including interim transcript
// for active sources) when the meeting is recording, otherwise the stored copy.
func (p *Pipeline) Meeting(id string) (*meetings.Meeting, error) {
	if s := p.session(id); s != nil {
		return s.snapshot(), nil
	}
	return p.store.Get(id)
}

func (p *Pipeline) Ask(ctx context.Context, id string, wav []byte, text string) (*AskResult, error) {
	if s := p.session(id); s != nil {
		return s.ask(ctx, wav, text)
	}
	return p.askFinished(ctx, id, text)
}

// notLiveError distinguishes a meeting that does not exist (404) from one that
// exists but has already finished (409).
func (p *Pipeline) notLiveError(id string) error {
	if _, err := p.store.Get(id); err != nil {
		if errors.Is(err, meetings.ErrNotFound) {
			return meetings.ErrNotFound
		}
	}
	return ErrNotLive
}

// Stop finishes the meeting: it flushes the transcript, produces the analysis
// and recap draft, indexes history, and archives files when those connectors
// are available. It never sends email.
func (p *Pipeline) Stop(ctx context.Context, id string) (*meetings.Meeting, error) {
	p.mu.Lock()
	if p.finalizing[id] {
		p.mu.Unlock()
		// wait briefly for the in-flight finalize, then return the stored meeting
		time.Sleep(50 * time.Millisecond)
		return p.store.Get(id)
	}
	s := p.sessions[id]
	p.mu.Unlock()
	if s == nil {
		m, err := p.store.Get(id)
		if err != nil {
			return nil, err
		}
		if m.Status == meetings.StatusComplete {
			return m, nil
		}
		// a restart interrupted this meeting: write it up from what was saved once
		if m.Status == meetings.StatusFailed {
			p.mu.Lock()
			if p.finalizing[id] {
				p.mu.Unlock()
				return p.store.Get(id)
			}
			p.finalizing[id] = true
			p.mu.Unlock()
			p.finalize(m)
			p.mu.Lock()
			delete(p.finalizing, id)
			p.mu.Unlock()
			return p.store.Get(id)
		}
		return nil, ErrNotLive
	}
	m, err := s.stop()
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	delete(p.sessions, id)
	if p.finalizing[id] {
		p.mu.Unlock()
		return p.store.Get(id)
	}
	p.finalizing[id] = true
	p.mu.Unlock()
	p.finalize(m)
	p.mu.Lock()
	delete(p.finalizing, id)
	p.mu.Unlock()
	return p.store.Get(id)
}

// StopAll stops every live session (used on server shutdown so wav headers are written).
func (p *Pipeline) StopAll(ctx context.Context) {
	p.mu.Lock()
	ids := make([]string, 0, len(p.sessions))
	for id := range p.sessions {
		ids = append(ids, id)
	}
	p.mu.Unlock()
	for _, id := range ids {
		if _, err := p.Stop(ctx, id); err != nil {
			p.logf("stop meeting %s on shutdown: %v", id, err)
		}
	}
}

func (p *Pipeline) session(id string) *Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessions[id]
}

func (p *Pipeline) LiveCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.sessions)
}

func (p *Pipeline) finalize(m *meetings.Meeting) {
	if p.store.Deleted(m.ID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	a, err := p.analyzer.Analyze(ctx, m)
	if err != nil {
		p.logf("meeting %s analysis fallback: %v", m.ID, err)
		m.Warnings = append(m.Warnings, "AI analysis was unavailable, so Okyeame used local extraction.")
	}
	m.Analysis = a
	subject, body := analysis.ComposeRecap(m)
	now := time.Now().UTC()
	m.Recap = meetings.Recap{
		Subject:        subject,
		Body:           body,
		DraftUpdatedAt: &now,
	}
	m.Status = meetings.StatusComplete
	m.Warnings = dedupeStrings(m.Warnings)
	if dir, err := p.store.MeetingDir(m.ID); err == nil {
		if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte(analysis.BuildNotes(m)), 0o600); err != nil {
			p.logf("meeting %s: writing notes.md failed: %v", m.ID, err)
			m.Warnings = append(m.Warnings, "The local notes file could not be written.")
		} else {
			m.NotesFile = "notes.md"
		}
	}
	if p.store.Deleted(m.ID) {
		return
	}
	if err := p.store.Save(m); err != nil {
		p.logf("meeting %s: saving analysis failed: %v", m.ID, err)
	}

	p.indexMeeting(ctx, m)
	p.archiveMeeting(ctx, m)

	if p.store.Deleted(m.ID) {
		return
	}
	m.Warnings = dedupeStrings(m.Warnings)
	if err := p.store.Save(m); err != nil {
		p.logf("meeting %s: final save failed: %v", m.ID, err)
	}
}

func (p *Pipeline) indexMeeting(ctx context.Context, m *meetings.Meeting) {
	if p.pinecone == nil || !p.pinecone.Connected(ctx) {
		return
	}
	records := historyRecords(m)
	if len(records) == 0 {
		return
	}
	ictx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if err := p.pinecone.Upsert(ictx, records); err != nil {
		p.logf("meeting %s: Pinecone indexing failed: %v", m.ID, err)
		m.Warnings = append(m.Warnings, "Pinecone indexing failed; this meeting is still searchable locally.")
		return
	}
	m.HistoryIndexed = true
}

func (p *Pipeline) archiveMeeting(ctx context.Context, m *meetings.Meeting) {
	if p.box == nil || !p.box.Connected(ctx) {
		return
	}
	dir, err := p.store.MeetingDir(m.ID)
	if err != nil {
		return
	}
	notes := analysis.BuildNotes(m)
	files := []struct {
		name string
		data []byte
	}{
		{name: "okyeame-" + m.ID + "-notes.md", data: []byte(notes)},
	}
	sources := make([]string, 0, len(m.Recordings))
	for source := range m.Recordings {
		sources = append(sources, source)
	}
	sort.Strings(sources)
	for _, source := range sources {
		raw, err := os.ReadFile(filepath.Join(dir, m.Recordings[source]))
		if err != nil {
			p.logf("meeting %s: reading %s for Box failed: %v", m.ID, source, err)
			continue
		}
		files = append(files, struct {
			name string
			data []byte
		}{name: "okyeame-" + m.ID + "-meeting-" + source + ".wav", data: raw})
	}
	for _, f := range files {
		uctx, cancel := context.WithTimeout(ctx, 180*time.Second)
		filed, err := p.box.Upload(uctx, f.name, f.data)
		cancel()
		if err != nil {
			p.logf("meeting %s: Box upload %s failed: %v", m.ID, f.name, err)
			m.Warnings = append(m.Warnings, "Box archive failed for "+f.name+"; the file is still saved in Okyeame.")
			continue
		}
		m.Archive = append(m.Archive, *filed)
	}
}

// PurgeRemote removes provider-side copies for a meeting (pinecone + box).
// local files are removed separately by the store.
func (p *Pipeline) PurgeRemote(ctx context.Context, m *meetings.Meeting) {
	if m == nil {
		return
	}
	if p.pinecone != nil {
		pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		if err := p.pinecone.DeleteByMeeting(pctx, m.ID); err != nil {
			p.logf("meeting %s: pinecone delete: %v", m.ID, err)
		}
		cancel()
	}
	if p.box != nil {
		for _, f := range m.Archive {
			if f.Provider != "box" || f.ID == "" {
				continue
			}
			bctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if err := p.box.Delete(bctx, f.ID); err != nil {
				p.logf("meeting %s: box delete %s: %v", m.ID, f.ID, err)
			}
			cancel()
		}
	}
}

// searchHistory combines the local meeting archive with Pinecone when it is
// connected. Local hits are always available, so memory never depends on a
// single provider.
func (p *Pipeline) searchHistory(ctx context.Context, query, excludeID string, limit int) []meetings.HistoryHit {
	if limit <= 0 {
		limit = 4
	}
	hits := p.store.Search(query, excludeID, limit)
	if p.pinecone == nil || !p.pinecone.Connected(ctx) {
		return hits
	}
	seen := map[string]bool{}
	for _, h := range hits {
		seen[h.MeetingID] = true
	}
	pctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	remote, err := p.pinecone.Search(pctx, query, limit)
	if err != nil {
		p.logf("Pinecone search skipped: %v", err)
		return hits
	}
	for _, h := range remote {
		if h.MeetingID == "" || h.MeetingID == excludeID || seen[h.MeetingID] || p.store.Deleted(h.MeetingID) || strings.TrimSpace(h.Text) == "" {
			continue
		}
		hit := meetings.HistoryHit{
			MeetingID: h.MeetingID,
			Title:     h.Title,
			Date:      h.Date,
			Snippet:   compact(h.Text, 320),
			Score:     h.Score,
			Source:    "pinecone",
		}
		if m, err := p.store.Get(h.MeetingID); err == nil {
			if hit.Title == "" {
				hit.Title = m.Title
			}
			if hit.Date == "" {
				hit.Date = m.StartedAt.UTC().Format(time.RFC3339)
			}
		}
		if hit.Title == "" {
			hit.Title = "Earlier meeting"
		}
		seen[h.MeetingID] = true
		hits = append(hits, hit)
		if len(hits) >= limit {
			break
		}
	}
	return hits
}

// historyRecords builds the text records that Pinecone indexes for a meeting:
// a structured summary record plus transcript chunks.
func historyRecords(m *meetings.Meeting) []connectors.PineconeRecord {
	date := m.StartedAt.UTC().Format(time.RFC3339)
	fields := func(kind string) map[string]any {
		return map[string]any{
			"meeting_id": m.ID,
			"title":      m.Title,
			"date":       date,
			"kind":       kind,
		}
	}
	var out []connectors.PineconeRecord

	segments := append([]meetings.Segment(nil), m.Segments...)
	sort.SliceStable(segments, func(i, j int) bool { return segments[i].Start < segments[j].Start })
	const chunkChars = 1200
	const maxChunks = 120 // covers multi-hour meetings without dropping the middle
	for i, n := 0, 0; i < len(segments) && n < maxChunks; n++ {
		var b strings.Builder
		for i < len(segments) {
			seg := segments[i]
			line := fmt.Sprintf("[%s] %s: %s\n", analysis.FormatTime(seg.Start), speakerOr(seg.Speaker), strings.TrimSpace(seg.Text))
			// open a new chunk when appending this segment would make it large,
			// unless the chunk is still empty.
			if b.Len() > 0 && b.Len()+len(line) > chunkChars {
				break
			}
			b.WriteString(line)
			i++
		}
		if strings.TrimSpace(b.String()) != "" {
			out = append(out, connectors.PineconeRecord{
				ID:     fmt.Sprintf("%s-transcript-%03d", m.ID, n),
				Text:   strings.TrimSpace(b.String()),
				Fields: fields("transcript"),
			})
		}
	}

	if summary := analysisNotesForIndex(m); summary != "" {
		out = append(out, connectors.PineconeRecord{
			ID:     m.ID + "-summary",
			Text:   summary,
			Fields: fields("summary"),
		})
	}
	return out
}

func analysisNotesForIndex(m *meetings.Meeting) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Meeting: %s\nDate: %s\n", m.Title, m.StartedAt.UTC().Format("Mon, 2 Jan 2006 15:04 UTC"))
	if s := strings.TrimSpace(m.Analysis.Summary); s != "" {
		b.WriteString("Summary: " + s + "\n")
	}
	for _, d := range m.Analysis.Decisions {
		label := "PROPOSED"
		if d.Status == "confirmed" {
			label = "CONFIRMED"
		}
		fmt.Fprintf(&b, "Decision [%s]: %s\n", label, d.Text)
	}
	for _, it := range m.Analysis.ActionItems {
		fmt.Fprintf(&b, "Action item: %s", it.Task)
		if it.Owner != "" {
			fmt.Fprintf(&b, " (owner: %s)", it.Owner)
		}
		if it.Deadline != "" {
			fmt.Fprintf(&b, " (due: %s)", it.Deadline)
		}
		b.WriteString("\n")
	}
	for _, q := range m.Analysis.Unanswered {
		fmt.Fprintf(&b, "Open question: %s\n", q)
	}
	out := strings.TrimSpace(b.String())
	if strings.TrimSpace(m.Analysis.Summary) == "" && len(m.Analysis.Decisions) == 0 && len(m.Analysis.ActionItems) == 0 && len(m.Analysis.Unanswered) == 0 && len(m.Segments) == 0 {
		return ""
	}
	return out
}

func speakerOr(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Speaker"
	}
	return s
}

func dedupeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
