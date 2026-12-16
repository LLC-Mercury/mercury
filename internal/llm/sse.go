package llm

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// maxSSEEvent bounds the data of one event; a provider that streams more
// without ending the event is cut off instead of filling memory.
const maxSSEEvent = 4 << 20

var errSSEEventTooLarge = errors.New("the provider sent an oversized stream event")

// readSSE calls fn for every Server-Sent Event in r until EOF, fn returns an error,
// or fn returns stop=true. Multi-line data fields are joined with "\n".
func readSSE(r io.Reader, fn func(event, data string) (stop bool, err error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	var event string
	var data strings.Builder
	dispatch := func() (bool, error) {
		if data.Len() == 0 {
			event = ""
			return false, nil
		}
		stop, err := fn(event, data.String())
		event = ""
		data.Reset()
		return stop, err
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if stop, err := dispatch(); err != nil || stop {
				return err
			}
		case strings.HasPrefix(line, ":"):
			// comment / keep-alive
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(line[6:])
		case strings.HasPrefix(line, "data:"):
			if data.Len()+len(line) > maxSSEEvent {
				return errSSEEventTooLarge
			}
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(line[5:], " "))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	_, err := dispatch()
	return err
}
