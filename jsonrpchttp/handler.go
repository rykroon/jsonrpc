// Package jsonrpchttp provides HTTP adapters for the jsonrpc package: Handler
// serves a jsonrpc.MessageHandler, such as a *jsonrpc.Server, and Sender POSTs
// each message to a URL. JSON-RPC errors, parse errors included, are returned
// with HTTP 200; notifications get 204 No Content. For HTTP-level parse
// failures, write a handler that decodes the jsonrpc.Request itself and calls
// (*jsonrpc.Server).HandleRequest.
package jsonrpchttp

import (
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/rykroon/jsonrpc"
)

// Handler adapts a jsonrpc.MessageHandler to an http.Handler, accepting JSON-RPC
// messages as POST bodies and writing responses as JSON.
type Handler struct {
	// Server serves each message, typically a *jsonrpc.Server. Required.
	Server jsonrpc.MessageHandler

	// MaxBodyBytes caps the request body size. Zero means no limit.
	MaxBodyBytes int64
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Compare the media type only, ignoring parameters and case, so
	// "application/json; charset=utf-8" is accepted. A missing or unparseable
	// Content-Type is rejected.
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		http.Error(w, "unsupported media type", http.StatusUnsupportedMediaType)
		return
	}

	body := r.Body
	if h.MaxBodyBytes > 0 {
		body = http.MaxBytesReader(w, body, h.MaxBodyBytes)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}

	out, err := h.Server.HandleMessage(r.Context(), data)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if out == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}
