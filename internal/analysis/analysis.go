// Package analysis turns a finished transcript into structured meeting
// intelligence and a recap draft. The model is never allowed to auto-send
// email; it only produces a draft for human review.
package analysis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"okyeame/internal/meetings"
)

type Chat interface {
	Chat(ctx context.Context, system, user string, maxTokens int) (string, error)
}

type Analyzer struct {
	chat Chat
	logf func(string, ...any)
	now  func() time.Time
}

func New(chat Chat, logf func(string, ...any)) *Analyzer {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Analyzer{chat: chat, logf: logf, now: func() time.Time { return time.Now().UTC() }}
}

const systemPrompt = `You are Okyeame, a careful meeting scribe. You extract only what the transcript supports.
Return one JSON object and nothing else. Do not wrap it in markdown.

Rules:
- A decision is "confirmed" ONLY when the participants clearly agreed, approved, or settled it in the transcript.
- Use "proposed" for suggestions, ideas, options, tentative plans, or anything not clearly agreed. When unsure, use "proposed".
- Never turn a proposal into a confirmed decision.
- Ignore greetings, test phrases, and filler chatter such as "okay", "yeah", "thanks", or "can you hear me". Only record substantive meeting content.
- Action items must come from the transcript and must be a real commitment or assignment. Do not turn vague remarks like "I'll go about that" or "sure" into tasks.
- Leave owner or deadline empty when they were not stated. Never invent names or dates.
- In "owner", use a person's name only when it was spoken. Never write "Speaker 1", "Speaker 2", "Other", or "Unknown" as an owner; leave the owner empty instead. "You" is allowed when the speaker labelled "You" made the commitment.
- Unanswered questions are questions raised in the meeting that were not clearly answered, not rhetorical filler.
- Keep the summary short and factual (2 to 4 sentences).

JSON shape:
{
  "summary": "2-4 sentence factual summary",
  "decisions": [{"text": "...", "status": "confirmed|proposed", "owner": "", "evidence": "short quote"}],
  "action_items": [{"task": "...", "owner": "", "deadline": "", "evidence": "short quote"}],
  "unanswered_questions": ["..."]
}`

func (a *Analyzer) Analyze(ctx context.Context, m *meetings.Meeting) (meetings.Analysis, error) {
	if a.chat == nil || len(m.Segments) == 0 {
		fb := Fallback(m)
		fb.GeneratedBy = "local-fallback"
		fb.GeneratedAt = a.nowPtr()
		return fb, nil
	}
	user := buildAnalysisPrompt(m)
	raw, err := a.chat.Chat(ctx, systemPrompt, user, 1600)
	if err != nil {
		a.logf("analysis model failed, using local fallback: %v", err)
		fb := Fallback(m)
		fb.GeneratedBy = "local-fallback"
		fb.GeneratedAt = a.nowPtr()
		return fb, err
	}
	parsed, err := parseAnalysis(raw)
	if err != nil {
		a.logf("analysis model returned invalid JSON, using local fallback: %v", err)
		fb := Fallback(m)
		fb.GeneratedBy = "local-fallback"
		fb.GeneratedAt = a.nowPtr()
		return fb, err
	}
	normalizeAnalysis(&parsed, m)
	parsed.GeneratedBy = "openrouter"
	parsed.GeneratedAt = a.nowPtr()
	return parsed, nil
}

func (a *Analyzer) nowPtr() *time.Time {
	t := a.now()
	return &t
}

func buildAnalysisPrompt(m *meetings.Meeting) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Meeting title: %s\nDate: %s\n\n", m.Title, m.StartedAt.UTC().Format("Mon, 2 Jan 2006 15:04 UTC"))
	b.WriteString("TRANSCRIPT\n")
	b.WriteString(FormatTranscript(m.Segments, 52000))
	if len(m.Questions) > 0 {
		b.WriteString("\n\nQUESTIONS ASKED DURING THE MEETING (this is not meeting speech)\n")
		for _, q := range m.Questions {
			fmt.Fprintf(&b, "- Q: %s\n  A: %s\n", q.QuestionText, q.Answer)
		}
	}
	return b.String()
}

