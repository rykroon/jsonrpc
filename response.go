package jsonrpc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
)

type Response struct {
	JSONRPC string         `json:"jsonrpc"`
	Result  jsontext.Value `json:"result,omitzero"`
	Error   *Error         `json:"error,omitzero"`
	ID      ID             `json:"id"`
}

type ResponseWriter interface {
	WriteResult(any, ...json.Options) error
	WriteError(int, string, any, ...json.Options) error
}

type responseWriter struct {
	enc   *jsontext.Encoder
	id    ID
	batch bool
	wrote bool
}

func newResponseWriter(enc *jsontext.Encoder, id ID, batch bool) *responseWriter {
	return &responseWriter{enc: enc, id: id, batch: batch}
}

func (w *responseWriter) WriteResult(in any, opts ...json.Options) error {
	if w.wrote {
		return ErrResponseWritten
	}
	if w.id.IsZero() {
		w.wrote = true
		return nil
	}
	b, err := json.Marshal(in, opts...)
	if err != nil {
		return err
	}
	return w.writeResponse(Response{Result: b})
}

func (w *responseWriter) WriteError(code int, message string, data any, opts ...json.Options) error {
	if w.wrote {
		return ErrResponseWritten
	}
	if w.id.IsZero() {
		w.wrote = true
		return nil
	}
	e := &Error{Code: code, Message: message}
	if data != nil {
		b, err := json.Marshal(data, opts...)
		if err != nil {
			return err
		}
		e.Data = b
	}
	return w.writeResponse(Response{Error: e})
}

func (w *responseWriter) writeResponse(resp Response) error {
	resp.JSONRPC = VERSION
	resp.ID = w.id

	b, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	w.wrote = true
	if w.batch && w.enc.StackDepth() == 0 {
		if err := w.enc.WriteToken(jsontext.BeginArray); err != nil {
			return err
		}
	}
	return w.enc.WriteValue(b)
}

func (w *responseWriter) finish() error {
	if w.wrote {
		return nil
	}
	return w.WriteError(CodeInternalError, "Internal error", nil)
}
