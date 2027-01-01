package meetings

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

var ErrNotFound = errors.New("meeting not found")

type Store struct {
	dir string
	mu  sync.Mutex
}

func NewStore(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "data"
	}
	dir := filepath.Join(dataDir, "meetings")
	// Transcripts and recordings are private to the user who runs Okyeame.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// Also tighten folders made by earlier versions.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

func (s *Store) Dir() string { return s.dir }

func validID(id string) bool {
	if id == "" || len(id) > 80 {
		return false
	}
	for _, r := range id {
		if !(r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func (s *Store) MeetingDir(id string) (string, error) {
	if !validID(id) {
		return "", fmt.Errorf("invalid meeting id")
	}
	return filepath.Join(s.dir, id), nil
}

func (s *Store) jsonPath(id string) (string, error) {
	if !validID(id) {
		return "", fmt.Errorf("invalid meeting id")
	}
	return filepath.Join(s.dir, id+".json"), nil
}

func (s *Store) NewID(now time.Time) string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return now.Format("20060102-150405") + "-0000"
	}
	return now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b[:])
}

// Delete removes a meeting's record and its folder of files.
func (s *Store) Delete(id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
		return err
	}
	// The marker keeps a search index from bringing the meeting back.
	if err := os.WriteFile(filepath.Join(s.dir, id+".deleted"), nil, 0o600); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(s.dir, id+".json"))
	if os.IsNotExist(err) {
		return ErrNotFound
	}
	return err
}

// Deleted reports whether the meeting was removed by the user.
func (s *Store) Deleted(id string) bool {
	if !validID(id) {
		return false
	}
	_, err := os.Stat(filepath.Join(s.dir, id+".deleted"))
	return err == nil
}