func parseAnalysis(raw string) (meetings.Analysis, error) {
	clean := strings.TrimSpace(raw)
	if strings.HasPrefix(clean, "```") {
		lines := strings.Split(clean, "\n")
		if len(lines) >= 3 {
			clean = strings.Join(lines[1:len(lines)-1], "\n")
		}
	}
	start := strings.Index(clean, "{")
	end := strings.LastIndex(clean, "}")
	if start < 0 || end <= start {
		return meetings.Analysis{}, errors.New("no JSON object found")
	}
	clean = clean[start : end+1]
	var doc struct {
		Summary             string                `json:"summary"`
		Decisions           []meetings.Decision   `json:"decisions"`
		ActionItems         []meetings.ActionItem `json:"action_items"`
		UnansweredQuestions []string              `json:"unanswered_questions"`
	}
	if err := json.Unmarshal([]byte(clean), &doc); err != nil {
		return meetings.Analysis{}, err
	}
	return meetings.Analysis{
		Summary:     doc.Summary,
		Decisions:   doc.Decisions,
		ActionItems: doc.ActionItems,
		Unanswered:  doc.UnansweredQuestions,
	}, nil
}

func normalizeAnalysis(a *meetings.Analysis, m *meetings.Meeting) {
	a.Summary = strings.TrimSpace(a.Summary)
	if a.Summary == "" {
		a.Summary = fallbackSummary(m.Segments)
	}
	if a.Decisions == nil {
		a.Decisions = []meetings.Decision{}
	}
	if a.ActionItems == nil {
		a.ActionItems = []meetings.ActionItem{}
	}
	if a.Unanswered == nil {
		a.Unanswered = []string{}
	}
	decisions := make([]meetings.Decision, 0, len(a.Decisions))
	for _, d := range a.Decisions {
		d.Text = strings.TrimSpace(d.Text)
		if d.Text == "" {
			continue
		}
		d.Owner = cleanOwner(d.Owner)
		d.Evidence = strings.TrimSpace(d.Evidence)
		d.Status = normalizeDecisionStatus(d.Status, d.Text, d.Evidence)
		decisions = append(decisions, d)
		if len(decisions) >= 30 {
			break
		}
	}
	a.Decisions = decisions

	actions := make([]meetings.ActionItem, 0, len(a.ActionItems))
	for _, it := range a.ActionItems {
		it.Task = strings.TrimSpace(it.Task)
		if it.Task == "" {
			continue
		}
		it.Owner = cleanOwner(it.Owner)
		it.Deadline = strings.TrimSpace(it.Deadline)
		it.Evidence = strings.TrimSpace(it.Evidence)
		actions = append(actions, it)
		if len(actions) >= 30 {
			break
		}
	}
	a.ActionItems = actions

	unanswered := make([]string, 0, len(a.Unanswered))
	seen := map[string]bool{}
	for _, q := range a.Unanswered {
		q = strings.TrimSpace(q)
		if q == "" || seen[strings.ToLower(q)] {
			continue
		}
		seen[strings.ToLower(q)] = true
		unanswered = append(unanswered, q)
		if len(unanswered) >= 15 {
			break
		}
	}
	a.Unanswered = unanswered
}

var genericOwnerRe = regexp.MustCompile(`(?i)^(speaker|other|unknown|unassigned|participant)(\s*\d+)?$`)

// cleanOwner drops generic diarization labels that are not useful as owners.
// Names and "You" are kept.
func cleanOwner(owner string) string {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return ""
	}
	if genericOwnerRe.MatchString(owner) {
		return ""
	}
	return owner
}

func normalizeDecisionStatus(status, text, evidence string) string {
	s := strings.ToLower(strings.TrimSpace(status))
	switch s {
	case "confirmed", "agreed", "decided", "approved":
		s = "confirmed"
	case "proposed", "proposal", "tentative", "suggested", "open", "pending":
		s = "proposed"
	default:
		// Unknown or empty is safer as a proposal.
		return "proposed"
	}
	if s == "proposed" {
		return "proposed"
	}
	blob := strings.ToLower(text + " " + evidence)
	if hasAny(blob, proposalWords) && !hasStrongConfirmation(blob) {
		return "proposed"
	}
	return "confirmed"
}

