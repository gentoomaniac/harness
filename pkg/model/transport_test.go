package model

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func chatOnce(t *testing.T, profile Profile) error {
	t.Helper()
	client, err := New(profile)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Chat(context.Background(), Request{Messages: []Message{{Role: RoleUser, Content: "hi"}}})
	return err
}

func TestAnswerLargerThanTheLimitIsRefused(t *testing.T) {
	big := `{"message":{"role":"assistant","content":"` + strings.Repeat("x", 4096) + `"}}`
	for name, status := range map[string]int{"success": http.StatusOK, "error": http.StatusInternalServerError} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(big))
			}))
			defer server.Close()
			profile := ollamaProfile(server.URL)
			profile.MaxResponseBytes = 1024
			err := chatOnce(t, profile)
			if err == nil || !strings.Contains(err.Error(), "longer than 1024 bytes") {
				t.Errorf("error = %v", err)
			}
		})
	}
}

func TestAnswerAtTheLimitIsRead(t *testing.T) {
	body := `{"message":{"role":"assistant","content":"ok"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	profile := ollamaProfile(server.URL)
	profile.MaxResponseBytes = len(body)
	if err := chatOnce(t, profile); err != nil {
		t.Errorf("error = %v", err)
	}
}

func TestStructuredErrorTextIsCapped(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"` + strings.Repeat("é", 5000) + `"}`))
	}))
	defer server.Close()
	err := chatOnce(t, ollamaProfile(server.URL))
	if err == nil || len(err.Error()) > maxErrorText+200 || !strings.HasSuffix(err.Error(), "...") {
		t.Errorf("error of %d bytes: %.100s", len(err.Error()), err)
	}
}

func TestCredentialsOfTheEndpointAreSentAsAuthAndNeverShown(t *testing.T) {
	var user, password string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ = r.BasicAuth()
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"no"}`))
	}))
	url := strings.Replace(server.URL, "http://", "http://alice:s3cret@", 1)
	err := chatOnce(t, ollamaProfile(url))
	if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "alice") {
		t.Errorf("error = %v", err)
	}
	if user != "alice" || password != "s3cret" {
		t.Errorf("basic auth = %q, %q", user, password)
	}

	server.Close()
	err = chatOnce(t, ollamaProfile(url))
	if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "alice") {
		t.Errorf("error of a closed server = %v", err)
	}
}

func TestRedactEndpoint(t *testing.T) {
	tests := map[string]string{
		"http://127.0.0.1:11434":          "http://127.0.0.1:11434",
		"https://u:p@host:1/v1":           "https://host:1/v1",
		"https://u@host":                  "https://host",
		"https://u:p%40x@host/path?q=a@b": "https://host/path?q=a@b",
		"/some/replay/file.json":          "/some/replay/file.json",
	}
	for endpoint, want := range tests {
		if got := RedactEndpoint(endpoint); got != want {
			t.Errorf("RedactEndpoint(%q) = %q, want %q", endpoint, got, want)
		}
	}
}
