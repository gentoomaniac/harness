package sandbox

import (
	"context"
	"strings"
	"testing"
)

func TestCheckImageRef(t *testing.T) {
	for _, ref := range []string{"localhost/harness-base:latest", "alpine", "registry.example:5000/team/app:1.2_3", "localhost/x@sha256:" + strings.Repeat("a", 64)} {
		if err := CheckImageRef(ref); err != nil {
			t.Errorf("%s: %v", ref, err)
		}
	}
	for _, ref := range []string{"", "--privileged", "-v", "a b", "a/../b", "x;y", "x\ny", "x@sha256:abc"} {
		if err := CheckImageRef(ref); err == nil {
			t.Errorf("%q was accepted", ref)
		}
	}
}

func TestCheckDevice(t *testing.T) {
	for _, device := range []string{"/dev/dri", "/dev/dri/renderD128"} {
		if err := CheckDevice(device); err != nil {
			t.Errorf("%s: %v", device, err)
		}
	}
	for _, device := range []string{"", "/dev", "/dev/", "/etc/passwd", "/dev/../etc", "/dev/dri/../../etc", "/dev//dri", "/dev/sda:/etc/x:rw", "/dev/a,b", "dev/dri"} {
		if err := CheckDevice(device); err == nil {
			t.Errorf("%q was accepted", device)
		}
	}
}

func TestImageIDMustBeAFullID(t *testing.T) {
	for printed, ok := range map[string]bool{
		"sha256:" + strings.Repeat("b", 64): true, strings.Repeat("b", 64): true,
		"abc": false, "sha256:" + strings.Repeat("B", 64): false, "--rm": false,
	} {
		runner := &fakeRunner{answer: func([]string) (Output, error) { return Output{Stdout: []byte(printed + "\n")}, nil }}
		id, err := Client{Runner: runner}.ImageID(context.Background(), "img")
		if (err == nil) != ok || (ok && id != strings.Repeat("b", 64)) {
			t.Errorf("%q: %q, %v", printed, id, err)
		}
	}
}
