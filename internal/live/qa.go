package live

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"okyeame/internal/connectors"
	"okyeame/internal/meetings"
)

var ErrQuestionTooLong = errors.New("the question is too long")

type AskResult struct {
	Question    meetings.Question
	AnswerAudio []byte
	AnswerMIME  string
}

// ask answers a question from the live meeting, keeping the question audio in
// its own file under the meeting's questions folder. The question never enters
// the meeting audio streams, so both stay separate recordings.
func (s *Session) ask(ctx context.Context, wav []byte, text string) (*AskResult, error) {
	s.life.RLock()
	defer s.life.RUnlock()
	s.qaMu.Lock()
	defer s.qaMu.Unlock()

	s.mu.Lock()
	stopped := s.stopped
	s.mu.Unlock()
	if stopped {
		return nil, ErrNotLive
	}

	mode := "text"
	text = strings.TrimSpace(text)
	if len(wav) > 0 {
		mode = "voice"
		if s.p.asr == nil {
			return nil, fmt.Errorf("voice questions need speech recognition: %w", connectors.ErrNotConnected)
		}
		tr, err := s.p.asr.Transcribe(ctx, wav)
		if err != nil {
			return nil, fmt.Errorf("could not transcribe the question: %w", err)
		}
		text = strings.TrimSpace(tr.Text)
		if text == "" {
			return nil, fmt.Errorf("%w: I could not make out any speech", ErrEmptyQuestion)
		}
	}
	if text == "" {
		return nil, ErrEmptyQuestion
	}
	if len(text) > 2000 {
		return nil, ErrQuestionTooLong
	}

	// One question at a time, so two cannot take the same number.
	s.askMu.Lock()
	defer s.askMu.Unlock()

	s.mu.Lock()
	qid := fmt.Sprintf("q%03d", len(s.meeting.Questions)+1)
	s.mu.Unlock()

	audioFile := ""
	if mode == "voice" {
		dir, err := s.p.store.MeetingDir(s.id)
		if err != nil {
			return nil, err
		}
		qdir := filepath.Join(dir, "questions")
		if err := os.MkdirAll(qdir, 0o700); err != nil {
			return nil, err
		}
		name := qid + ".wav"
		if err := os.WriteFile(filepath.Join(qdir, name), wav, 0o600); err != nil {
			return nil, err
		}
		audioFile = "questions/" + name
	}

	s.mu.Lock()
	snapshot := cloneMeeting(s.meeting)
	s.mu.Unlock()

	hits := s.p.searchHistory(ctx, text, s.id, 4)
	answer, sources := s.answer(ctx, snapshot, text, hits)

	var answerAudio []byte
	answerMIME := ""
	// Speech is only made for spoken questions. A typed question would
	// otherwise wait several seconds for audio that is never played.
	if s.p.tts != nil && mode == "voice" {
		tctx, cancel := context.WithTimeout(ctx, 25*time.Second)
		audioOut, mime, err := s.p.tts.Speak(tctx, answer)
		cancel()
		if err != nil {
			s.p.logf("meeting %s: spoken answer unavailable: %v", s.id, err)
		} else {
			answerAudio, answerMIME = audioOut, mime
		}
	}

	q := meetings.Question{
		ID:           qid,
		AskedAt:      time.Now().UTC(),
		InputMode:    mode,
		QuestionText: text,
		Answer:       answer,
		AudioFile:    audioFile,
		Sources:      sources,
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, ErrNotLive
	}
	s.meeting.Questions = append(s.meeting.Questions, q)
	err := s.p.store.Save(s.meeting)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &AskResult{Question: q, AnswerAudio: answerAudio, AnswerMIME: answerMIME}, nil
}

const answerSystemPrompt = `You are Okyeame, the chief's linguist: you listen closely, remember what was said, and speak on the user's behalf.
You are answering a question typed during or after a meeting. Reply in short plain text. No markdown and no preamble.
Use the CURRENT MEETING transcript first. If the answer is not there, use the PAST MEETINGS notes from earlier calls and name the meeting or its date. If neither contains the answer, say briefly that you do not have it in the notes, and do not guess.
Say clearly when something was only proposed and not confirmed.`

