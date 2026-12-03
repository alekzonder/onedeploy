package server

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/alekzonder/onedeploy/internal/api"
)

// httpError is an answer that is not a success, with a message meant for
// the caller.
type httpError struct {
	status  int
	message string
	number  int    // a rejected release's number; 0 otherwise
	reason  string // api.Error.Reason
}

func (e *httpError) Error() string { return e.message }

func errorf(status int, format string, args ...any) error {
	return &httpError{status: status, message: fmt.Sprintf(format, args...)}
}

// errInternal answers an error whose detail stays in the log.
var errInternal = &httpError{status: http.StatusInternalServerError, message: "internal error; see the log of the master"}

// writeJSON writes v as the body of an answer.
func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		data = []byte(`{"error":"internal error; see the log of the master"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(data, '\n'))
}

func writeError(w http.ResponseWriter, e *httpError) {
	writeJSON(w, e.status, api.Error{Error: e.message, Number: e.number, Reason: e.reason})
}
