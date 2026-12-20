package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// connectAttempts is how often a request is sent when no connection can be made:
	// the first try and two retries. Nothing else is retried: a request the server got may have
	// been answered in part, and a timeout would only wait as long again.
	connectAttempts = 3
	// maxErrorText is how much of an error answer goes into the error message.
	maxErrorText = 2048
)

// credentialsPattern matches the user:password@ of a URL.
var credentialsPattern = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*://)[^/?#]*@`)

// RedactEndpoint returns endpoint without the user and password of its URL, for everything that
// is printed, logged or recorded.
func RedactEndpoint(endpoint string) string {
	return credentialsPattern.ReplaceAllString(endpoint, "$1")
}

// transport sends JSON to a model server and maps the failures to errors that say what to do.
type transport struct {
	profile Profile
	http    *http.Client
	// offline is HARNESS_OFFLINE=1 when the client was made: every request is refused.
	offline bool
	// user holds the credentials of the endpoint, sent as basic auth. They are taken out of the
	// URL, so no error or record that names the endpoint can carry them.
	user *url.Userinfo
}

func newTransport(profile Profile) *transport {
	if profile.Timeout == 0 {
		profile.Timeout = DefaultTimeout
	}
	if profile.RetryDelay == 0 {
		profile.RetryDelay = DefaultRetryDelay
	}
	if profile.MaxResponseBytes == 0 {
		profile.MaxResponseBytes = DefaultMaxResponseBytes
	}
	t := &transport{profile: profile, http: &http.Client{Timeout: profile.Timeout}, offline: os.Getenv(OfflineEnv) == "1"}
	if parsed, err := url.Parse(profile.Endpoint); err == nil {
		t.user = parsed.User
	}
	t.profile.Endpoint = strings.TrimRight(RedactEndpoint(profile.Endpoint), "/")
	return t
}

// post sends body as JSON to path and decodes the JSON answer into out.
func (t *transport) post(ctx context.Context, path string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return t.do(ctx, http.MethodPost, path, payload, out)
}

// get fetches path and decodes the JSON answer into out.
func (t *transport) get(ctx context.Context, path string, out any) error {
	return t.do(ctx, http.MethodGet, path, nil, out)
}

func (t *transport) do(ctx context.Context, method, path string, payload []byte, out any) error {
	if t.offline {
		return ErrOffline
	}
	target := t.profile.Endpoint + path
	delay := t.profile.RetryDelay
	for attempt := 1; ; attempt++ {
		request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		request.Header.Set("Content-Type", "application/json")
		if t.user != nil {
			password, _ := t.user.Password()
			request.SetBasicAuth(t.user.Username(), password)
		}
		response, err := t.http.Do(request)
		if err == nil {
			defer response.Body.Close()
			return t.decode(response, out)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !isConnectionError(err) {
			return fmt.Errorf("request to %s failed: %w", target, err)
		}
		if attempt == connectAttempts {
			return fmt.Errorf("%w: %s could not be connected to, %d tries (is the server running?): %v", ErrUnreachable, t.profile.Endpoint, attempt, err)
		}
		select {
		case <-time.After(delay):
			delay *= 2
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// isConnectionError is true for a connection that could not be made, where the server cannot
// have seen the request.
func isConnectionError(err error) bool {
	var opError *net.OpError
	return errors.As(err, &opError) && opError.Op == "dial" && !opError.Timeout()
}

// decode turns the HTTP answer into out, or into an error that carries the server's message.
func (t *transport) decode(response *http.Response, out any) error {
	// One byte more than allowed tells a full answer from a too long one.
	content, err := io.ReadAll(io.LimitReader(response.Body, int64(t.profile.MaxResponseBytes)+1))
	if err != nil {
		return fmt.Errorf("read the answer of %s: %w", t.profile.Endpoint, err)
	}
	if len(content) > t.profile.MaxResponseBytes {
		return fmt.Errorf("the answer of %s is longer than %d bytes (model.max_response_bytes); it was not read", t.profile.Endpoint, t.profile.MaxResponseBytes)
	}
	if response.StatusCode == http.StatusOK {
		if err := json.Unmarshal(content, out); err != nil {
			return fmt.Errorf("answer of %s is not the expected JSON: %w", t.profile.Endpoint, err)
		}
		return nil
	}
	message := serverMessage(content)
	if response.StatusCode == http.StatusNotFound && strings.Contains(strings.ToLower(message), "not found") {
		return fmt.Errorf("%w: %q on %s (%s); load it into the server first, the harness never pulls models", ErrModelNotFound, t.profile.Name, t.profile.Endpoint, message)
	}
	return fmt.Errorf("model server %s answered %d: %s", t.profile.Endpoint, response.StatusCode, message)
}

// serverMessage extracts the error text of an Ollama ({"error": "..."}) or OpenAI
// ({"error": {"message": "..."}}) answer, or the start of the body when it is neither. It is
// never longer than maxErrorText.
func serverMessage(content []byte) string {
	var wrapped struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(content, &wrapped) == nil && len(wrapped.Error) > 0 {
		var text string
		if json.Unmarshal(wrapped.Error, &text) == nil {
			return shorten(text)
		}
		var object struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(wrapped.Error, &object) == nil && object.Message != "" {
			return shorten(object.Message)
		}
	}
	return shorten(strings.TrimSpace(string(content)))
}

// shorten cuts text to maxErrorText bytes without breaking a character.
func shorten(text string) string {
	if len(text) <= maxErrorText {
		return text
	}
	cut := maxErrorText
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}

// wireTool is a tool definition as Ollama and the OpenAI API both take it.
type wireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

func wireTools(defs []ToolDef) []wireTool {
	var tools []wireTool
	for _, def := range defs {
		tool := wireTool{Type: "function"}
		tool.Function.Name = def.Name
		tool.Function.Description = def.Description
		tool.Function.Parameters = def.Parameters
		tools = append(tools, tool)
	}
	return tools
}

// objectOrEmpty makes sure tool call arguments are a JSON object on the wire.
func objectOrEmpty(arguments json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(arguments)) == 0 || string(bytes.TrimSpace(arguments)) == "null" {
		return json.RawMessage(`{}`)
	}
	return arguments
}