var proposalWords = []string{
	"maybe", "might", "could ", "propose", "proposal", "suggest", "consider",
	"what if", "if we ", "possibly", "not sure", "tentative", "we can think",
	"perhaps", "option ", "an idea", "would be nice", "we should look",
}

func hasAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

func hasStrongConfirmation(s string) bool {
	return hasAny(s, []string{"agreed", "decided", "confirmed", "approved", "signed off", "final decision"})
}

// Fallback produces a deterministic, conservative analysis when no model is
// configured or the model call fails. It never marks a tentative sentence as
// confirmed.
func Fallback(m *meetings.Meeting) meetings.Analysis {
	segments := append([]meetings.Segment(nil), m.Segments...)
	sort.SliceStable(segments, func(i, j int) bool { return segments[i].Start < segments[j].Start })
	a := meetings.Analysis{
		Summary:     fallbackSummary(segments),
		Decisions:   []meetings.Decision{},
		ActionItems: []meetings.ActionItem{},
		Unanswered:  []string{},
		GeneratedBy: "local-fallback",
	}
	seenDec := map[string]bool{}
	seenAction := map[string]bool{}
	seenQ := map[string]bool{}
	for _, seg := range segments {
		for _, sentence := range splitSentences(seg.Text) {
			low := strings.ToLower(sentence)
			if strings.Contains(low, "?") && looksLikeQuestion(low) && !seenQ[low] {
				seenQ[low] = true
				if len(a.Unanswered) < 8 {
					a.Unanswered = append(a.Unanswered, sentence)
				}
				continue
			}
			if isProposal(low) || isConfirmedDecision(low) {
				status := "proposed"
				if !isProposal(low) && isConfirmedDecision(low) {
					status = "confirmed"
				}
				if !seenDec[low] {
					seenDec[low] = true
					d := meetings.Decision{
						Text:      sentence,
						Status:    status,
						Timestamp: seg.Start,
						Evidence:  sentence,
					}
					if strings.HasPrefix(low, "i will") || strings.HasPrefix(low, "i'll") {
						d.Owner = cleanOwner(seg.Speaker)
					}
					if len(a.Decisions) < 12 {
						a.Decisions = append(a.Decisions, d)
					}
				}
			}
			if isActionSentence(low) && !seenAction[low] {
				seenAction[low] = true
				item := meetings.ActionItem{
					Task:      sentence,
					Deadline:  findDeadline(sentence),
					Evidence:  sentence,
					Timestamp: seg.Start,
				}
				if strings.HasPrefix(low, "i will") || strings.HasPrefix(low, "i'll") || strings.HasPrefix(low, "i am going to") {
					item.Owner = cleanOwner(seg.Speaker)
				}
				if len(a.ActionItems) < 15 {
					a.ActionItems = append(a.ActionItems, item)
				}
			}
		}
	}
	return a
}

func fallbackSummary(segments []meetings.Segment) string {
	var parts []string
	for _, seg := range segments {
		t := strings.TrimSpace(seg.Text)
		if t == "" {
			continue
		}
		parts = append(parts, seg.Speaker+": "+t)
		if len(parts) >= 3 || len(strings.Join(parts, " ")) > 320 {
			break
		}
	}
	if len(parts) == 0 {
		return "No speech was captured."
	}
	summary := strings.Join(parts, " ")
	return compact(summary, 420)
}

func splitSentences(text string) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	re := regexp.MustCompile(`([.!?]+)\s+`)
	parts := re.Split(text, -1)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func looksLikeQuestion(low string) bool {
	return strings.HasSuffix(strings.TrimSpace(low), "?") || strings.HasPrefix(low, "what ") || strings.HasPrefix(low, "when ") ||
		strings.HasPrefix(low, "where ") || strings.HasPrefix(low, "who ") || strings.HasPrefix(low, "why ") ||
		strings.HasPrefix(low, "how ") || strings.HasPrefix(low, "should ") || strings.HasPrefix(low, "can we ")
}

