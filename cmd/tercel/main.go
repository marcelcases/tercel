package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/marcelcases/tercel/internal/agent"
	"github.com/marcelcases/tercel/internal/localapi"
)

var version = "dev"
var errPairingExpired = errors.New("pairing link expired")

const noPairedPasskeyMessage = "no Tercel passkey is paired"

func main() {
	if err := run(os.Args[1:]); err != nil {
		if !errors.Is(err, errPairingExpired) {
			fmt.Fprintln(os.Stderr, "tercel:", err)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "version") {
		fmt.Println(version)
		return nil
	}
	if len(args) == 0 {
		return errors.New("expected agent, pair, revoke, status, update, version, or uninstall")
	}

	command := args[0]
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	home := flags.String("home", defaultHome(), "Tercel state directory")
	cancel := flags.Bool("cancel", false, "cancel the pending pairing request")
	wait := flags.Bool("wait", false, "wait for browser pairing to complete (default for pair)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	if *cancel && command != "pair" {
		return errors.New("--cancel is only valid with pair")
	}

	switch command {
	case "agent":
		if *cancel {
			return errors.New("--cancel is only valid with pair")
		}
		return runAgent(*home)
	case "pair":
		if *cancel && *wait {
			return errors.New("--cancel and --wait cannot be used together")
		}
		if *cancel {
			return call(*home, "cancel")
		}
		return pair(*home, true)
	case "revoke":
		if *wait {
			return errors.New("--wait is only valid with pair")
		}
		return revoke(*home)
	case "uninstall":
		if *wait {
			return errors.New("--wait is only valid with pair")
		}
		return uninstall(*home)
	case "status":
		if *wait {
			return errors.New("--wait is only valid with pair")
		}
		return call(*home, "status")
	case "update", "upgrade": // Keep the old command working for existing installs.
		if *wait {
			return errors.New("--wait is only valid with pair")
		}
		return upgrade(*home)
	default:
		return errors.New("expected agent, pair, revoke, status, update, version, or uninstall")
	}
}

func runAgent(home string) error {
	daemon, err := agent.Start(home, version)
	if err != nil {
		return err
	}
	defer daemon.Close()
	pidPath := filepath.Join(home, "run", "agent.pid")
	if err := os.WriteFile(pidPath, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(pidPath)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return daemon.Run(ctx)
}

func call(home, command string) error {
	response, err := request(home, command, command == "pair")
	if err != nil {
		return err
	}
	if response.Status != nil {
		printStatus(*response.Status)
	}
	return nil
}

func pair(home string, wait bool) error {
	response, err := request(home, "pair", true)
	if err != nil {
		return err
	}
	if response.Pairing == nil {
		return errors.New("pairing request unavailable")
	}
	fmt.Printf("\nLink this host\nOpen the private URL below, enter its verification code, then create your passkey.\n  %s\n\nVerification code: %s\n", response.Pairing.URL, response.Pairing.Code)
	if !wait {
		return nil
	}
	expiresAt, err := time.Parse(time.RFC3339, response.Pairing.ExpiresAt)
	if err != nil {
		return err
	}
	for time.Now().Before(expiresAt) {
		response, err := request(home, "status", false)
		if err == nil && response.Status != nil && response.Status.PairingVerified {
			fmt.Print("\r\033[K✓ Verification code confirmed. Finish passkey setup in your browser.\n")
			return nil
		}
		remaining := time.Until(expiresAt).Round(time.Second)
		fmt.Printf("\r\033[KWaiting for browser pairing · expires in %02d:%02d", int(remaining.Minutes()), int(remaining.Seconds())%60)
		time.Sleep(time.Second)
	}
	fmt.Print("\r\033[KPairing link expired. Run tercel pair to try again.\n")
	return errPairingExpired
}

func request(home, command string, retryUnavailable bool) (localapi.Response, error) {
	deadline := time.Now().Add(35 * time.Second)
	for {
		response, err := localapi.Call(filepath.Join(home, "run", "agent.sock"), localapi.Request{Command: command})
		if err != nil {
			return localapi.Response{}, fmt.Errorf("agent is not running: %w", err)
		}
		if response.Error == "agent control connection is unavailable" && retryUnavailable && time.Now().Before(deadline) {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		if response.Error != "" {
			return localapi.Response{}, errors.New(response.Error)
		}
		return response, nil
	}
}

func revoke(home string) error {
	response, err := request(home, "revoke", true)
	if err != nil {
		if err.Error() == noPairedPasskeyMessage {
			fmt.Println("No Tercel passkey is paired.")
			return nil
		}
		return err
	}
	_ = response
	fmt.Println("Passkey revoked.")
	fmt.Println("You can now delete the saved Tercel passkey.")
	return nil
}

func printStatus(status localapi.Status) {
	fmt.Println()
	defer fmt.Println()
	versionText := strings.TrimPrefix(status.AgentVersion, "v")
	if versionText == "" {
		versionText = "unknown"
	}
	if !status.Paired {
		fmt.Printf("Tercel v%s is installed.\n\nNo Tercel passkey is paired.\n\nTo create a passkey, run tercel pair\nTo update, run tercel update\nTo uninstall, run tercel uninstall\n", versionText)
		return
	}
	fmt.Printf("Tercel v%s is up.\n\n", versionText)
	if len(status.Sessions) == 0 {
		fmt.Print("No active sessions.\n\nGo to te.rcel.xyz to access your terminal\n\n")
		printStatusTimes(status)
		fmt.Print("\nTo update, run tercel update\nTo revoke passkey, run tercel revoke\nTo uninstall, run tercel uninstall\n")
		return
	}
	fmt.Printf("Active sessions     %d\n\n", len(status.Sessions))
	session := summarizeSessions(status.Sessions)
	latency := fmt.Sprintf("%d ms", session.LatencyMS)
	if len(status.Sessions) > 1 {
		latency += " average"
	}
	fmt.Printf("User                %s\nConnection          %s\nTransport           %s\nLatency             %s\nIncoming IP         %s\n", valueOr(session.User, "unknown"), valueOr(session.Connection, "unknown"), valueOr(session.Transport, "unknown"), latency, valueOr(session.IncomingIP, "unknown"))
	printStatusTimes(status)
	fmt.Print("\nTo update, run tercel update\nTo revoke passkey, run tercel revoke\nTo uninstall, run tercel uninstall\n")
}

func summarizeSessions(sessions []localapi.SessionStatus) localapi.SessionStatus {
	if len(sessions) == 0 {
		return localapi.SessionStatus{}
	}
	summary := localapi.SessionStatus{
		User:       summarizeSessionField(sessions, func(session localapi.SessionStatus) string { return session.User }, "multiple"),
		Connection: summarizeSessionField(sessions, func(session localapi.SessionStatus) string { return session.Connection }, "mixed"),
		Transport:  summarizeSessionField(sessions, func(session localapi.SessionStatus) string { return session.Transport }, "mixed"),
		IncomingIP: summarizeSessionField(sessions, func(session localapi.SessionStatus) string { return session.IncomingIP }, "multiple"),
	}
	for _, session := range sessions {
		summary.LatencyMS += session.LatencyMS
	}
	summary.LatencyMS = (summary.LatencyMS + len(sessions)/2) / len(sessions)
	return summary
}

func summarizeSessionField(sessions []localapi.SessionStatus, value func(localapi.SessionStatus) string, different string) string {
	first := value(sessions[0])
	for _, session := range sessions[1:] {
		if value(session) != first {
			return different
		}
	}
	return first
}

func printStatusTimes(status localapi.Status) {
	fmt.Printf("Last access         %s\nPasskey created     %s\n", formatTime(status.LastAccessAt), formatTime(status.PasskeyCreatedAt))
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func formatTime(value *time.Time) string {
	if value == nil {
		return "Never"
	}
	return value.UTC().Format("2006-01-02 15:04:05 UTC")
}

const managedShellBlock = "# Tercel\n. \"$HOME/.local/bin/env\"\nexport PATH=\"$HOME/.local/bin:$PATH\"\n# End Tercel\n"
const managedEnvFile = "# Tercel-managed local environment.\nexport PATH=\"$HOME/.local/bin:$PATH\"\n"

func uninstall(home string) error {
	if _, err := request(home, "revoke", true); err != nil && !strings.Contains(err.Error(), "agent is not running") && !strings.Contains(err.Error(), noPairedPasskeyMessage) {
		return err
	}
	if err := stopUserService(home); err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	localBin := filepath.Join(userHome, ".local", "bin")
	tercelLink := filepath.Join(localBin, "tercel")
	if target, readErr := os.Readlink(tercelLink); readErr == nil {
		resolvedTarget, _ := filepath.EvalSymlinks(filepath.Join(filepath.Dir(tercelLink), target))
		resolvedHome, _ := filepath.EvalSymlinks(home)
		if resolvedTarget == filepath.Join(resolvedHome, "bin", "tercel") {
			if err := os.Remove(tercelLink); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	for _, profile := range []string{filepath.Join(userHome, ".bashrc"), filepath.Join(userHome, ".profile")} {
		if err := removeShellBlock(profile); err != nil {
			return err
		}
	}
	envFile := filepath.Join(localBin, "env")
	if data, readErr := os.ReadFile(envFile); readErr == nil && string(data) == managedEnvFile {
		if err := os.Remove(envFile); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(home); err != nil {
		return err
	}
	fmt.Println("Tercel uninstalled successfully.")
	fmt.Println("If you saved a Tercel passkey, you can delete it now.")
	return nil
}

func stopUserService(home string) error {
	if _, err := exec.LookPath("systemctl"); err == nil {
		commandPath := filepath.Join(home, "bin", "tercel")
		unitPath, showErr := exec.Command("systemctl", "--user", "show", "tercel.service", "-p", "ExecStart", "--value").Output()
		if showErr == nil && strings.Contains(string(unitPath), commandPath) {
			status := exec.Command("systemctl", "--user", "is-active", "--quiet", "tercel.service").Run()
			if status == nil {
				if err := exec.Command("systemctl", "--user", "disable", "--now", "tercel.service").Run(); err != nil {
					return fmt.Errorf("could not stop tercel.service: %w", err)
				}
			} else {
				_ = exec.Command("systemctl", "--user", "disable", "tercel.service").Run()
			}
			_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
		}
	}
	return stopAgentProcesses(home)
}

func stopAgentProcesses(home string) error {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	commandPath := filepath.Join(home, "bin", "tercel")
	for _, entry := range entries {
		pid, parseErr := strconv.Atoi(entry.Name())
		if parseErr != nil || pid == os.Getpid() {
			continue
		}
		command, readErr := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		arguments := strings.Split(string(command), "\x00")
		agentProcess := false
		for _, argument := range arguments[1:] {
			if argument == "agent" {
				agentProcess = true
				break
			}
		}
		if readErr != nil || !strings.Contains(string(command), commandPath) || !agentProcess {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("could not stop tercel agent: %w", err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err := syscall.Kill(pid, 0); err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	return nil
}

func removeShellBlock(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	updated := strings.ReplaceAll(string(data), managedShellBlock, "")
	if updated == string(data) {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(updated), info.Mode().Perm())
}

func defaultHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".tercel"
	}
	return filepath.Join(home, ".tercel")
}
