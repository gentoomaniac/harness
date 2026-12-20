package mcpclient

import (
	"fmt"
	"io"
	"mime"
	"net/http"
)

// maxHTTPBodyBytes is the most one HTTP response of an MCP server may have: the SDK reads
// bodies without a limit. A variable only so tests can lower it.
var maxHTTPBodyBytes int64 = 8 << 20

// cappedTransport hands every response, errors included, to the SDK with a body that fails
// once it is longer than maxHTTPBodyBytes, like the model clients cap an answer.
type cappedTransport struct {
	name string
	next http.RoundTripper
}

func (t cappedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	response.Body = &cappedBody{
		body: response.Body, limit: maxHTTPBodyBytes, name: t.name,
		// A stream lives long, so one message of it is what must be small. Only a successful
		// response is a stream the SDK reads event by event; it reads the body of any other
		// whole, whatever its content type says.
		perEvent: mediaType == "text/event-stream" && response.StatusCode/100 == 2,
	}
	return response, nil
}

// cappedBody is a response body that fails with an error past limit bytes: in all, or, for a
// server-sent event stream, within one event (events are separated by a blank line).
type cappedBody struct {
	body     io.ReadCloser
	limit    int64
	name     string
	perEvent bool
	// counted is the bytes since the start of the body, or of the event; afterNewline is
	// whether the last byte (not counting a CR) was a line feed.
	counted      int64
	afterNewline bool
}

func (b *cappedBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	for _, c := range p[:n] {
		b.counted++
		switch {
		case c == '\r':
		case c == '\n' && b.afterNewline && b.perEvent:
			b.counted, b.afterNewline = 0, false
		default:
			b.afterNewline = c == '\n'
		}
		if b.counted > b.limit {
			return 0, fmt.Errorf("a response of MCP server %q is longer than %d bytes; it was not read", b.name, b.limit)
		}
	}
	return n, err
}

func (b *cappedBody) Close() error { return b.body.Close() }
