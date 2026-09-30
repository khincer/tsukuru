package commands

import "testing"

func TestLegalEdges(t *testing.T) {
	legal := [][2]State{
		{Requested, Accepted}, {Requested, Rejected}, {Accepted, Dispatched},
		{Dispatched, Acknowledged}, {Dispatched, Failed}, {Dispatched, Rejected}, {Acknowledged, Executing},
		{Acknowledged, Failed}, {Executing, Succeeded}, {Executing, Failed},
	}
	for _, e := range legal {
		if !Can(e[0], e[1]) {
			t.Errorf("%s -> %s should be legal", e[0], e[1])
		}
	}
}

func TestIllegalJump(t *testing.T) {
	if Can(Requested, Succeeded) {
		t.Fatal("REQUESTED -> SUCCEEDED must be refused")
	}
}

func TestAcknowledgedCannotSkip(t *testing.T) {
	for _, to := range []State{Rejected, Succeeded} {
		if Can(Acknowledged, to) {
			t.Errorf("ACKNOWLEDGED -> %s must stay refused", to)
		}
	}
}

func TestTerminalIsFinal(t *testing.T) {
	all := []State{Requested, Accepted, Rejected, Dispatched, Acknowledged, Executing, Succeeded, Failed, Cancelled}
	for _, term := range []State{Succeeded, Rejected, Cancelled, Failed} {
		for _, to := range all {
			if Can(term, to) {
				t.Errorf("%s -> %s must be refused", term, to)
			}
		}
	}
}

func TestCancelFromNonTerminal(t *testing.T) {
	for _, from := range []State{Requested, Accepted, Dispatched, Acknowledged, Executing} {
		if !Can(from, Cancelled) {
			t.Errorf("%s -> CANCELLED should be legal", from)
		}
	}
}
