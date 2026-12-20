// Package sandbox runs commands in rootless podman containers, one per attempt (design.md §14).
// It talks to the `podman` command by argv, never through a shell or an API socket.
package sandbox

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseSize reads a byte count written as "1G", "512M", "64K", "2GiB" or plain digits. Units
// are powers of 1024 and case does not matter. The result is positive.
func ParseSize(text string) (int64, error) {
	trimmed := strings.ToUpper(strings.TrimSpace(text))
	trimmed = strings.TrimSuffix(strings.TrimSuffix(trimmed, "B"), "I")
	multiplier := int64(1)
	for suffix, factor := range map[string]int64{"K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "T": 1 << 40} {
		if strings.HasSuffix(trimmed, suffix) {
			trimmed, multiplier = strings.TrimSuffix(trimmed, suffix), factor
			break
		}
	}
	count, err := strconv.ParseInt(strings.TrimSpace(trimmed), 10, 64)
	if err != nil || count <= 0 || count > (1<<62)/multiplier {
		return 0, fmt.Errorf("invalid size %q (use a positive number with an optional unit K, M, G or T, like 512M)", text)
	}
	return count * multiplier, nil
}
