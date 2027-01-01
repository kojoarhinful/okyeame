package live

import (
	"context"
	"fmt"
	"strings"
	"time"

	"okyeame/internal/meetings"
)

// askFinished answers a typed follow-up question about a saved meeting.
func (p *Pipeline) askFinished(ctx context.Context, id, text string) (*AskResult, error) {
	m, err := p.store.Get(id)
	if err != nil {
		return nil, err
	}
	if m.Status != meetings.StatusComplete && m.Status != meetings.StatusFailed {
		return nil, ErrNotLive
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, ErrEmptyQuestion
	}
	if len(text) > 2000 {
		return nil, ErrQuestionTooLong
	}
	s := &Session{p: p, id: id, meeting: m}
	answer, sources := s.answer(ctx, m, text, nil)
	q := meetings.Question{AskedAt: time.Now().UTC(), InputMode: "text", QuestionText: text, Answer: answer, Sources: sources}
	if _, err := p.store.Update(id, func(mm *meetings.Meeting) error {
		q.ID = fmt.Sprintf("q%03d", len(mm.Questions)+1)
		mm.Questions = append(mm.Questions, q)
		return nil
	}); err != nil {
		return nil, err
	}
	return &AskResult{Question: q}, nil
}
