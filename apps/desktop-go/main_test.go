package main

import (
	"strings"
	"testing"
)

func TestRootCmdSendToAcceptsFileArgs(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"--send-to", "00000000-0000-0000-0000-000000000000", "--profile", "nonexistent-test-profile", "/tmp/example.txt"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error because no daemon is running for test profile, got nil")
	}
	if strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("unexpected cobra subcommand error: %v", err)
	}
	if !strings.Contains(err.Error(), "daemon not running") {
		t.Fatalf("expected daemon not running error, got: %v", err)
	}
}

func TestRootCmdRejectsUnknownCommandWithoutSendTo(t *testing.T) {
	cmd := newRootCmd()
	cmd.SetArgs([]string{"notacommand"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected unknown command error, got nil")
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("expected unknown command error, got: %v", err)
	}
}
