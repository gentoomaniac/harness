package model

import (
	"os"
	"testing"
)

// The tests here talk to httptest servers through the real clients, which HARNESS_OFFLINE=1
// (set by make check) would refuse; TestOfflineRefusesEveryRequest sets it where it is meant.
func TestMain(m *testing.M) {
	os.Unsetenv(OfflineEnv)
	os.Exit(m.Run())
}