func isProposal(low string) bool {
	return hasAny(low, []string{"maybe", "might", "could ", "propose", "suggest", "consider", "what if", "if we ", "possibly", "tentative", "perhaps", "an idea", "would be nice", "we should think"})
}

func isConfirmedDecision(low string) bool {
	return hasAny(low, []string{"we agreed", "we decided", "agreed on", "decided to", "let's go with", "let's do", "we're going with", "we will use", "approved", "confirmed", "final decision", "signed off", "is locked in", "let's lock"})
}

func isActionSentence(low string) bool {
	return hasAny(low, []string{"i will ", "i'll ", "i am going to ", "we need to ", "we have to ", "you need to ", "you will ", "follow up", "action item", "send ", "share ", "prepare ", "schedule ", "book ", "draft ", "deliver ", "update ", "fix ", "review "})
}

var deadlinePatterns = []*regexp.Regexp{
	regexp.MustCompile(`\bby\s+([A-Za-z0-9][A-Za-z0-9 ,/-]{1,32}?)(?:[.,;!?]|$)`),
	regexp.MustCompile(`\b(today|tonight|tomorrow|next week|next month|end of day|end of the week|eod|eow)\b`),
	regexp.MustCompile(`\b(monday|tuesday|wednesday|thursday|friday|saturday|sunday)\b`),
}

