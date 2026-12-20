package web

import (
	"io/fs"
	"testing"
)

func TestDistOpens(t *testing.T) {
	if Dist == nil {
		t.Fatal("Dist is nil")
	}
	if _, err := fs.Stat(Dist, "."); err != nil {
		t.Fatalf("opening the embedded dist: %v", err)
	}
}
