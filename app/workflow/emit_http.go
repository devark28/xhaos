package workflow

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/devark28/xhaos/app/apperr"
)

// CustomPath is where scripts emit custom events: POST
// /xhaos/events/custom/<name>, the JSON body is `data`. It sits behind the
// same sign-in as the rest of /xhaos/ (no public route): the caller is the
// signed-in workspace.
const CustomPath = "/xhaos/events/custom/"

// CustomHandler serves CustomPath. wsOf says which workspace a request
// belongs to (the session's). `?project=<name>` names the project it is
// emitted for.
func (e *Engine) CustomHandler(wsOf func(*http.Request) string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, CustomPath)
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			replyJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST the data as JSON to " + CustomPath + "<name>"})
			return
		}
		ws := wsOf(r)
		if ws == "" {
			replyJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in first"})
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, MaxEmitBytes+1))
		if err != nil || len(raw) > MaxEmitBytes {
			replyJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": fmt.Sprintf("a payload is at most %d KB", MaxEmitBytes>>10)})
			return
		}
		var data any
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &data); err != nil {
				replyJSON(w, http.StatusBadRequest, map[string]string{"error": "the body must be JSON"})
				return
			}
		}
		res, err := e.EmitCustom(EmitRequest{WorkspaceID: ws, Name: name, Data: data, Project: r.URL.Query().Get("project"), By: Emitter{Kind: ByHTTP}})
		if err != nil {
			replyJSON(w, statusOf(err), map[string]string{"error": err.Error()})
			return
		}
		replyJSON(w, http.StatusCreated, res)
	})
}

func replyJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// statusOf maps an error of the emit path to an HTTP status.
func statusOf(err error) int {
	switch {
	case errors.Is(err, ErrTooMany):
		return http.StatusTooManyRequests
	case errors.Is(err, apperr.NotFound):
		return http.StatusNotFound
	case errors.Is(err, apperr.Invalid):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}
