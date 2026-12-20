package model

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOfflineRefusesEveryRequest(t *testing.T) {
	t.Setenv(OfflineEnv, "1")
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
	}))
	defer server.Close()
	for name, profile := range map[string]Profile{"ollama": ollamaProfile(server.URL), "openai": openAIProfile(server.URL)} {
		t.Run(name, func(t *testing.T) {
			if err := chatOnce(t, profile); !errors.Is(err, ErrOffline) {
				t.Errorf("err = %v, want ErrOffline", err)
			}
		})
	}
	if requests != 0 {
		t.Errorf("the server saw %d requests, want none", requests)
	}
}
