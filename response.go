package jsonrpc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

type ResponseWriter interface {
	WriteResult(any, ...jsontext.Options) error
	WriteError(int, string, any, ...jsontext.Options) error
}

type responseWriter struct {
	enc   *jsontext.Encoder
	req   *Request
	wrote bool
}

var ErrResponseWritten = errors.New("jsonrpc: response already written")

func newResponseWriter(enc *jsontext.Encoder, req *Request) *responseWriter {
	return &responseWriter{enc: enc, req: req}
}

func (w *responseWriter) WriteResult(in any, opts ...jsontext.Options) error {
	if w.wrote {
		return ErrResponseWritten
	}
	if w.req.ID.IsZero() {
		w.wrote = true
		return nil
	}
	b, err := json.Marshal(in, opts...)
	if err != nil {
		return err
	}
	return w.writeEnvelope(respEnvelope{
		Result: b,
	})
}

func (w *responseWriter) WriteError(code int, message string, data any, opts ...json.Options) error {
	if w.wrote {
		return ErrResponseWritten
	}
	if w.req.ID.IsZero() {
		w.wrote = true
		return nil
	}
	e := &rpcError{Code: code, Message: message}
	if data != nil {
		b, err := json.Marshal(data, opts...)
		if err != nil {
			return err
		}
		e.Data = b
	}
	return w.writeEnvelope(respEnvelope{Error: e})
}

type respEnvelope struct {
	JSONRPC string         `json:"jsonrpc"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *rpcError      `json:"error,omitzero"`
	ID      ID             `json:"id"`
}

type rpcError struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    jsontext.Value `json:"data,omitzero"`
}

func (w *responseWriter) writeEnvelope(env respEnvelope) error {
	env.JSONRPC = VERSION
	env.ID = w.req.ID

	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	w.wrote = true
	return w.enc.WriteValue(b)
}

func (w *responseWriter) finish() error {
	if w.wrote {
		return nil
	}
	return w.WriteError(CodeInternalError, "Internal error", nil)
}

type Response struct {
	JSONRPC string
	ID      jsontext.Value
	Result  jsontext.Value
	Error   jsontext.Value // ??
}
