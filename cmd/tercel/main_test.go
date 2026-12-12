package main

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelcases/tercel/internal/localapi"
)

func TestVersion(t *testing.T) {
	for _, command := range []string{"version", "--version"} {
		output := captureOutput(t, func() {
			if err := run([]string{command}); err != nil {
				t.Fatal(err)
			}
		})
		if output != version+"\n" {
			t.Fatalf("%s: %q, want %q", command, output, version)
		}
	}
}

func TestRejectsCommand(t *testing.T) {
	if err := run([]string{"unknown-command"}); err == nil {
		t.Fatal("run accepted an unavailable command")
	}
}

func TestPrintStatusUnpaired(t *testing.T) {
	output := captureOutput(t, func() {
		printStatus(localapi.Status{AgentVersion: "v0.1.0-beta.1"})
	})
	want := "\nTercel v0.1.0-beta.1 is installed.\n\nNo Tercel passkey is paired.\n\nTo create a passkey, run tercel pair\nTo update, run tercel update\nTo uninstall, run tercel uninstall\n\n"
	if output != want {
		t.Fatalf("status output = %q, want %q", output, want)
	}
	assertStatusSpacing(t, output)
}

func TestPrintStatusPairedWithoutSessions(t *testing.T) {
	last := time.Date(2026, time.July, 8, 19, 8, 22, 0, time.UTC)
	created := time.Date(2026, time.July, 10, 10, 30, 14, 0, time.UTC)
	output := captureOutput(t, func() {
		printStatus(localapi.Status{AgentVersion: "v0.1.0-beta.1", Paired: true, LastAccessAt: &last, PasskeyCreatedAt: &created})
	})
	assertStatusSpacing(t, output)
	for _, field := range []string{
		"Tercel v0.1.0-beta.1 is up.",
		"No active sessions.",
		"Go to te.rcel.xyz to access your terminal",
		"Last access         2026-07-08 19:08:22 UTC",
		"Passkey created     2026-07-10 10:30:14 UTC",
		"To revoke passkey, run tercel revoke",
		"To uninstall, run tercel uninstall",
	} {
		if !strings.Contains(output, field) {
			t.Fatalf("status output %q does not contain %q", output, field)
		}
	}
}

func TestPrintStatusWithSession(t *testing.T) {
	output := captureOutput(t, func() {
		printStatus(localapi.Status{AgentVersion: "v0.1.0-beta.1", Paired: true, Sessions: []localapi.SessionStatus{{User: "user@host", Connection: "direct", Transport: "WebRTC", LatencyMS: 5, IncomingIP: "203.0.113.7"}}})
	})
	assertStatusSpacing(t, output)
	for _, field := range []string{
		"Tercel v0.1.0-beta.1 is up.",
		"Active sessions     1",
		"User                user@host",
		"Connection          direct",
		"Transport           WebRTC",
		"Latency             5 ms",
		"Incoming IP         203.0.113.7",
		"To revoke passkey, run tercel revoke",
	} {
		if !strings.Contains(output, field) {
			t.Fatalf("status output %q does not contain %q", output, field)
		}
	}
	if strings.Contains(output, "Go to te.rcel.xyz") {
		t.Fatal("active status should not print the no-session landing message")
	}
}

func TestPrintStatusWithMultipleSessionsUsesOneSummary(t *testing.T) {
	output := captureOutput(t, func() {
		printStatus(localapi.Status{AgentVersion: "v0.1.0-beta.1", Paired: true, Sessions: []localapi.SessionStatus{
			{User: "marcel@rpi", Connection: "direct", Transport: "WebRTC", LatencyMS: 5, IncomingIP: "152.53.252.14"},
			{User: "marcel@phone", Connection: "relayed", Transport: "TURN", LatencyMS: 8, IncomingIP: "203.0.113.7"},
		}})
	})
	assertStatusSpacing(t, output)
	for _, field := range []string{
		"Active sessions     2",
		"User                multiple",
		"Connection          mixed",
		"Transport           mixed",
		"Latency             7 ms average",
		"Incoming IP         multiple",
	} {
		if !strings.Contains(output, field) {
			t.Fatalf("status output %q does not contain %q", output, field)
		}
	}
	if strings.Count(output, "User                ") != 1 {
		t.Fatalf("status output replicated session details: %q", output)
	}
}

func TestRevokePrintsPasskeyDeletionGuidance(t *testing.T) {
	home := t.TempDir()
	serverResult := serveLocalResponse(t, home, localapi.Response{})
	var revokeErr error
	output := captureOutput(t, func() { revokeErr = revoke(home) })
	if revokeErr != nil {
		t.Fatal(revokeErr)
	}
	if output != "Passkey revoked.\nYou can now delete the saved Tercel passkey.\n" {
		t.Fatalf("revoke output = %q", output)
	}
	if err := <-serverResult; err != nil {
		t.Fatal(err)
	}
}

func TestRevokeWithoutPasskeyIsNotMisleading(t *testing.T) {
	home := t.TempDir()
	serverResult := serveLocalResponse(t, home, localapi.Response{Error: noPairedPasskeyMessage})
	var revokeErr error
	output := captureOutput(t, func() { revokeErr = revoke(home) })
	if revokeErr != nil {
		t.Fatal(revokeErr)
	}
	if output != "No Tercel passkey is paired.\n" {
		t.Fatalf("revoke output = %q", output)
	}
	if err := <-serverResult; err != nil {
		t.Fatal(err)
	}
}

func TestPairDefaultsToWaitingAndReturnsFailureOnExpiry(t *testing.T) {
	home := t.TempDir()
	socket := filepath.Join(home, "run", "agent.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverResult := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			serverResult <- acceptErr
			return
		}
		defer connection.Close()
		request, readErr := localapi.ReadRequest(connection)
		if readErr == nil && request.Command != "pair" {
			readErr = errors.New("unexpected local API command")
		}
		if readErr == nil {
			readErr = localapi.WriteResponse(connection, localapi.Response{Pairing: &localapi.Pairing{URL: "https://te.rcel.xyz/pair#token", Code: "ABCD", ExpiresAt: time.Now().Add(-time.Second).Format(time.RFC3339)}})
		}
		serverResult <- readErr
	}()
	var pairErr error
	output := captureOutput(t, func() { pairErr = run([]string{"pair", "--home", home}) })
	if !errors.Is(pairErr, errPairingExpired) {
		t.Fatalf("pair error = %v, want errPairingExpired", pairErr)
	}
	if err := <-serverResult; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "Pairing link expired. Run tercel pair to try again.") {
		t.Fatalf("pair output = %q", output)
	}
}

func serveLocalResponse(t *testing.T, home string, response localapi.Response) <-chan error {
	t.Helper()
	socket := filepath.Join(home, "run", "agent.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr != nil {
			result <- acceptErr
			return
		}
		defer connection.Close()
		defer listener.Close()
		request, readErr := localapi.ReadRequest(connection)
		if readErr == nil && request.Command != "revoke" {
			readErr = errors.New("unexpected local API command")
		}
		if readErr == nil {
			readErr = localapi.WriteResponse(connection, response)
		}
		result <- readErr
	}()
	return result
}

func assertStatusSpacing(t *testing.T, output string) {
	t.Helper()
	if !strings.HasPrefix(output, "\n") {
		t.Fatalf("status output has no leading blank line: %q", output)
	}
	if !strings.HasSuffix(output, "\n\n") {
		t.Fatalf("status output has no trailing blank line: %q", output)
	}
}

func captureOutput(t *testing.T, callback func()) string {
	t.Helper()
	original := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	callback()
	_ = writer.Close()
	os.Stdout = original
	output, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}
