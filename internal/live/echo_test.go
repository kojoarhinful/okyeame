package live

import (
	"testing"

	"okyeame/internal/meetings"
)

func TestMicEcho(t *testing.T) {
	line := func(source string, start, end float64, text string) meetings.Segment {
		return meetings.Segment{Source: source, Start: start, End: end, Text: text}
	}
	call := []meetings.Segment{
		line("tab", 1, 2, "Hi there."),
		line("tab", 3, 4, "How's your Thursday?"),
		line("tab", 5, 7, "I'm doing great. It's New Year's Eve, so"),
		line("tab", 7, 10, "the energy feels a little more electric than a normal Thursday."),
	}
	cases := []struct {
		name string
		mic  meetings.Segment
		echo bool
	}{
		{"misheard", line("mic", 1.1, 4.1, "Hi there. How are you doing? How's your thirst?"), true},
		{"split differently", line("mic", 5.1, 10, "It's New Year's Eve, so the energy feels a little more electric"), true},
		{"tail only", line("mic", 7.1, 10, "the energy feels a little more electric than a normal Thursday."), true},
		{"my own words", line("mic", 11, 13, "Thank you for joining the meeting today."), false},
		{"my later reply", line("mic", 13, 14, "Hi there."), false},
		{"talking over them", line("mic", 8, 9, "Wait, can I stop you?"), false},
	}
	for _, c := range cases {
		if got := micEchoesAny(c.mic, call); got != c.echo {
			t.Errorf("%s: echo = %v, want %v", c.name, got, c.echo)
		}
	}
}
