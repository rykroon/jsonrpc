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
	req   *Request
	wrote bool
}

func newResponseWriter(enc *jsontext.Encoder, req *Request) *responseWriter {
	return &responseWriter{enc: enc, req: req}
}

func (w *responseWriter) WriteResult(in any, opts ...json.Options) error {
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
	return w.writeEnvelope(&Response{Result: b})
}

func (w *responseWriter) WriteError(code int, message string, data any, opts ...json.Options) error {
	if w.wrote {
		return ErrResponseWritten
	}
	if w.req.ID.IsZero() {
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
	return w.writeEnvelope(&Response{Error: e})
}

func (w *responseWriter) writeEnvelope(resp *Response) error {
	resp.JSONRPC = VERSION
	resp.ID = w.req.ID

	b, err := json.Marshal(resp)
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
