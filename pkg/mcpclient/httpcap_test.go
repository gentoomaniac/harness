package mcpclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gentoomaniac/harness/pkg/config"
)

func lowerBodyLimit(t *testing.T, limit int64) {
	t.Helper()
	old := maxHTTPBodyBytes
	maxHTTPBodyBytes = limit
	t.Cleanup(func() { maxHTTPBodyBytes = old })
}

func TestOversizedHTTPResponsesAreNotRead(t *testing.T) {
	lowerBodyLimit(t, 1<<10)
	// The SDK does not read the body of an error status, and swallows the error of a stream that
	// ends early; only the first case shows the cap in its words.
	for name, handler := range map[string]http.HandlerFunc{
		"a message": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, strings.Repeat("x", 1<<20))
		},
		"an error body": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, strings.Repeat("e", 1<<20), http.StatusInternalServerError)
		},
		"one event of a stream": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+strings.Repeat("x", 1<<20)+"\n\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			httpServer := httptest.NewServer(handler)
			defer httpServer.Close()
			manager := New([]config.MCPServer{{Name: "docs", URL: httpServer.URL + "/secret-path?token=hunter2"}}, t.TempDir(), 5*time.Second)
			defer manager.Close()
			_, problems := manager.Tools(t.Context(), []string{"docs.echo"})
			if len(problems) != 1 || name == "a message" && !strings.Contains(problems[0], "longer than") {
				t.Fatalf("problems = %v", problems)
			}
			if strings.Contains(problems[0], "hunter2") || strings.Contains(problems[0], httpServer.URL) {
				t.Errorf("the problem shows the configured URL: %s", problems[0])
			}
		})
	}
}

func TestCappedBodyCountsAServerSentEventsStreamPerEvent(t *testing.T) {
	event := "data: " + strings.Repeat("x", 40) + "\r\n\r\n"
	stream := func(events int) *cappedBody {
		return &cappedBody{body: io.NopCloser(strings.NewReader(strings.Repeat(event, events))), limit: 100, name: "docs", perEvent: true}
	}
	if _, err := io.ReadAll(stream(50)); err != nil {
		t.Errorf("many small events: %v", err)
	}
	long := &cappedBody{body: io.NopCloser(strings.NewReader("data: " + strings.Repeat("x", 200) + "\n\n")), limit: 100, name: "docs", perEvent: true}
	if _, err := io.ReadAll(long); err == nil {
		t.Error("an event over the limit was read")
	}
	plain := &cappedBody{body: io.NopCloser(strings.NewReader(strings.Repeat("a\n\n", 100))), limit: 100, name: "docs"}
	if _, err := io.ReadAll(plain); err == nil {
		t.Error("a plain body over the limit in all was read")
	}
}

// The SDK reads the body of an error status whole, so a content type that earns a stream its
// per-event budget must not do so for an error.
func TestAnErrorResponseLabelledAsAStreamIsCappedInAll(t *testing.T) {
	lowerBodyLimit(t, 1<<10)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, strings.Repeat("data: x\n\n", 1<<10))
	}))
	defer httpServer.Close()
	response, err := cappedTransport{name: "docs", next: http.DefaultTransport}.RoundTrip(mustRequest(t, httpServer.URL))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if _, err := io.ReadAll(response.Body); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Errorf("reading the body: error = %v", err)
	}
}

func mustRequest(t *testing.T, url string) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return request
}
