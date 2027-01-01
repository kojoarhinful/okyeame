package live

import (
	"strings"
	"testing"

	"okyeame/internal/connectors"
	"okyeame/internal/meetings"
)

func intPtr(v int) *int { return &v }

func TestTranscriptSegmentsKeepsSpeakersAndDropsOverlap(t *testing.T) {
	tr := &connectors.Transcript{
		Words: []connectors.Word{
			// These fall in the previous chunk's already emitted overlap.
			{Word: "maybe", Punctuated: "Maybe", Start: 0.1, End: 0.3, Speaker: intPtr(0)},
			// The window starts 0.8s into the meeting; dropBefore is 0.75s.
			{Word: "maybe", Punctuated: "Maybe", Start: 0.8, End: 1.0, Speaker: intPtr(0)},
			{Word: "we", Punctuated: "we", Start: 1.0, End: 1.1, Speaker: intPtr(0)},
			{Word: "could", Punctuated: "could", Start: 1.1, End: 1.3, Speaker: intPtr(0)},
			{Word: "launch", Punctuated: "launch.", Start: 1.3, End: 1.5, Speaker: intPtr(0)},
			// A second remote speaker starts talking.
			{Word: "agreed", Punctuated: "Agreed", Start: 1.9, End: 2.2, Speaker: intPtr(1)},
		},
	}
	segs := transcriptSegments(tr, "tab", 10, 12.4, 10.75)
	if len(segs) != 2 {
		t.Fatalf("segments = %+v", segs)
	}
	if segs[0].Source != "tab" || segs[0].Speaker != "Person A" || segs[0].Text != "Maybe we could launch." {
		t.Fatalf("first segment = %+v", segs[0])
	}
	if segs[0].Start != 10.8 || segs[0].End != 11.5 {
		t.Fatalf("timestamps = %+v", segs[0])
	}
	if segs[1].Speaker != "Person B" || segs[1].Text != "Agreed" {
		t.Fatalf("second segment = %+v", segs[1])
	}
}

func TestTranscriptSegmentsLabelsMicAsYou(t *testing.T) {
	tr := &connectors.Transcript{
		Words: []connectors.Word{{Word: "hello", Punctuated: "Hello.", Start: 0.1, End: 0.4, Speaker: intPtr(2)}},
	}
	segs := transcriptSegments(tr, "mic", 0, 2.4, 0)
	if len(segs) != 1 || segs[0].Speaker != "You" || segs[0].Source != "mic" {
		t.Fatalf("segments = %+v", segs)
	}
}

func TestTranscriptSegmentsAllOverlapEmitsNothing(t *testing.T) {
	tr := &connectors.Transcript{
		Text:  "old words",
		Words: []connectors.Word{{Word: "old", Punctuated: "old", Start: 0.1, End: 0.4}},
	}
	// The only word started before dropBefore, so the whole chunk is overlap.
	if segs := transcriptSegments(tr, "tab", 1, 2.4, 1.15); len(segs) != 0 {
		t.Fatalf("overlap-only chunk emitted segments: %+v", segs)
	}
	// With no words at all, the plain transcript text is still kept.
	segs := transcriptSegments(&connectors.Transcript{Text: "hello there"}, "tab", 1, 2.4, 0)
	if len(segs) != 1 || segs[0].Text != "hello there" || segs[0].Start != 1 || segs[0].End != 2.4 {
		t.Fatalf("text-only transcript = %+v", segs)
	}
}

func TestMergeSegmentsOrdersAndMerges(t *testing.T) {
	existing := []meetings.Segment{
		{Start: 0.3, End: 1.5, Speaker: "You", Source: "mic", Text: "Hello"},
	}
	incoming := []meetings.Segment{
		{Start: 1.2, End: 2.0, Speaker: "You", Source: "mic", Text: "there."},
		{Start: 0.2, End: 0.8, Speaker: "Other", Source: "tab", Text: "Hi"},
	}
	merged := mergeSegmentsLocked(existing, incoming)
	if len(merged) != 2 {
		t.Fatalf("merged = %+v", merged)
	}
	if merged[0].Source != "tab" || merged[0].Text != "Hi" {
		t.Fatalf("first = %+v", merged[0])
	}
	if merged[1].Text != "Hello there." || merged[1].End != 2.0 {
		t.Fatalf("second = %+v", merged[1])
	}
}

func TestPlausiblePreviewFiltersFiller(t *testing.T) {
	for _, bad := range []string{"", " ", "a", "Thank you.", "thanks for watching", "okay", "You"} {
		if isPlausiblePreview(bad) {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
	for _, good := range []string{"we should ship Friday", "the budget is forty thousand", "hello everyone"} {
		if !isPlausiblePreview(good) {
			t.Fatalf("expected %q to be accepted", good)
		}
	}
}

func TestMergeDropsMicBleedFromTab(t *testing.T) {
	tab := []meetings.Segment{{
		Start: 1, End: 4, Speaker: "Person A", Source: "tab",
		Text: "Glad to hear it. There's something liberating about a morning where the only real deadline is the countdown to midnight.",
	}}
	micEcho := []meetings.Segment{{
		Start: 1.2, End: 4.1, Speaker: "You", Source: "mic",
		Text: "only real deadline is the countdown to midnight. Yeah.",
	}}
	micReal := []meetings.Segment{{
		Start: 5, End: 7, Speaker: "You", Source: "mic",
		Text: "Not really. I'm working on my application.",
	}}
	got := mergeSegmentsLocked(tab, append(micEcho, micReal...))
	if len(got) != 2 {
		t.Fatalf("want 2 segments (tab + real mic), got %d: %+v", len(got), got)
	}
	if got[0].Source != "tab" || got[1].Source != "mic" {
		t.Fatalf("unexpected segments: %+v", got)
	}
	if strings.Contains(strings.ToLower(got[1].Text), "countdown to midnight") {
		t.Fatalf("bleed text should have been dropped: %q", got[1].Text)
	}
}

func TestTranscriptOverlap(t *testing.T) {
	a := normalizeTranscript("only real deadline is the countdown to midnight")
	b := normalizeTranscript("Glad to hear it. There's something liberating about a morning where the only real deadline is the countdown to midnight.")
	if textEchoScore(a, b) < 0.8 {
		t.Fatalf("echo score too low: %v", textEchoScore(a, b))
	}
	// longer mic line that starts with the tab line must still count as echo
	mic := normalizeTranscript("Not much. Just hanging out. I'm mostly just wondering if you got any big plans for tonight or if")
	tab := normalizeTranscript("Not much. Just hanging out. I'm mostly just wondering if you've")
	if textEchoScore(mic, tab) < 0.4 {
		t.Fatalf("partial echo score too low: %v", textEchoScore(mic, tab))
	}
	if textEchoScore(normalizeTranscript("working on my application"), b) > 0.3 {
		t.Fatalf("unrelated text should not overlap much")
	}
}

func TestMergeDropsMicWhenTabArrivesLater(t *testing.T) {
	micFirst := []meetings.Segment{{
		Start: 1, End: 4, Speaker: "You", Source: "mic",
		Text: "Not much. Just hanging out. I'm mostly just wondering if you got any big plans for tonight or if",
	}}
	tabLater := []meetings.Segment{{
		Start: 1.1, End: 3.5, Speaker: "Person A", Source: "tab",
		Text: "Not much. Just hanging out. I'm mostly just wondering if you've",
	}}
	got := mergeSegmentsLocked(micFirst, tabLater)
	if len(got) != 1 || got[0].Source != "tab" {
		t.Fatalf("want only tab after retroactive drop, got %+v", got)
	}
}
