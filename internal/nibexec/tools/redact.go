// Package tools adapts r42 host tool implementations to the nib.harness.v2
// runtime.ToolHandler contract and wires task-scoped redaction, quotas, and
// phase visibility.
package tools

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/lonegunmanb/sofa/nib/harness/runtime"
	"github.com/lonegunmanb/sofa/nib/redact"
)

// RedactingToolHandler wraps inner so every result route — the LLM text, the
// handler error string, and the returned Go error — is scrubbed with the task's
// strict redactor. Non-nil errors are wrapped in a redactedError that keeps
// errors.Is matching for context.Canceled and context.DeadlineExceeded without
// exposing the unredacted cause.
func RedactingToolHandler(inner runtime.ToolHandler, redactor *redact.Redactor) runtime.ToolHandler {
	if inner == nil {
		return func(context.Context, runtime.ToolInvocation) (runtime.ToolOutput, error) {
			return runtime.ToolOutput{
				ResultType:   runtime.HostToolResultFailure,
				HandlerError: "tool handler is not configured",
			}, nil
		}
	}
	return func(ctx context.Context, call runtime.ToolInvocation) (runtime.ToolOutput, error) {
		out, err := inner(ctx, call)
		out.TextResultForLLM = scrubStrict(redactor, out.TextResultForLLM)
		out.HandlerError = scrubStrict(redactor, out.HandlerError)
		if err != nil {
			err = &redactedError{message: scrubStrict(redactor, err.Error()), cause: err}
		}
		return out, err
	}
}

func scrubStrict(redactor *redact.Redactor, text string) string {
	if redactor == nil || text == "" {
		return text
	}
	return redactor.ScrubStrict(text)
}

// redactedError preserves only context cancellation matching while hiding the
// original error text. It intentionally does not implement Unwrap so callers
// cannot recover the unredacted cause through errors.As.
type redactedError struct {
	message string
	cause   error
}

func (e *redactedError) Error() string {
	if e == nil {
		return ""
	}
	return e.message
}

func (e *redactedError) Is(target error) bool {
	if e == nil || e.cause == nil || target == nil {
		return false
	}
	switch target {
	case context.Canceled:
		return errors.Is(e.cause, context.Canceled)
	case context.DeadlineExceeded:
		return errors.Is(e.cause, context.DeadlineExceeded)
	default:
		return false
	}
}

// NewRedactingStreamWriter returns a mutex-protected io.WriteCloser that
// strictly scrubs a byte stream while holding back a bounded suffix so secrets
// split across write boundaries (including 8 KiB copy buffers) are still
// replaced. Close flushes the held suffix.
func NewRedactingStreamWriter(dst io.Writer, redactor *redact.Redactor) io.WriteCloser {
	return &redactingStreamWriter{dst: dst, redactor: redactor}
}

type redactingStreamWriter struct {
	mu       sync.Mutex
	dst      io.Writer
	redactor *redact.Redactor
	pending  []byte
	closed   bool
}

func (w *redactingStreamWriter) Write(payload []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errors.New("tools: write to closed redacting stream writer")
	}
	if len(payload) == 0 {
		return 0, nil
	}
	if w.dst == nil {
		return len(payload), nil
	}
	combined := make([]byte, 0, len(w.pending)+len(payload))
	combined = append(combined, w.pending...)
	combined = append(combined, payload...)
	emitted, held := w.redactor.ScrubStrictStreamChunk(combined, redact.MaxStreamHoldbackBytes)
	w.pending = held
	if emitted == "" {
		return len(payload), nil
	}
	if _, err := io.WriteString(w.dst, emitted); err != nil {
		return 0, err
	}
	return len(payload), nil
}

func (w *redactingStreamWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.dst == nil || len(w.pending) == 0 {
		w.pending = nil
		return nil
	}
	tail := scrubStrict(w.redactor, string(w.pending))
	w.pending = nil
	if tail == "" {
		return nil
	}
	_, err := io.WriteString(w.dst, tail)
	return err
}
