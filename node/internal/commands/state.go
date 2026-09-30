// Package commands holds the command state machine and the Service that drives it.
package commands

type State string

const (
	Requested    State = "REQUESTED"
	Accepted     State = "ACCEPTED"
	Rejected     State = "REJECTED"
	Dispatched   State = "DISPATCHED"
	Acknowledged State = "ACKNOWLEDGED"
	Executing    State = "EXECUTING"
	Succeeded    State = "SUCCEEDED"
	Failed       State = "FAILED"
	Cancelled    State = "CANCELLED"
)

// edges lists legal transitions; terminal states have no entry.
var edges = map[State][]State{
	Requested:    {Accepted, Rejected, Cancelled},
	Accepted:     {Dispatched, Cancelled},
	Dispatched:   {Acknowledged, Rejected, Failed, Cancelled},
	Acknowledged: {Executing, Failed, Cancelled},
	Executing:    {Succeeded, Failed, Cancelled},
}

// Can reports whether from -> to is a legal transition.
func Can(from, to State) bool {
	for _, t := range edges[from] {
		if t == to {
			return true
		}
	}
	return false
}
