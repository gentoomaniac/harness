package cli

import (
	"strings"
	"testing"

	"github.com/gentoomaniac/harness/pkg/config"
)

func TestThePlanDoesNotShowTheCredentialsOfTheEndpoint(t *testing.T) {
	cfg := &config.Config{Model: config.Model{Name: "m", API: "ollama", Endpoint: "http://alice:s3cret@gpu.example:11434", Context: 1}}
	line := describeModel(cfg, nil)
	if strings.Contains(line, "s3cret") || strings.Contains(line, "alice") || !strings.Contains(line, "http://gpu.example:11434") {
		t.Errorf("line = %q", line)
	}
}
