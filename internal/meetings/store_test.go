package meetings

import (
	"testing"
	"time"
)

func TestStorePersistsAndSearchesHistory(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	m := &Meeting{
		ID:        store.NewID(now),
		Title:     "Website launch call",
		Status:    StatusComplete,
		StartedAt: now,
		Segments: []Segment{
			{Start: 0, End: 3, Speaker: "Other", Source: "tab", Text: "We agreed the launch date is January 15."},
			{Start: 4, End: 7, Speaker: "You", Source: "mic", Text: "I will send the staging link by Friday."},
		},
		Analysis: Analysis{
			Summary:     "Launch date is January 15.",
			Decisions:   []Decision{{Text: "Launch on January 15", Status: "confirmed"}},
			ActionItems: []ActionItem{{Task: "Send the staging link", Owner: "You", Deadline: "Friday"}},
		},
	}
	if err := store.Create(m); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Segments) != 2 || got.Title != m.Title {
		t.Fatalf("meeting did not round-trip: %+v", got)
	}
	hits := store.Search("what did we agree about the launch date?", "", 5)
	if len(hits) != 1 || hits[0].MeetingID != m.ID {
		t.Fatalf("history search = %+v", hits)
	}
	if other := store.Search("launch date", m.ID, 5); len(other) != 0 {
		t.Fatalf("excludeID should hide the current meeting: %+v", other)
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].SegmentCount != 2 {
		t.Fatalf("list = %+v, err=%v", list, err)
	}
}

func TestStoreRejectsBadID(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("../escape"); err == nil {
		t.Fatal("expected invalid id to fail")
	}
}
