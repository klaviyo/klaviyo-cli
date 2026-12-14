package api

import (
	"bufio"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

// maxEventLineBytes bounds one SSE line so a server that never sends a line
// terminator cannot grow the buffer without limit.
const maxEventLineBytes = 4 << 20

// byteOrderMark may precede the first line of a stream and is ignored.
const byteOrderMark = "\xef\xbb\xbf"

// ErrLineTooLong is returned by EventReader when a single line exceeds
// maxEventLineBytes.
var ErrLineTooLong = errors.New("event stream line too long")

// maxEventBytes bounds the data of one event, so a server that sends data:
// lines without ever ending the event can't grow it without limit.
const maxEventBytes = 16 << 20

// ErrEventTooLarge is returned by EventReader when one event's data exceeds
// maxEventBytes.
var ErrEventTooLarge = errors.New("event stream event too large")

// Event is one dispatched server-sent event.
type Event struct {
	// ID is the id: field of this event, empty when it carried none. Unlike
	// the WHATWG "last event ID" it does not inherit from earlier events, so
	// it is safe to deduplicate on.
	ID string
	// Type is the event: field; empty means the default "message".
	Type string
	// Data is the data: lines joined with "\n".
	Data string
	// Retry is the retry: field in this event, zero when absent.
	Retry time.Duration
}

// EventReader parses a text/event-stream body following the WHATWG
// event-stream rules: CRLF, LF, and CR line endings, a leading BOM,
// comment lines, multi-line data, and the id/event/data/retry fields.
type EventReader struct {
	r       *bufio.Reader
	started bool
	skipLF  bool
	// idBuffer holds the latest id: value; it becomes lastID only when a
	// blank line ends its block, so an event cut off mid-block doesn't
	// advance the resume point past an event that was never delivered.
	idBuffer string
	lastID   string
	retry    time.Duration
}

// NewEventReader returns a reader that parses events from r.
func NewEventReader(r io.Reader) *EventReader {
	return &EventReader{r: bufio.NewReader(r)}
}

// LastEventID is the id: value of the last completed block, including blocks
// that dispatched no event. It is what a reconnect sends as Last-Event-ID.
func (er *EventReader) LastEventID() string { return er.lastID }

// Retry is the most recent retry: value seen, zero when none.
func (er *EventReader) Retry() time.Duration { return er.retry }

// Next blocks until the next event is dispatched. It returns io.EOF when the
// stream ends; a partial event pending at that point is discarded, as the
// spec requires.
func (er *EventReader) Next() (Event, error) {
	var ev Event
	var data strings.Builder
	hasData := false
	for {
		line, err := er.readLine()
		if err != nil {
			return Event{}, err
		}
		if line == "" {
			er.lastID = er.idBuffer
			if !hasData {
				ev = Event{}
				continue
			}
			ev.Data = strings.TrimSuffix(data.String(), "\n")
			return ev, nil
		}
		if line[0] == ':' {
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch name {
		case "data":
			if data.Len()+len(value)+1 > maxEventBytes {
				return Event{}, ErrEventTooLarge
			}
			data.WriteString(value)
			data.WriteByte('\n')
			hasData = true
		case "event":
			ev.Type = value
		case "id":
			if !strings.ContainsRune(value, 0) {
				ev.ID = value
				er.idBuffer = value
			}
		case "retry":
			if ms, err := strconv.ParseUint(value, 10, 31); err == nil {
				ev.Retry = time.Duration(ms) * time.Millisecond
				er.retry = ev.Retry
			}
		}
	}
}

// readLine reads one line terminated by CRLF, LF, or CR. A CR ends the line
// at once rather than waiting to see whether an LF follows, so a CR-only
// stream is not delayed by a byte; the LF is skipped on the next read.
func (er *EventReader) readLine() (string, error) {
	var line []byte
	for {
		b, err := er.r.ReadByte()
		if err != nil {
			return "", err
		}
		if er.skipLF {
			er.skipLF = false
			if b == '\n' {
				continue
			}
		}
		switch b {
		case '\n', '\r':
			er.skipLF = b == '\r'
			s := string(line)
			if !er.started {
				er.started = true
				s = strings.TrimPrefix(s, byteOrderMark)
			}
			return s, nil
		}
		if len(line) >= maxEventLineBytes {
			return "", ErrLineTooLong
		}
		line = append(line, b)
	}
}
