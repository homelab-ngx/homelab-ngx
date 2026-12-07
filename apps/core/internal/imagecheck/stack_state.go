package imagecheck

import (
	"encoding/json"
	"fmt"
	"time"
)

// stackState is the subset of GET /api/stacks/{name} that imagecheck reads.
// Older releases may return different JSON shapes for fields imagecheck does
// not use (such as integer manifest.version before 1.0), so decoding into the
// full stacks.Stack fails across releases.
type stackState struct {
	Running     bool              `json:"running"`
	Generation  int               `json:"generation"`
	Generations []stackGeneration `json:"generations"`
	Operation   *stackOperation   `json:"operation"`
}

type stackGeneration struct {
	ID  int    `json:"id"`
	Rev string `json:"rev"`
}

type stackOperation struct {
	FinishedAt *time.Time `json:"finished_at"`
	Error      string     `json:"error"`
}

type stackDecodeError struct {
	err error
}

func (e *stackDecodeError) Error() string { return fmt.Sprintf("decode stack state: %v", e.err) }
func (e *stackDecodeError) Unwrap() error { return e.err }

func decodeStackState(b []byte) (stackState, error) {
	var st stackState
	if err := json.Unmarshal(b, &st); err != nil {
		return stackState{}, &stackDecodeError{err: err}
	}
	return st, nil
}
