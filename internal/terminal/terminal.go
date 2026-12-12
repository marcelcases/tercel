// Package terminal owns direct WebRTC DataChannel terminal sessions.
package terminal

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
	"github.com/marcelcases/tercel/internal/control"
	"github.com/pion/webrtc/v4"
)

const (
	label           = "tercel.terminal.v1"
	maxFrame        = 64 << 10
	maxOutputFrame  = 16 << 10 // Stay below browser/Pion SCTP message-size boundaries.
	outputHighWater = 256 << 10
	outputLowWater  = 64 << 10
	outputDrainTime = 2 * time.Second
	minICEPort      = 55000
	maxICEPort      = 55099
	recoveryWindow  = 60 * time.Second
	heartbeatEvery  = 15 * time.Second
	heartbeatFrame  = 4
)

type Manager struct {
	mu        sync.Mutex
	terminals map[string]*session
	send      func(context.Context, string, any) error
	api       *webrtc.API
}
type session struct {
	mu              sync.Mutex
	id              string
	config          webrtc.Configuration
	manager         *Manager
	pc              *webrtc.PeerConnection
	dc              *webrtc.DataChannel
	pty             *os.File
	cmd             *exec.Cmd
	closed          bool
	closeOnce       sync.Once
	recovery        *time.Timer
	heartbeatStop   chan struct{}
	outputReady     chan struct{}
	outputStopped   chan struct{}
	answerSent      bool
	localCandidates []webrtc.ICECandidateInit
}

func New(send func(context.Context, string, any) error) *Manager {
	settings := webrtc.SettingEngine{}
	_ = settings.SetEphemeralUDPPortRange(minICEPort, maxICEPort)
	return &Manager{terminals: make(map[string]*session), send: send, api: webrtc.NewAPI(webrtc.WithSettingEngine(settings))}
}

