package version

import (
	"strings"
	"testing"
)

func TestVersionFormat(t *testing.T) {
	if !strings.HasPrefix(Version, "v") {
		t.Fatalf("expected version prefix 'v', got %q", Version)
	}
}
