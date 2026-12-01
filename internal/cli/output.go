package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
	"github.com/andrew-codes/backroom/internal/image"
)

// Exit codes returned by Execute.
const (
	ExitOK             = 0
	ExitError          = 1
	ExitNotImplemented = 2
)

// Error codes reported in JSON error output.
const (
	codeError          = "error"
	codeNotImplemented = "not_implemented"
	codeNotSupported   = "not_supported"
	codeInvalidConfig  = "invalid_config"
	codeNotFound       = "not_found"
	codeExists         = "exists"
	codeRunning        = "running"
	codePaused         = "paused"
	codeSaved          = "saved"
	codeSavedStale     = "saved_stale"
)

// exitError carries a process exit code that is not a backroom failure, such
// as the exit status of a command run by exec. Execute returns the code
// without printing anything.
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// errorBody is the shape written to stderr when --output json or toon is set.
type errorBody struct {
	Error struct {
		Code    string   `json:"code"`
		Message string   `json:"message"`
		Details []string `json:"details,omitempty"`
	} `json:"error"`
}

// classify maps an error to its machine-readable code, details and exit code.
func classify(err error) (code string, details []string, exit int) {
	var ve *config.ValidationError
	switch {
	case errors.Is(err, backend.ErrNotImplemented):
		return codeNotImplemented, nil, ExitNotImplemented
	case errors.Is(err, backend.ErrNotSupported):
		return codeNotSupported, nil, ExitError
	case errors.Is(err, backend.ErrNotFound), errors.Is(err, backend.ErrSnapshotNotFound), errors.Is(err, image.ErrNotFound):
		return codeNotFound, nil, ExitError
	case errors.Is(err, backend.ErrExists), errors.Is(err, backend.ErrSnapshotExists):
		return codeExists, nil, ExitError
	case errors.Is(err, backend.ErrRunning):
		return codeRunning, nil, ExitError
	case errors.Is(err, backend.ErrPaused):
		return codePaused, nil, ExitError
	case errors.Is(err, backend.ErrSavedStale):
		return codeSavedStale, nil, ExitError
	case errors.Is(err, backend.ErrSaved):
		return codeSaved, nil, ExitError
	case errors.As(err, &ve):
		return codeInvalidConfig, ve.Problems, ExitError
	default:
		return codeError, nil, ExitError
	}
}

func writeError(w io.Writer, format string, err error) int {
	code, details, exit := classify(err)
	if format == formatJSON || format == formatTOON {
		var b errorBody
		b.Error.Code = code
		b.Error.Message = err.Error()
		b.Error.Details = details
		if format == formatTOON {
			_ = writeOut(w, format, b)
		} else {
			_ = json.NewEncoder(w).Encode(b)
		}
		return exit
	}
	_, _ = fmt.Fprintf(w, "error: %v\n", err)
	return exit
}

// writeOut writes v in the structured format: toon or, otherwise, json.
func writeOut(w io.Writer, format string, v any) error {
	if format == formatTOON {
		return writeTOON(w, v)
	}
	return writeJSON(w, v)
}

// writeJSON writes v as one indented JSON document.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
