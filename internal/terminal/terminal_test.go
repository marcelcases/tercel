package terminal

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestCloseReasonAcceptsLeaseExpiry(t *testing.T) {
	if reason := closeReason(json.RawMessage(`{"reason":"lease_expired"}`)); reason != "lease_expired" {
		t.Fatalf("reason = %q", reason)
	}
	if reason := closeReason(json.RawMessage(`{"reason":""}`)); reason != "browser_closed" {
		t.Fatalf("empty reason = %q", reason)
	}
}

func TestHeartbeatFrameDoesNotCloseTerminal(t *testing.T) {
	terminal := &session{}
	terminal.message(webrtc.DataChannelMessage{Data: []byte{heartbeatFrame}})
	if terminal.closed {
		t.Fatal("heartbeat frame closed terminal")
	}
}

func TestOutputBackpressure(t *testing.T) {
	var amount atomic.Uint64
	ready, stopped := make(chan struct{}, 1), make(chan struct{})
	if !waitForOutput(amount.Load, ready, stopped) {
		t.Fatal("an empty queue should not delay output")
	}
	amount.Store(outputHighWater)
	waiting := make(chan struct{})
	result := make(chan bool, 1)
	go func() {
		calls := 0
		result <- waitForOutput(func() uint64 {
			value := amount.Load()
			calls++
			if calls == 2 {
				close(waiting)
			}
			return value
		}, ready, stopped)
	}()
	<-waiting
	select {
	case <-result:
		t.Fatal("a full queue should pause output")
	default:
	}
	amount.Store(outputLowWater)
	ready <- struct{}{}
	select {
	case resumed := <-result:
		if !resumed {
			t.Fatal("draining below the low watermark should resume output")
		}
	case <-time.After(time.Second):
		t.Fatal("output did not resume")
	}
	amount.Store(outputHighWater)
	close(stopped)
	if waitForOutput(amount.Load, ready, stopped) {
		t.Fatal("teardown should unblock and stop output")
	}
}

func TestTerminalEnvironmentSetsTerminalCapabilities(t *testing.T) {
	environment := terminalEnvironment([]string{"PATH=/usr/bin", "TERM=dumb", "COLORTERM=none", "TERM_PROGRAM=other"})
	want := map[string]bool{"PATH=/usr/bin": true, "TERM=xterm-ghostty": true, "COLORTERM=truecolor": true, "TERM_PROGRAM=tercel": true}
	if len(environment) != len(want) {
		t.Fatalf("environment = %#v", environment)
	}
	for _, variable := range environment {
		if !want[variable] {
			t.Fatalf("unexpected variable %q in %#v", variable, environment)
		}
	}
}
