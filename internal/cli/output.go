package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/andrew-codes/backroom/internal/backend"
	"github.com/andrew-codes/backroom/internal/config"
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
	codeInvalidConfig  = "invalid_config"
)

// errorBody is the JSON shape written to stderr when --output json is set.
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
	case errors.As(err, &ve):
		return codeInvalidConfig, ve.Problems, ExitError
	default:
		return codeError, nil, ExitError
	}
}

func writeError(w io.Writer, format string, err error) int {
	code, details, exit := classify(err)
	if format == formatJSON {
		var b errorBody
		b.Error.Code = code
		b.Error.Message = err.Error()
		b.Error.Details = details
		_ = json.NewEncoder(w).Encode(b)
		return exit
	}
	_, _ = fmt.Fprintf(w, "error: %v\n", err)
	return exit
}

// writeJSON writes v as one indented JSON document.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
