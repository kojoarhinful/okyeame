package live

import (
	"fmt"
	"sort"
	"strings"

	"okyeame/internal/connectors"
	"okyeame/internal/meetings"
)

const sampleRate = 16000

// transcriptSegments turns one Deepgram response into timestamped, speaker
// labelled segments. startSec is the absolute meeting time of the start of the
// audio chunk. Words before dropBefore (the previous chunk's already-emitted
// overlap) are discarded.
func transcriptSegments(tr *connectors.Transcript, source string, startSec, endSec, dropBefore float64) []meetings.Segment {
	if tr == nil {
		return nil
	}
	if len(tr.Words) == 0 {
		// Deepgram occasionally omits the words array. Keep the transcript,
		// but only when there were no words to filter in the first place.
		if strings.TrimSpace(tr.Text) == "" {
			return nil
		}
		return []meetings.Segment{{
			Start:   startSec,
			End:     endSec,
			Speaker: speakerLabel(source, nil, 1),
			Source:  source,
			Text:    strings.TrimSpace(tr.Text),
		}}
	}
	var words []timedWord
	for _, w := range tr.Words {
		text := strings.TrimSpace(w.Punctuated)
		if text == "" {
			text = strings.TrimSpace(w.Word)
		}
		if text == "" {
			continue
		}
		ws := startSec + w.Start
		we := startSec + w.End
		if we <= ws {
			we = ws + 0.05
		}
		if ws+1e-9 < dropBefore {
			continue
		}
		if ws < startSec {
			ws = startSec
		}
		if we > endSec+0.25 {
			we = endSec + 0.25
		}
		words = append(words, timedWord{text: text, start: ws, end: we, speaker: w.Speaker})
	}

	if len(words) == 0 {
		// Everything was in the already-emitted overlap.
		return nil
	}

	distinct := map[int]bool{}
	for _, w := range words {
		if w.speaker != nil {
			distinct[*w.speaker] = true
		}
	}
	label := func(sid *int) string {
		return speakerLabel(source, sid, len(distinct))
	}
	return segmentsFromTimedWords(source, words, label)
}

type timedWord struct {
	text    string
	start   float64
	end     float64
	speaker *int
}

// segmentsFromTimedWords groups consecutive words into one segment per speaker
// run and labels each group with label.
func segmentsFromTimedWords(source string, words []timedWord, label func(*int) string) []meetings.Segment {
	groupKey := func(sid *int) int {
		if sid == nil {
			return -1
		}
		return *sid
	}

	var out []meetings.Segment
	var cur *meetings.Segment
	curKey := -2
	for i, w := range words {
		key := groupKey(w.speaker)
		if cur == nil || key != curKey {
			if cur != nil && strings.TrimSpace(cur.Text) != "" {
				out = append(out, *cur)
			}
			cur = &meetings.Segment{
				Start:   w.start,
				End:     w.end,
				Speaker: label(w.speaker),
				Source:  source,
			}
			curKey = key
		}
		if i > 0 && cur.Text != "" {
			// Do not put a space before punctuation.
			if needsSpace(cur.Text, w.text) {
				cur.Text += " "
			}
		}
		cur.Text += w.text
		if w.end > cur.End {
			cur.End = w.end
		}
	}
	if cur != nil && strings.TrimSpace(cur.Text) != "" {
		out = append(out, *cur)
	}
	// Guard against malformed timestamps from a provider.
	for i := range out {
		if out[i].End < out[i].Start {
			out[i].End = out[i].Start
		}
	}
	return out
}

func needsSpace(prev, next string) bool {
	if next == "" {
		return false
	}
	first := next[0]
	if strings.ContainsRune(".,!?;:%)]}", rune(first)) {
		return false
	}
	if prev == "" {
		return false
	}
	return true
}

func speakerLabel(source string, speaker *int, distinct int) string {
	switch source {
	case "mic":
		return "You"
	case "tab":
		if speaker != nil && *speaker >= 0 && *speaker < 26 {
			return "Person " + string(rune('A'+*speaker))
		}
		return "Others"
	case "room":
		// Speaker numbers from separate requests are not stable across
		// utterances, so only number speakers when they can be told apart
		// inside the same utterance.
		if speaker != nil && distinct > 1 {
			return fmt.Sprintf("Speaker %d", *speaker+1)
		}
		return "Speaker"
	default:
		return "Speaker"
	}
}