func (m *Manager) Open(open control.TerminalOpen) error {
	if open.TerminalID == "" {
		return errors.New("invalid terminal")
	}
	ice := make([]webrtc.ICEServer, 0, len(open.ICEServers))
	for _, server := range open.ICEServers {
		ice = append(ice, webrtc.ICEServer{URLs: server.URLs, Username: server.Username, Credential: server.Credential})
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.terminals[open.TerminalID]; exists {
		return errors.New("terminal already exists")
	}
	m.terminals[open.TerminalID] = &session{id: open.TerminalID, config: webrtc.Configuration{ICEServers: ice}, manager: m}
	return nil
}

func (m *Manager) Signal(ctx context.Context, signal control.TerminalSignal) error {
	m.mu.Lock()
	terminal := m.terminals[signal.TerminalID]
	m.mu.Unlock()
	if terminal == nil {
		return errors.New("unknown terminal")
	}
	switch signal.Kind {
	case "offer", "ice_restart":
		return terminal.offer(ctx, signal.Data)
	case "candidate":
		return terminal.candidate(signal.Data)
	case "close":
		terminal.close(closeReason(signal.Data))
		return nil
	default:
		return errors.New("unsupported signal")
	}
}

func (t *session) offer(ctx context.Context, raw json.RawMessage) error {
	var description webrtc.SessionDescription
	if err := json.Unmarshal(raw, &description); err != nil || description.Type != webrtc.SDPTypeOffer || description.SDP == "" {
		return errors.New("invalid offer")
	}
	t.mu.Lock()
	pc := t.pc
	t.mu.Unlock()
	if pc == nil {
		var err error
		pc, err = t.manager.api.NewPeerConnection(t.config)
		if err != nil {
			return err
		}
		pc.OnICECandidate(t.localCandidate)
		pc.OnDataChannel(func(dc *webrtc.DataChannel) {
			if dc.Label() != label || t.setDataChannel(dc) != nil {
				_ = dc.Close()
				return
			}
			dc.OnOpen(func() {
				if t.startPTY() != nil {
					t.close("pty_start_failed")
					return
				}
				t.startHeartbeat()
				_ = t.manager.send(context.Background(), "terminal.signal", control.TerminalSignal{TerminalID: t.id, Kind: "active", Data: json.RawMessage(`{}`)})
			})
			dc.OnMessage(t.message)
		})
		pc.OnConnectionStateChange(t.connectionState)
		t.mu.Lock()
		t.pc = pc
		t.mu.Unlock()
	}
	t.mu.Lock()
	t.answerSent = false
	t.localCandidates = nil
	t.mu.Unlock()
	if err := pc.SetRemoteDescription(description); err != nil {
		return err
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return err
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		return err
	}
	encoded, err := json.Marshal(pc.LocalDescription())
	if err != nil {
		return err
	}
	if err := t.manager.send(ctx, "terminal.signal", control.TerminalSignal{TerminalID: t.id, Kind: "answer", Data: encoded}); err != nil {
		return err
	}
	t.mu.Lock()
	t.answerSent = true
	candidates := append([]webrtc.ICECandidateInit(nil), t.localCandidates...)
	t.localCandidates = nil
	t.mu.Unlock()
	for _, candidate := range candidates {
		t.sendCandidate(candidate)
	}
	return nil
}

func (t *session) localCandidate(candidate *webrtc.ICECandidate) {
	if candidate == nil {
		return
	}
	value := candidate.ToJSON()
	t.mu.Lock()
	if !t.answerSent {
		t.localCandidates = append(t.localCandidates, value)
		t.mu.Unlock()
		return
	}
	t.mu.Unlock()
	t.sendCandidate(value)
}

func (t *session) sendCandidate(candidate webrtc.ICECandidateInit) {
	encoded, err := json.Marshal(candidate)
	if err != nil {
		return
	}
	_ = t.manager.send(context.Background(), "terminal.signal", control.TerminalSignal{TerminalID: t.id, Kind: "candidate", Data: encoded})
}

func (t *session) candidate(raw json.RawMessage) error {
	var candidate webrtc.ICECandidateInit
	if err := json.Unmarshal(raw, &candidate); err != nil || candidate.Candidate == "" {
		return errors.New("invalid candidate")
	}
	t.mu.Lock()
	pc := t.pc
	t.mu.Unlock()
	if pc == nil || pc.RemoteDescription() == nil {
		return errors.New("candidate before offer")
	}
	return pc.AddICECandidate(candidate)
}

func closeReason(data json.RawMessage) string {
	var request struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(data, &request) == nil && request.Reason != "" && len(request.Reason) <= 64 {
		return request.Reason
	}
	return "browser_closed"
}

func (t *session) setDataChannel(dc *webrtc.DataChannel) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dc != nil || t.closed {
		return errors.New("unavailable")
	}
	t.dc = dc
	ready := make(chan struct{}, 1)
	t.outputReady = ready
	t.outputStopped = make(chan struct{})
	dc.SetBufferedAmountLowThreshold(outputLowWater)
	dc.OnBufferedAmountLow(func() {
		select {
		case ready <- struct{}{}:
		default:
		}
	})
	return nil
}
func (t *session) startPTY() error {
	t.mu.Lock()
	if t.closed || t.pty != nil {
		t.mu.Unlock()
		return errors.New("unavailable")
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	cmd := exec.Command(shell, "-l")
	cmd.Env = terminalEnvironment(os.Environ())
	ptmx, err := pty.Start(cmd)
	if err == nil {
		t.cmd, t.pty = cmd, ptmx
	}
	t.mu.Unlock()
	if err != nil {
		return err
	}
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		t.copyOutput(ptmx)
	}()
	go func() {
		_ = cmd.Wait()
		t.drainOutput(outputDone)
		t.close("shell_exit")
	}()
	return nil
}
func terminalEnvironment(environment []string) []string {
	filtered := make([]string, 0, len(environment)+3)
	for _, variable := range environment {
		if strings.HasPrefix(variable, "TERM=") || strings.HasPrefix(variable, "COLORTERM=") || strings.HasPrefix(variable, "TERM_PROGRAM=") {
			continue
		}
		filtered = append(filtered, variable)
	}
	return append(filtered, "TERM=xterm-ghostty", "COLORTERM=truecolor", "TERM_PROGRAM=tercel")
}

func (t *session) startHeartbeat() {
	t.mu.Lock()
	if t.closed || t.dc == nil || t.heartbeatStop != nil {
		t.mu.Unlock()
		return
	}
	dc := t.dc
	stop := make(chan struct{})
	t.heartbeatStop = stop
	t.mu.Unlock()
	go func() {
		ticker := time.NewTicker(heartbeatEvery)
		defer func() {
			ticker.Stop()
			t.mu.Lock()
			if t.heartbeatStop == stop {
				t.heartbeatStop = nil
			}
			t.mu.Unlock()
		}()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				t.mu.Lock()
				closed := t.closed || t.dc != dc
				t.mu.Unlock()
				if closed || dc.Send([]byte{heartbeatFrame}) != nil {
					return
				}
			}
		}
	}()
}

func (t *session) copyOutput(ptmx *os.File) {
	t.mu.Lock()
	dc, ready, stopped := t.dc, t.outputReady, t.outputStopped
	t.mu.Unlock()
	if dc == nil {
		return
	}
	frame := make([]byte, maxOutputFrame)
	frame[0] = 1
	for waitForOutput(dc.BufferedAmount, ready, stopped) {
		n, err := ptmx.Read(frame[1:])
		// Pion copies the payload into SCTP chunks before Send returns.
		if n > 0 && dc.Send(frame[:n+1]) != nil {
			t.close("channel_closed")
			return
		}
		if err != nil {
			return
		}
	}
}