func findDeadline(sentence string) string {
	for _, re := range deadlinePatterns {
		if m := re.FindStringSubmatch(sentence); len(m) > 1 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

// ComposeRecap builds the email draft from the validated analysis. Keeping the
// template in code guarantees that proposed and confirmed decisions are always
// presented as separate sections regardless of model phrasing.
func ComposeRecap(m *meetings.Meeting) (subject, body string) {
	title := strings.TrimSpace(m.Title)
	if title == "" {
		title = "Meeting"
	}
	subject = "Meeting recap: " + title
	date := m.StartedAt.UTC().Format("Mon, 2 Jan 2006")
	var b strings.Builder
	fmt.Fprintf(&b, "Hi,\n\nHere is the recap from \"%s\" on %s.\n\n", title, date)
	if strings.TrimSpace(m.Analysis.Summary) != "" {
		b.WriteString("Summary\n")
		b.WriteString(strings.TrimSpace(m.Analysis.Summary))
		b.WriteString("\n\n")
	}

	var confirmed, proposed []meetings.Decision
	for _, d := range m.Analysis.Decisions {
		if d.Status == "confirmed" {
			confirmed = append(confirmed, d)
		} else {
			proposed = append(proposed, d)
		}
	}
	b.WriteString("Confirmed decisions\n")
	if len(confirmed) == 0 {
		b.WriteString("- None captured.\n")
	} else {
		for _, d := range confirmed {
			line := "- " + d.Text
			if d.Owner != "" {
				line += " (Owner: " + d.Owner + ")"
			}
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("\nProposed, not yet confirmed\n")
	if len(proposed) == 0 {
		b.WriteString("- None captured.\n")
	} else {
		for _, d := range proposed {
			b.WriteString("- " + d.Text + " [PROPOSED]\n")
		}
	}
	b.WriteString("\nAction items\n")
	if len(m.Analysis.ActionItems) == 0 {
		b.WriteString("- None captured.\n")
	} else {
		for _, it := range m.Analysis.ActionItems {
			line := "- " + it.Task
			if it.Owner != "" {
				line += " (Owner: " + it.Owner + ")"
			}
			if it.Deadline != "" {
				line += " (Due: " + it.Deadline + ")"
			}
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("\nOpen questions\n")
	if len(m.Analysis.Unanswered) == 0 {
		b.WriteString("- None captured.\n")
	} else {
		for _, q := range m.Analysis.Unanswered {
			b.WriteString("- " + q + "\n")
		}
	}
	b.WriteString("\nFull transcript and recording are saved in Okyeame.\n")
	return subject, b.String()
}

// FormatTranscript renders timestamped, speaker-labelled lines for prompts and
// notes. If maxChars is positive, the middle is trimmed to keep both ends.
func FormatTranscript(segments []meetings.Segment, maxChars int) string {
	segs := append([]meetings.Segment(nil), segments...)
	sort.SliceStable(segs, func(i, j int) bool {
		if segs[i].Start == segs[j].Start {
			return segs[i].End < segs[j].End
		}
		return segs[i].Start < segs[j].Start
	})
	var b strings.Builder
	for _, s := range segs {
		if strings.TrimSpace(s.Text) == "" {
			continue
		}
		fmt.Fprintf(&b, "[%s] %s: %s\n", FormatTime(s.Start), speakerOrUnknown(s.Speaker), strings.TrimSpace(s.Text))
	}
	out := strings.TrimSpace(b.String())
	if maxChars > 0 && len(out) > maxChars {
		half := maxChars / 2
		out = out[:half] + "\n...[middle of transcript trimmed]...\n" + out[len(out)-half:]
	}
	return out
}

func speakerOrUnknown(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Speaker"
	}
	return s
}

func FormatTime(seconds float64) string {
	if seconds < 0 {
		seconds = 0
	}
	total := int(seconds)
	return fmt.Sprintf("%02d:%02d", total/60, total%60)
}

// BuildNotes renders the complete meeting record as Markdown for local notes
// and for the Box archive.
func BuildNotes(m *meetings.Meeting) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", strings.TrimSpace(m.Title))
	fmt.Fprintf(&b, "- Date: %s\n- Status: %s\n- Meeting ID: `%s`\n\n", m.StartedAt.UTC().Format(time.RFC3339), m.Status, m.ID)
	b.WriteString("## Summary\n\n")
	if strings.TrimSpace(m.Analysis.Summary) != "" {
		b.WriteString(strings.TrimSpace(m.Analysis.Summary) + "\n\n")
	} else {
		b.WriteString("_No summary yet._\n\n")
	}
	b.WriteString("## Decisions\n\n")
	for _, d := range m.Analysis.Decisions {
		label := "PROPOSED"
		if d.Status == "confirmed" {
			label = "CONFIRMED"
		}
		fmt.Fprintf(&b, "- **%s** %s", label, d.Text)
		if d.Owner != "" {
			fmt.Fprintf(&b, " (Owner: %s)", d.Owner)
		}
		b.WriteString("\n")
	}
	if len(m.Analysis.Decisions) == 0 {
		b.WriteString("_None captured._\n")
	}
	b.WriteString("\n## Action items\n\n")
	for _, it := range m.Analysis.ActionItems {
		fmt.Fprintf(&b, "- [ ] %s", it.Task)
		if it.Owner != "" {
			fmt.Fprintf(&b, " (Owner: %s)", it.Owner)
		}
		if it.Deadline != "" {
			fmt.Fprintf(&b, " (Due: %s)", it.Deadline)
		}
		b.WriteString("\n")
	}
	if len(m.Analysis.ActionItems) == 0 {
		b.WriteString("_None captured._\n")
	}
	b.WriteString("\n## Open questions\n\n")
	for _, q := range m.Analysis.Unanswered {
		fmt.Fprintf(&b, "- %s\n", q)
	}
	if len(m.Analysis.Unanswered) == 0 {
		b.WriteString("_None captured._\n")
	}
	b.WriteString("\n## Transcript\n\n")
	b.WriteString(FormatTranscript(m.Segments, 0))
	b.WriteString("\n\n## Questions asked during the meeting\n\n")
	if len(m.Questions) == 0 {
		b.WriteString("_None._\n")
	} else {
		for _, q := range m.Questions {
			fmt.Fprintf(&b, "- Q (%s): %s\n  - A: %s\n", q.InputMode, q.QuestionText, q.Answer)
		}
	}
	b.WriteString("\n## Recordings\n\n")
	if len(m.Recordings) == 0 {
		b.WriteString("_No audio files saved._\n")
	} else {
		keys := make([]string, 0, len(m.Recordings))
		for k := range m.Recordings {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "- `%s`: `%s`\n", k, m.Recordings[k])
		}
	}
	return b.String()
}

func compact(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = strings.TrimSpace(s[:max]) + "..."
	}
	return s
}
