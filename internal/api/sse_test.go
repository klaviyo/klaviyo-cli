package api

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func readAllEvents(t *testing.T, input string) ([]Event, *EventReader) {
	t.Helper()
	er := NewEventReader(strings.NewReader(input))
	var events []Event
	for {
		ev, err := er.Next()
		if errors.Is(err, io.EOF) {
			return events, er
		}
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
}

func TestEventReaderParsesFields(t *testing.T) {
	events, _ := readAllEvents(t, "id: 7\nevent: tick\nretry: 2500\ndata: one\ndata: two\n\n")
	want := []Event{{ID: "7", Type: "tick", Data: "one\ntwo", Retry: 2500 * time.Millisecond}}
	if !reflect.DeepEqual(events, want) {
		t.Errorf("events = %+v, want %+v", events, want)
	}
}

func TestEventReaderLineEndingsCommentsAndBOM(t *testing.T) {
	// CRLF, bare CR, and LF terminators, a comment, a field with no colon,
	// a value without the optional space, and a leading BOM.
	input := "\xef\xbb\xbf: hello\r\ndata:a\r\ndata\r\n\r\n" + "data: b\r\r" + "data: c\n\n"
	events, _ := readAllEvents(t, input)
	want := []Event{{Data: "a\n"}, {Data: "b"}, {Data: "c"}}
	if !reflect.DeepEqual(events, want) {
		t.Errorf("events = %+v, want %+v", events, want)
	}
}

func TestEventReaderLastEventIDPersistsButEventIDDoesNot(t *testing.T) {
	events, er := readAllEvents(t, "id: 1\ndata: a\n\ndata: b\n\nid: 9\n\n")
	if events[1].ID != "" {
		t.Errorf("second event inherited ID %q", events[1].ID)
	}
	if got := er.LastEventID(); got != "9" {
		t.Errorf("LastEventID = %q, want 9 (set by a block with no data)", got)
	}
}

func TestEventReaderDiscardsIncompleteEventAtEOF(t *testing.T) {
	events, _ := readAllEvents(t, "data: done\n\ndata: partial\n")
	if len(events) != 1 || events[0].Data != "done" {
		t.Errorf("events = %+v, want only the complete event", events)
	}
}

func TestEventReaderDoesNotCommitIDOfCutOffEvent(t *testing.T) {
	er := NewEventReader(strings.NewReader("id: 4\ndata: a\n\nid: 5\ndata: b\n"))
	if ev, err := er.Next(); err != nil || ev.ID != "4" {
		t.Fatalf("first event = %+v, %v", ev, err)
	}
	if _, err := er.Next(); err == nil {
		t.Fatal("expected EOF for the cut-off event")
	}
	if got := er.LastEventID(); got != "4" {
		t.Errorf("LastEventID = %q, want 4: event 5 was never delivered", got)
	}
}

func TestEventReaderBoundsEventSize(t *testing.T) {
	line := "data: " + strings.Repeat("x", 1<<20) + "\n"
	er := NewEventReader(strings.NewReader(strings.Repeat(line, 17)))
	if _, err := er.Next(); !errors.Is(err, ErrEventTooLarge) {
		t.Errorf("err = %v, want ErrEventTooLarge", err)
	}
}