func buildAnswerPrompt(m *meetings.Meeting, history []meetings.HistoryHit, question string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "QUESTION\n%s\n\n", question)
	fmt.Fprintf(&b, "CURRENT MEETING: %s\n", m.Title)
	if tr := formatRecentTranscript(m.Segments, 9000); tr == "" {
		b.WriteString("(no transcript yet)\n")
	} else {
		b.WriteString(tr + "\n")
	}

	if len(m.Questions) > 0 {
		b.WriteString("\nPREVIOUS QUESTIONS ASKED DURING THIS MEETING (not meeting speech)\n")
		from := 0
		if len(m.Questions) > 5 {
			from = len(m.Questions) - 5
		}
		for _, q := range m.Questions[from:] {
			fmt.Fprintf(&b, "- Q: %s\n  A: %s\n", q.QuestionText, compact(q.Answer, 300))
		}
	}

	b.WriteString("\nPAST MEETINGS (earlier calls, matched by search)\n")
	if len(history) == 0 {
		b.WriteString("(none matched)\n")
	} else {
		for i, h := range history {
			label := h.Date
			if t, err := time.Parse(time.RFC3339, h.Date); err == nil {
				label = t.UTC().Format("Mon, 2 Jan 2006")
			}
			fmt.Fprintf(&b, "%d. %s - %s\n%s\n", i+1, label, h.Title, h.Snippet)
		}
	}
	return b.String()
}

// formatRecentTranscript keeps the most recent part of the transcript, since a
// live question almost always refers to what was just said.
func formatRecentTranscript(segments []meetings.Segment, maxChars int) string {
	var lines []string
	total := 0
	for i := len(segments) - 1; i >= 0; i-- {
		seg := segments[i]
		text := strings.TrimSpace(seg.Text)
		if text == "" {
			continue
		}
		line := fmt.Sprintf("[%s] %s: %s", formatClock(seg.Start), speakerOr(seg.Speaker), text)
		if total > 0 && total+len(line)+1 > maxChars {
			break
		}
		lines = append(lines, line)
		total += len(line) + 1
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return strings.Join(lines, "\n")
}

func formatClock(seconds float64) string {
	if seconds < 0 {
		seconds = 0
	}
	total := int(seconds)
	return fmt.Sprintf("%02d:%02d", total/60, total%60)
}

func (s *Session) answer(ctx context.Context, m *meetings.Meeting, question string, hits []meetings.HistoryHit) (string, []string) {
	if s.p.chat != nil {
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		raw, err := s.p.chat.Chat(cctx, answerSystemPrompt, buildAnswerPrompt(m, hits, question), 240)
		cancel()
		if err == nil {
			if cleaned := cleanSpokenAnswer(raw); cleaned != "" {
				sources := make([]string, 0, 1+len(hits))
				if len(m.Segments) > 0 {
					sources = append(sources, "current-meeting")
				}
				for _, h := range hits {
					sources = append(sources, h.MeetingID)
				}
				return cleaned, sources
			}
			err = errors.New("the model returned an empty answer")
		}
		s.p.logf("meeting %s: answer model unavailable, using local answer: %v", s.id, err)
	}
	return localAnswer(question, m, hits)
}

func cleanSpokenAnswer(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.NewReplacer("**", "", "`", "", "\r", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, "\"")
	const maxChars = 900
	if len(s) > maxChars {
		cut := s[:maxChars]
		if idx := strings.LastIndexAny(cut, ".!?"); idx > maxChars/2 {
			cut = cut[:idx+1]
		} else if idx := strings.LastIndex(cut, " "); idx > 0 {
			cut = cut[:idx]
		}
		s = strings.TrimSpace(cut)
	}
	return s
}

func localAnswer(question string, m *meetings.Meeting, hits []meetings.HistoryHit) (string, []string) {
	qTokens := contentTokens(question)
	if len(qTokens) > 0 {
		bestIdx, bestScore := -1, 0
		for i, seg := range m.Segments {
			score := tokenOverlap(contentTokens(seg.Speaker+" "+seg.Text), qTokens)
			if score > bestScore || (score == bestScore && score > 0 && i > bestIdx) {
				bestIdx, bestScore = i, score
			}
		}
		needed := 2
		if len(qTokens) == 1 {
			needed = 1
		}
		if bestIdx >= 0 && bestScore >= needed {
			seg := m.Segments[bestIdx]
			return fmt.Sprintf("From this meeting, %s said: \"%s\"", speakerOr(seg.Speaker), quoteSnippet(seg.Text, 300)), []string{"current-meeting"}
		}
	}
	if len(hits) > 0 {
		h := hits[0]
		label := h.Title
		if t, err := time.Parse(time.RFC3339, h.Date); err == nil {
			label = t.UTC().Format("2 Jan 2006") + ", " + h.Title
		}
		return fmt.Sprintf("From an earlier meeting (%s): \"%s\"", label, quoteSnippet(h.Snippet, 280)), []string{h.MeetingID}
	}
	if len(m.Segments) == 0 {
		return "There is no transcript yet, so I cannot answer that.", nil
	}
	return "I do not have enough in the transcript to answer that yet.", nil
}

type MemoryAnswer struct {
	Answer  string                `json:"answer"`
	Sources []meetings.HistoryHit `json:"sources"`
}

const memorySystemPrompt = `You are Okyeame, the chief's linguist: you remember what was said in earlier meetings and answer briefly on the user's behalf.
You are answering a question about PAST MEETINGS. Reply in 1 to 3 short sentences of plain text, with no markdown and no preamble.
Use only the PAST MEETINGS notes provided. If they do not contain the answer, say briefly that you do not have it in the meeting history, and do not guess.
Name the meeting or its date when you answer. Say clearly when something was only proposed and not confirmed.`

func buildMemoryPrompt(history []meetings.HistoryHit, question string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "QUESTION\n%s\n\nPAST MEETINGS (matched by search)\n", question)
	if len(history) == 0 {
		b.WriteString("(none matched)\n")
		return b.String()
	}
	for i, h := range history {
		label := h.Date
		if t, err := time.Parse(time.RFC3339, h.Date); err == nil {
			label = t.UTC().Format("Mon, 2 Jan 2006")
		}
		fmt.Fprintf(&b, "%d. %s - %s\n%s\n", i+1, label, h.Title, h.Snippet)
	}
	return b.String()
}

