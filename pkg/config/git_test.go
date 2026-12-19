package config

import (
	"strings"
	"testing"
)

func TestGitAuthor(t *testing.T) {
	path, _ := writeConfig(t, "[workspace]\nroot = \"WORKSPACE\"\n[git]\nauthor = \"Ada L. <ada@example.test>\"\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if name, email := cfg.Git.Identity(); name != "Ada L." || email != "ada@example.test" {
		t.Errorf("Identity() = %q, %q", name, email)
	}
	if cfg.Git.DefaultAuthor {
		t.Error("DefaultAuthor is set although the file names an author")
	}

	defaulted, _ := writeConfig(t, "[workspace]\nroot = \"WORKSPACE\"\n")
	cfg, err = Load(defaulted)
	if err != nil {
		t.Fatal(err)
	}
	if name, email := cfg.Git.Identity(); name != "harness" || email != "harness@localhost" {
		t.Errorf("default Identity() = %q, %q", name, email)
	}
	if !cfg.Git.DefaultAuthor {
		t.Error("DefaultAuthor is not set although the file has no author")
	}
}

func TestGitAuthorMustBeNameAndEmail(t *testing.T) {
	for _, author := range []string{"", "no email", "<only@example.test>", "Name <not-an-email>"} {
		path, _ := writeConfig(t, "[workspace]\nroot = \"WORKSPACE\"\n[git]\nauthor = \""+author+"\"\n")
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "git.author") {
			t.Errorf("author %q: Load() error = %v", author, err)
		}
	}
}
