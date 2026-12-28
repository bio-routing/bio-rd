package server

import (
	"net"
	"testing"
	"time"

	"github.com/bio-routing/bio-rd/protocols/bgp/packet"
	"github.com/stretchr/testify/assert"
)

func TestOpenConfirmCheckHoldtimerZeroNegotiatedHoldTime(t *testing.T) {
	fsm := newFSM(&peer{
		holdTime: 90 * time.Second,
	})
	conA, conB := net.Pipe()
	defer conA.Close()
	fsm.con = conB
	defer conB.Close()

	received := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 1024)
		n, err := conA.Read(buf)
		if err == nil {
			received <- buf[:n]
		}
		close(received)
	}()

	// Complete OPEN processing with a negotiated Hold Time of zero.
	sent := &openSentState{fsm: fsm}
	state, _ := sent.handleOpenMessage(&packet.BGPOpen{
		Version:       4,
		ASN:           0,
		HoldTime:      0,
		BGPIdentifier: 1,
	})
	assert.IsType(t, &openConfirmState{}, state)
	assert.Equal(t, time.Duration(0), fsm.holdTime)
	assert.Nil(t, fsm.keepaliveTimer)

	// Let the first one-second check run before the peer's initial KEEPALIVE.
	confirm := &openConfirmState{fsm: fsm}
	state, _ = confirm.checkHoldtimer()
	assert.IsType(t, &openConfirmState{}, state, "state must stay openConfirm when Hold Time is zero")
	assert.Equal(t, 0, fsm.connectRetryCounter)

	select {
	case msg, ok := <-received:
		assert.False(t, ok && len(msg) > 0, "no NOTIFICATION may be sent when Hold Time is zero")
	default:
	}
}

func TestOpenConfirmCheckHoldtimerNonZero(t *testing.T) {
	tests := []struct {
		name            string
		holdTime        time.Duration
		lastUpdate      time.Time
		expectedState   interface{}
		expectedRetries int
	}{
		{
			name:            "expired",
			holdTime:        90 * time.Second,
			lastUpdate:      time.Now().Add(-2 * time.Minute),
			expectedState:   &idleState{},
			expectedRetries: 1,
		},
		{
			name:            "not expired",
			holdTime:        90 * time.Second,
			lastUpdate:      time.Now(),
			expectedState:   &openConfirmState{},
			expectedRetries: 0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fsm := newFSM(&peer{})
			conA, conB := net.Pipe()
			defer conA.Close()
			fsm.con = conB
			defer conB.Close()
			fsm.holdTime = test.holdTime
			fsm.lastUpdateOrKeepalive = test.lastUpdate

			go func() {
				buf := make([]byte, 1024)
				for {
					if _, err := conA.Read(buf); err != nil {
						return
					}
				}
			}()

			s := &openConfirmState{fsm: fsm}
			state, _ := s.checkHoldtimer()
			assert.IsType(t, test.expectedState, state)
			assert.Equal(t, test.expectedRetries, fsm.connectRetryCounter)
		})
	}
}