// mergeSegmentsLocked inserts segments in timestamp order and merges adjacent
// pieces from the same source and speaker when they are close together.
// mic segments that echo tab/call audio (speaker bleed without headphones)
// are dropped so the other person's words are not also labelled "You".
func mergeSegmentsLocked(existing []meetings.Segment, incoming []meetings.Segment) []meetings.Segment {
	if len(incoming) == 0 {
		return existing
	}
	all := append(append([]meetings.Segment(nil), existing...), incoming...)
	sort.SliceStable(all, func(i, j int) bool {
		if absFloat(all[i].Start-all[j].Start) < 0.35 {
			// process tab before mic so bleed can be detected as mic arrives
			ri, rj := sourceRank(all[i].Source), sourceRank(all[j].Source)
			if ri != rj {
				return ri < rj
			}
		}
		if all[i].Start == all[j].Start {
			if all[i].End == all[j].End {
				return sourceRank(all[i].Source) < sourceRank(all[j].Source)
			}
			return all[i].End < all[j].End
		}
		return all[i].Start < all[j].Start
	})

	// collect every tab segment for bleed checks (including ones later in all)
	var tabs []meetings.Segment
	for _, seg := range all {
		if seg.Source == "tab" && strings.TrimSpace(seg.Text) != "" {
			tabs = append(tabs, seg)
		}
	}

	out := make([]meetings.Segment, 0, len(all))
	for _, seg := range all {
		seg.Text = strings.TrimSpace(seg.Text)
		if seg.Text == "" {
			continue
		}
		// every merge rechecks stored mic lines, so one that arrived before
		// the call audio is removed as soon as the call audio lands.
		if seg.Source == "mic" && micEchoesAny(seg, tabs) {
			continue
		}
		if n := len(out); n > 0 {
			last := &out[n-1]
			if last.Source == seg.Source && last.Speaker == seg.Speaker && seg.Start <= last.End+0.65 && seg.Start >= last.Start-0.05 {
				if needsSpace(last.Text, seg.Text) {
					last.Text += " "
				}
				last.Text += seg.Text
				if seg.End > last.End {
					last.End = seg.End
				}
				continue
			}
		}
		out = append(out, seg)
	}
	return out
}

func sourceRank(source string) int {
	switch source {
	case "tab":
		return 0
	case "room":
		return 1
	case "mic":
		return 2
	default:
		return 3
	}
}

func absFloat(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// echoSlack is how far apart, in seconds, a sound and its echo can be timed.
const echoSlack = 1.0

// micEchoesAny reports whether a mic segment is call audio leaking into the
// mic. The mic and the call are cut into lines at different places, so the mic
// line is compared with all the call speech around it, word by word in order.
func micEchoesAny(seg meetings.Segment, tabs []meetings.Segment) bool {
	if seg.Source != "mic" {
		return false
	}
	mine := strings.Fields(normalizeTranscript(seg.Text))
	if len(mine) == 0 {
		return false
	}
	var theirs []string
	for _, other := range tabs {
		if other.Source != "tab" || seg.End < other.Start-echoSlack || seg.Start > other.End+echoSlack {
			continue
		}
		theirs = append(theirs, strings.Fields(normalizeTranscript(other.Text))...)
	}
	same := commonInOrder(mine, theirs)
	if len(mine) <= 2 {
		return same == len(mine)
	}
	// not all words need to match: an echo is often misheard or only partly
	// transcribed
	return float64(same)/float64(len(mine)) >= 0.4
}

// commonInOrder is the number of words a and b share in the same order.
func commonInOrder(a, b []string) int {
	row := make([]int, len(b)+1)
	for _, x := range a {
		diag := 0
		for j, y := range b {
			up := row[j+1]
			if x == y {
				row[j+1] = diag + 1
			} else if row[j] > up {
				row[j+1] = row[j]
			}
			diag = up
		}
	}
	return row[len(b)]
}

// isMicBleed kept for interim checks; delegates to micEchoesAny.
func isMicBleed(seg meetings.Segment, against []meetings.Segment) bool {
	var tabs []meetings.Segment
	for _, o := range against {
		if o.Source == "tab" {
			tabs = append(tabs, o)
		}
	}
	return micEchoesAny(seg, tabs)
}

func normalizeTranscript(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ' {
			b.WriteRune(r)
		} else if r == '\'' {
			continue
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// textEchoScore is high when a and b are the same utterance (possibly partial).
func textEchoScore(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 1
	}
	if strings.Contains(b, a) || strings.Contains(a, b) {
		return 0.95
	}
	// max of both directions so a longer mic echo of a short tab line still scores high
	ab := transcriptOverlap(a, b)
	ba := transcriptOverlap(b, a)
	if ba > ab {
		return ba
	}
	return ab
}

// transcriptOverlap is the fraction of words in a that also appear in b.
func transcriptOverlap(a, b string) float64 {
	wa := strings.Fields(a)
	wb := strings.Fields(b)
	if len(wa) == 0 {
		return 0
	}
	set := map[string]int{}
	for _, w := range wb {
		set[w]++
	}
	matched := 0
	for _, w := range wa {
		if set[w] > 0 {
			matched++
			set[w]--
		}
	}
	return float64(matched) / float64(len(wa))
}

func cloneSegments(in []meetings.Segment) []meetings.Segment {
	return append([]meetings.Segment(nil), in...)
}