func (s *Store) Create(m *Meeting) error {
	if m == nil {
		return errors.New("meeting is nil")
	}
	if !validID(m.ID) {
		return fmt.Errorf("invalid meeting id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(filepath.Join(s.dir, m.ID+".json")); err == nil {
		return fmt.Errorf("meeting %s already exists", m.ID)
	}
	return s.saveLocked(m)
}

func (s *Store) Save(m *Meeting) error {
	if m == nil {
		return errors.New("meeting is nil")
	}
	if !validID(m.ID) {
		return fmt.Errorf("invalid meeting id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(m)
}

func (s *Store) saveLocked(m *Meeting) error {
	m.UpdatedAt = time.Now().UTC()
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir, m.ID+".json")
	tmp, err := os.CreateTemp(s.dir, m.ID+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (s *Store) Get(id string) (*Meeting, error) {
	path, err := s.jsonPath(id)
	if err != nil {
		return nil, ErrNotFound
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var m Meeting
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	normalizeMeeting(&m)
	return &m, nil
}

func normalizeMeeting(m *Meeting) {
	if m.Segments == nil {
		m.Segments = []Segment{}
	}
	if m.Questions == nil {
		m.Questions = []Question{}
	}
	if m.Analysis.Decisions == nil {
		m.Analysis.Decisions = []Decision{}
	}
	if m.Analysis.ActionItems == nil {
		m.Analysis.ActionItems = []ActionItem{}
	}
	if m.Analysis.Unanswered == nil {
		m.Analysis.Unanswered = []string{}
	}
	if m.Recordings == nil {
		m.Recordings = map[string]string{}
	}
	if m.Warnings == nil {
		m.Warnings = []string{}
	}
}

// Update reads, mutates, and saves one meeting while holding the store lock,
// so recap edits and the send claim cannot race each other.
func (s *Store) Update(id string, fn func(*Meeting) error) (*Meeting, error) {
	if !validID(id) {
		return nil, ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.dir, id+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var m Meeting
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	normalizeMeeting(&m)
	m.ID = id
	if err := fn(&m); err != nil {
		return nil, err
	}
	if err := s.saveLocked(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// MarkInterrupted closes meetings that were still recording or processing when
// the process last stopped. It runs once at startup, before new sessions exist.
func (s *Store) MarkInterrupted() (int, error) {
	list, err := s.List()
	if err != nil {
		return 0, err
	}
	count := 0
	for _, sum := range list {
		if sum.Status != StatusRecording && sum.Status != StatusProcessing {
			continue
		}
		_, err := s.Update(sum.ID, func(m *Meeting) error {
			if m.Status != StatusRecording && m.Status != StatusProcessing {
				return nil
			}
			now := time.Now().UTC()
			m.Status = StatusFailed
			if m.EndedAt == nil {
				m.EndedAt = &now
			}
			m.Warnings = append(m.Warnings, "Okyeame restarted before this meeting finished, so the record may be incomplete.")
			count++
			return nil
		})
		if err != nil {
			return count, err
		}
	}
	return count, nil
}

func (s *Store) List() ([]Summary, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	out := make([]Summary, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		m, err := s.Get(id)
		if err != nil {
			continue
		}
		out = append(out, summarize(m))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}

func summarize(m *Meeting) Summary {
	duration := 0.0
	if m.EndedAt != nil {
		duration = m.EndedAt.Sub(m.StartedAt).Seconds()
	}
	if len(m.Segments) > 0 {
		last := m.Segments[0].End
		for _, s := range m.Segments {
			if s.End > last {
				last = s.End
			}
		}
		if last > duration {
			duration = last
		}
	}
	preview := strings.TrimSpace(m.Analysis.Summary)
	if preview == "" && len(m.Segments) > 0 {
		preview = m.Segments[0].Text
	}
	preview = compact(preview, 160)
	return Summary{
		ID:            m.ID,
		Title:         m.Title,
		Status:        m.Status,
		StartedAt:     m.StartedAt,
		EndedAt:       m.EndedAt,
		DurationSec:   duration,
		SegmentCount:  len(m.Segments),
		DecisionCount: len(m.Analysis.Decisions),
		ActionCount:   len(m.Analysis.ActionItems),
		OpenQuestions: len(m.Analysis.Unanswered),
		RecapSent:     m.Recap.SentAt != nil,
		RecapSubject:  m.Recap.Subject,
		Preview:       preview,
	}
}

func compact(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = strings.TrimSpace(strings.ToValidUTF8(s[:max], "")) + "..."
	}
	return s
}

// Search finds historical meetings whose title, summary, transcript, analysis,
// or recap share keywords with query. It is the offline history retriever.
func (s *Store) Search(query, excludeID string, limit int) []HistoryHit {
	qTokens := tokenSet(query)
	if len(qTokens) == 0 {
		return nil
	}
	if limit <= 0 {
		limit = 5
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var hits []HistoryHit
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if id == excludeID {
			continue
		}
		m, err := s.Get(id)
		if err != nil {
			continue
		}
		score := 0.0
		matched := map[string]bool{}
		scoreText := func(text string, weight float64) {
			toks := tokenSet(text)
			for t := range qTokens {
				if toks[t] {
					matched[t] = true
					score += weight
				}
			}
		}
		scoreText(m.Title, 3.0)
		scoreText(m.Analysis.Summary, 2.0)
		for _, d := range m.Analysis.Decisions {
			scoreText(d.Text, 1.5)
		}
		for _, a := range m.Analysis.ActionItems {
			scoreText(a.Task, 1.5)
		}
		for _, q := range m.Analysis.Unanswered {
			scoreText(q, 1.0)
		}
		for _, seg := range m.Segments {
			scoreText(seg.Text, 1.0)
		}
		scoreText(m.Recap.Body, 0.5)
		if len(matched) == 0 {
			continue
		}
		// Require more than an incidental shared word unless it matched a
		// high-signal field such as the title.
		if len(matched) == 1 && score < 2.0 {
			continue
		}
		snippet := bestHistorySnippet(m, qTokens)
		hits = append(hits, HistoryHit{
			MeetingID: m.ID,
			Title:     m.Title,
			StartedAt: float64(m.StartedAt.Unix()),
			Date:      m.StartedAt.UTC().Format(time.RFC3339),
			Snippet:   snippet,
			Score:     score,
			Source:    "local",
		})
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func bestHistorySnippet(m *Meeting, qTokens map[string]bool) string {
	best := ""
	bestScore := -1
	consider := func(text string) {
		text = strings.TrimSpace(text)
		if text == "" {
			return
		}
		toks := tokenSet(text)
		score := 0
		for t := range qTokens {
			if toks[t] {
				score++
			}
		}
		if score > bestScore {
			bestScore = score
			best = text
		}
	}
	for _, seg := range m.Segments {
		consider(seg.Speaker + ": " + seg.Text)
	}
	consider(m.Analysis.Summary)
	for _, d := range m.Analysis.Decisions {
		consider(d.Text)
	}
	for _, a := range m.Analysis.ActionItems {
		consider(a.Task)
	}
	if best == "" {
		best = m.Title
	}
	return compact(best, 280)
}

func tokenSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len(f) < 3 || searchStopWords[f] {
			continue
		}
		out[stem(f)] = true
	}
	return out
}

func stem(s string) string {
	if len(s) > 4 && strings.HasSuffix(s, "ies") {
		return s[:len(s)-3] + "y"
	}
	if len(s) > 3 && strings.HasSuffix(s, "s") && !strings.HasSuffix(s, "ss") {
		return s[:len(s)-1]
	}
	return s
}

var searchStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "you": true, "your": true, "our": true, "with": true,
	"this": true, "that": true, "have": true, "has": true, "are": true, "was": true, "were": true,
	"can": true, "could": true, "would": true, "should": true, "please": true, "about": true,
	"from": true, "they": true, "them": true, "their": true, "what": true, "when": true, "where": true,
	"how": true, "who": true, "why": true, "not": true, "but": true, "all": true, "any": true,
	"will": true, "just": true, "need": true, "want": true, "did": true, "does": true, "done": true,
	"last": true, "time": true, "there": true, "then": true, "than": true, "into": true, "over": true,
}
