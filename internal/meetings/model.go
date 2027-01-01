// Package meetings holds the persistent meeting model and local store.
// Meeting history is always kept on disk in the Sprite data directory; the
// optional Pinecone index adds semantic retrieval on top of that.
package meetings

import (
	"time"

	"okyeame/internal/connectors"
)

type Status string

const (
	StatusRecording  Status = "recording"
	StatusProcessing Status = "processing"
	StatusComplete   Status = "complete"
	StatusFailed     Status = "failed"
)

type Segment struct {
	Start   float64 `json:"start"` // seconds from the start of the meeting
	End     float64 `json:"end"`
	Speaker string  `json:"speaker"`
	Source  string  `json:"source"` // tab | mic | room
	Text    string  `json:"text"`
}

// Interim is the in-progress transcript for one live audio source. It is only
// returned while a meeting is recording and is never stored on disk.
type Interim struct {
	Source  string  `json:"source"`
	Speaker string  `json:"speaker"`
	Start   float64 `json:"start"`
	Text    string  `json:"text"`
}

type Question struct {
	ID           string    `json:"id"`
	AskedAt      time.Time `json:"asked_at"`
	InputMode    string    `json:"input_mode"` // voice | text
	QuestionText string    `json:"question_text"`
	Answer       string    `json:"answer"`
	AudioFile    string    `json:"audio_file,omitempty"` // separate from meeting recordings
	Sources      []string  `json:"sources,omitempty"`
}

type Decision struct {
	Text      string  `json:"text"`
	Status    string  `json:"status"` // confirmed | proposed
	Owner     string  `json:"owner,omitempty"`
	Timestamp float64 `json:"timestamp,omitempty"`
	Evidence  string  `json:"evidence,omitempty"`
}

type ActionItem struct {
	Task      string  `json:"task"`
	Owner     string  `json:"owner,omitempty"`
	Deadline  string  `json:"deadline,omitempty"`
	Evidence  string  `json:"evidence,omitempty"`
	Timestamp float64 `json:"timestamp,omitempty"`
}

type Analysis struct {
	Summary     string       `json:"summary,omitempty"`
	Decisions   []Decision   `json:"decisions"`
	ActionItems []ActionItem `json:"action_items"`
	Unanswered  []string     `json:"unanswered_questions"`
	GeneratedBy string       `json:"generated_by,omitempty"`
	GeneratedAt *time.Time   `json:"generated_at,omitempty"`
}

type Recap struct {
	Subject        string     `json:"subject"`
	Body           string     `json:"body"`
	DraftUpdatedAt *time.Time `json:"draft_updated_at,omitempty"`
	Edited         bool       `json:"edited,omitempty"`
	SentAt         *time.Time `json:"sent_at,omitempty"`
	SentTo         string     `json:"sent_to,omitempty"`
	Delivery       string     `json:"delivery,omitempty"` // agentmail | outbox
	MessageID      string     `json:"message_id,omitempty"`
	SendCount      int        `json:"send_count,omitempty"`
}

type Meeting struct {
	ID             string                 `json:"id"`
	Title          string                 `json:"title"`
	Status         Status                 `json:"status"`
	StartedAt      time.Time              `json:"started_at"`
	EndedAt        *time.Time             `json:"ended_at,omitempty"`
	UpdatedAt      time.Time              `json:"updated_at"`
	Segments       []Segment              `json:"segments"`
	Questions      []Question             `json:"questions"`
	Analysis       Analysis               `json:"analysis"`
	Recap          Recap                  `json:"recap"`
	Recordings     map[string]string      `json:"recordings,omitempty"` // source -> wav filename in meeting folder
	NotesFile      string                 `json:"notes_file,omitempty"`
	Archive        []connectors.FiledFile `json:"archive,omitempty"`
	HistoryIndexed bool                   `json:"history_indexed,omitempty"`
	Warnings       []string               `json:"warnings,omitempty"`
	Interim        map[string]Interim     `json:"interim,omitempty"` // live snapshot only
}

type Summary struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Status        Status     `json:"status"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
	DurationSec   float64    `json:"duration_sec"`
	SegmentCount  int        `json:"segment_count"`
	DecisionCount int        `json:"decision_count"`
	ActionCount   int        `json:"action_count"`
	OpenQuestions int        `json:"open_questions"`
	RecapSent     bool       `json:"recap_sent"`
	RecapSubject  string     `json:"recap_subject,omitempty"`
	Preview       string     `json:"preview,omitempty"`
}

type HistoryHit struct {
	MeetingID string  `json:"meeting_id"`
	Title     string  `json:"title"`
	StartedAt float64 `json:"-"` // unix seconds, for internal sorting
	Date      string  `json:"date"`
	Snippet   string  `json:"snippet"`
	Score     float64 `json:"score"`
	Source    string  `json:"source"` // local | pinecone
}
