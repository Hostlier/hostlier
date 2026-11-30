// Package workflowkit authors private Go workflows executed by the Hostlier controller.
package workflowkit

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// MaxMessageBytes bounds inputs, results and each acknowledged checkpoint.
const MaxMessageBytes = 128 * 1024

// Message is the version-one private, sequential worker protocol.
type Message struct {
	Kind       string          `json:"kind"`
	ID         string          `json:"id,omitempty"`
	Name       string          `json:"name,omitempty"`
	Version    string          `json:"version,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	ResumeSafe bool            `json:"resumeSafe,omitempty"`
}

// Reply contains either recorded output or permission to execute an activity.
type Reply struct {
	Action     string          `json:"action"`
	RunID      string          `json:"runId,omitempty"`
	Execution  string          `json:"execution,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
	Attempt    int             `json:"attempt,omitempty"`
	Error      string          `json:"error,omitempty"`
}

// Wire transports one bounded JSON document per line without retaining a transcript.
type Wire struct {
	input  *bufio.Scanner
	output io.Writer
}

// NewWire creates an unbuffered writer so replies acknowledge committed state promptly.
func NewWire(input io.Reader, output io.Writer) *Wire {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), MaxMessageBytes+1)
	return &Wire{input: scanner, output: output}
}

// Read rejects oversized, malformed and concatenated protocol documents.
func (w *Wire) Read(value any) error {
	// EOF and transport failure never imply that an activity did not run.
	if !w.input.Scan() {
		// Preserve a bounded-frame failure rather than treating it as clean EOF.
		if err := w.input.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	decoder := json.NewDecoder(bytes.NewReader(w.input.Bytes()))
	decoder.DisallowUnknownFields()
	// Exactly one object must occupy each protocol line.
	if err := decoder.Decode(value); err != nil {
		return err
	}
	// Trailing documents must not smuggle another command into the same frame.
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid workflow frame")
	}
	return nil
}

// Write checks the complete encoded size before sending any bytes.
func (w *Wire) Write(value any) error {
	data, err := json.Marshal(value)
	// Leave room for the newline within the scanner's frame bound.
	if err != nil || len(data) >= MaxMessageBytes {
		return errors.New("workflow message exceeds limit or is not JSON")
	}
	n, err := w.output.Write(append(data, '\n'))
	// A truncated acknowledgement cannot authorize the worker's next effect.
	if err == nil && n != len(data)+1 {
		return io.ErrShortWrite
	}
	return err
}
