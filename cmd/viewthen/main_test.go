package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/chitudorin/viewthen/app"
)

func TestCLIHelpSmoke(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := app.RunCLI(context.Background(), []string{"--help"}, &stdout, &stderr, app.Hooks{})
	if code != 0 {
		t.Fatalf("code = %d, want 0 (stderr=%q)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Usage: viewthen <command>") {
		t.Fatalf("stdout = %q, want usage", stdout.String())
	}
}