func waitForOutput(buffered func() uint64, ready, stopped <-chan struct{}) bool {
	select {
	case <-stopped:
		return false
	default:
	}
	if buffered() < outputHighWater {
		return true
	}
	return waitForBufferedAmount(buffered, outputLowWater, ready, stopped, nil)
}

func waitForBufferedAmount(buffered func() uint64, limit uint64, ready, stopped <-chan struct{}, deadline <-chan time.Time) bool {
	for buffered() > limit {
		select {
		case <-stopped:
			return false
		case <-deadline:
			return false
		case <-ready:
		}
	}
	return true
}

func (t *session) drainOutput(done <-chan struct{}) {
	t.mu.Lock()
	dc, ready, stopped := t.dc, t.outputReady, t.outputStopped
	t.mu.Unlock()
	if dc == nil {
		return
	}
	timer := time.NewTimer(outputDrainTime)
	defer timer.Stop()
	select {
	case <-done:
	case <-stopped:
		return
	case <-timer.C:
		return
	}
	dc.SetBufferedAmountLowThreshold(0)
	waitForBufferedAmount(dc.BufferedAmount, 0, ready, stopped, timer.C)
}

func (t *session) message(message webrtc.DataChannelMessage) {
	if message.IsString || len(message.Data) == 0 || len(message.Data) > maxFrame {
		t.close("invalid_frame")
		return
	}
	if message.Data[0] == heartbeatFrame {
		if len(message.Data) != 1 {
			t.close("invalid_frame")
		}
		// DataChannel keepalive. It is intentionally not forwarded to the PTY.
		return
	}
	t.mu.Lock()
	ptmx, closed := t.pty, t.closed
	t.mu.Unlock()
	if closed || ptmx == nil {
		t.close("terminal_unavailable")
		return
	}
	switch message.Data[0] {
	case 1:
		if _, err := ptmx.Write(message.Data[1:]); err != nil {
			t.close("pty_write_failed")
		}
	case 2:
		if len(message.Data) != 5 {
			t.close("invalid_resize")
			return
		}
		cols, rows := binary.BigEndian.Uint16(message.Data[1:3]), binary.BigEndian.Uint16(message.Data[3:5])
		if cols == 0 || rows == 0 || cols > 1000 || rows > 1000 || pty.Setsize(ptmx, &pty.Winsize{Cols: cols, Rows: rows}) != nil {
			t.close("invalid_resize")
		}
	default:
		t.close("invalid_frame")
	}
}
func (t *session) connectionState(state webrtc.PeerConnectionState) {
	switch state {
	case webrtc.PeerConnectionStateDisconnected, webrtc.PeerConnectionStateFailed:
		t.mu.Lock()
		if t.recovery == nil && !t.closed {
			t.recovery = time.AfterFunc(recoveryWindow, func() { t.close("recovery_timeout") })
		}
		t.mu.Unlock()
	case webrtc.PeerConnectionStateConnected:
		t.mu.Lock()
		if t.recovery != nil {
			t.recovery.Stop()
			t.recovery = nil
		}
		t.mu.Unlock()
	case webrtc.PeerConnectionStateClosed:
		t.close("channel_closed")
	}
}
func (t *session) close(reason string) {
	t.closeOnce.Do(func() {
		t.mu.Lock()
		t.closed = true
		if t.outputStopped != nil {
			close(t.outputStopped)
		}
		if t.recovery != nil {
			t.recovery.Stop()
		}
		if t.heartbeatStop != nil {
			close(t.heartbeatStop)
			t.heartbeatStop = nil
		}
		ptmx, dc, pc := t.pty, t.dc, t.pc
		t.mu.Unlock()
		if ptmx != nil {
			_ = ptmx.Close()
		}
		if dc != nil {
			_ = dc.Close()
		}
		if pc != nil {
			_ = pc.Close()
		}
		t.manager.mu.Lock()
		delete(t.manager.terminals, t.id)
		t.manager.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		data, err := json.Marshal(struct {
			Reason string `json:"reason"`
		}{Reason: reason})
		if err == nil {
			_ = t.manager.send(ctx, "terminal.signal", control.TerminalSignal{TerminalID: t.id, Kind: "close", Data: data})
		}
	})
}
func (m *Manager) ActiveIDs() []string {
	m.mu.Lock()
	ids := make([]string, 0, len(m.terminals))
	for id := range m.terminals {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	return ids
}

func (m *Manager) CloseAll() {
	m.mu.Lock()
	all := make([]*session, 0, len(m.terminals))
	for _, terminal := range m.terminals {
		all = append(all, terminal)
	}
	m.mu.Unlock()
	for _, terminal := range all {
		terminal.close("agent_shutdown")
	}
}
