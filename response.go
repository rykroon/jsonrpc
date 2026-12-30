package jsonrpc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
)

type ResponseWriter interface {
	WriteResult(any, ...jsontext.Options) error
	WriteError(int, string, any, ...jsontext.Options) error
}

type responseWriter struct {
	enc *jsontext.Encoder
	req *Request

	wroteVersion bool
	wroteID      bool

	wroteResult bool
	wroteError  bool
}

func NewResponseWriter(w io.Writer, opts ...jsontext.Options) ResponseWriter {
	// write version?
	// Should probably be associated with a Request
	return &responseWriter{enc: jsontext.NewEncoder(w, opts...)}
}

func (w *responseWriter) WriteVersion(version string) error {
	return w.writeKeyAndToken("jsonrpc", jsontext.String(version))
}

func (w *responseWriter) WriteStringID(id string) error {
	return w.writeKeyAndToken("id", jsontext.String(id))
}

func (w *responseWriter) WriteIntID(id int64) error {
	return w.writeKeyAndToken("id", jsontext.Int(id))
}

func (w *responseWriter) WriteUintID(id uint64) error {
	return w.writeKeyAndToken("id", jsontext.Uint(id))
}

func (w *responseWriter) WriteResult(in any, opts ...jsontext.Options) error {
	result, err := json.Marshal(in, opts...)
	if err != nil {
		return err
	}
	return w.writeKeyAndValue("result", result)
}

func (w *responseWriter) WriteError(code int, msg string, data any, opts ...json.Options) error {
	dataBytes, err := json.Marshal(data, opts...)
	if err != nil {
		return err
	}
	errBytes, err := json.Marshal(struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    jsontext.Value `json:"data,omitempty"`
	}{
		Code:    code,
		Message: msg,
		Data:    dataBytes,
	}, opts...)
	if err != nil {
		return err
	}
	return w.writeKeyAndValue("error", errBytes)
}

func (w *responseWriter) writeKeyAndToken(key string, t jsontext.Token) error {
	if err := w.enc.WriteToken(jsontext.String(key)); err != nil {
		return err
	}
	if err := w.enc.WriteToken(t); err != nil {
		return err
	}
	return nil
}

func (w *responseWriter) writeKeyAndValue(key string, v jsontext.Value) error {
	if err := w.enc.WriteToken(jsontext.String(key)); err != nil {
		return err
	}
	if err := w.enc.WriteValue(v); err != nil {
		return err
	}
	return nil
}

type Response struct {
	JSONRPC string
	ID      jsontext.Value
	Result  jsontext.Value
	Error   jsontext.Value // ??
}