func localMemoryAnswer(hits []meetings.HistoryHit) string {
	if len(hits) == 0 {
		return "I do not have anything about that in your meeting history yet."
	}
	h := hits[0]
	label := h.Title
	if t, err := time.Parse(time.RFC3339, h.Date); err == nil {
		label = t.UTC().Format("2 Jan 2006") + ", " + h.Title
	}
	return fmt.Sprintf("From an earlier meeting (%s): \"%s\"", label, quoteSnippet(h.Snippet, 280))
}

// AskMemory answers a question from earlier meetings without an active
// meeting. It shares the same local-first history search as live questions.
func (p *Pipeline) AskMemory(ctx context.Context, question string) (*MemoryAnswer, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return nil, ErrEmptyQuestion
	}
	if len(question) > 2000 {
		return nil, ErrQuestionTooLong
	}
	hits := p.searchHistory(ctx, question, "", 4)
	answer := ""
	if p.chat != nil {
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		raw, err := p.chat.Chat(cctx, memorySystemPrompt, buildMemoryPrompt(hits, question), 320)
		cancel()
		if err == nil {
			if cleaned := cleanSpokenAnswer(raw); cleaned != "" {
				answer = cleaned
			} else {
				err = errors.New("the model returned an empty answer")
			}
		}
		if answer == "" {
			p.logf("memory answer model fallback: %v", err)
		}
	}
	if answer == "" {
		answer = localMemoryAnswer(hits)
	}
	if hits == nil {
		hits = []meetings.HistoryHit{}
	}
	return &MemoryAnswer{Answer: answer, Sources: hits}, nil
}

func quoteSnippet(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	if idx := strings.LastIndex(cut, " "); idx > 0 {
		cut = cut[:idx]
	}
	return strings.TrimSpace(cut)
}

func contentTokens(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(f) < 3 || questionStopWords[f] {
			continue
		}
		out[f] = true
	}
	return out
}

func tokenOverlap(have, want map[string]bool) int {
	score := 0
	for w := range want {
		for h := range have {
			if h == w || (len(w) >= 4 && len(h) >= 4 && (strings.HasPrefix(h, w) || strings.HasPrefix(w, h))) {
				score++
				break
			}
		}
	}
	return score
}

var questionStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "you": true, "your": true, "yours": true, "our": true, "ours": true,
	"this": true, "that": true, "these": true, "those": true, "have": true, "has": true, "had": true,
	"are": true, "was": true, "were": true, "been": true, "being": true, "can": true, "could": true,
	"would": true, "should": true, "will": true, "shall": true, "may": true, "might": true, "must": true,
	"please": true, "about": true, "from": true, "they": true, "them": true, "their": true, "what": true,
	"when": true, "where": true, "who": true, "whom": true, "whose": true, "why": true, "how": true,
	"did": true, "does": true, "done": true, "not": true, "but": true, "all": true, "any": true, "just": true,
	"need": true, "want": true, "there": true, "then": true, "than": true, "into": true, "over": true,
	"tell": true, "say": true, "said": true, "ask": true, "asked": true, "know": true, "like": true,
	"last": true, "time": true, "meeting": true, "meetings": true, "call": true, "calls": true,
	"earlier": true, "previous": true, "remember": true, "mention": true, "mentioned": true,
	"transcript": true, "notes": true, "again": true, "also": true, "very": true, "some": true,
	"one": true, "two": true, "now": true, "get": true, "got": true, "make": true,
}
