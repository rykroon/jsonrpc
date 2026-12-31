package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
)

type Server struct {
	Handler Handler
}

func (s *Server) Serve(ctx context.Context, r io.Reader, w io.Writer) error {
	dec := jsontext.NewDecoder(r)
	enc := jsontext.NewEncoder(w)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := s.serveMessage(ctx, dec, enc)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *Server) serveMessage(ctx context.Context, dec *jsontext.Decoder, enc *jsontext.Encoder) error {
	elems, batch, err := readMessage(dec)
	if err != nil {
		if _, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
			w := newResponseWriter(enc, nullID(), false)
			w.WriteError(CodeParseError, "Parse error", nil)
		}
		return err
	}
	for _, raw := range elems {
		req, err := parseRequest(raw)
		if err != nil {
			w := newResponseWriter(enc, nullID(), batch)
			if err := w.WriteError(CodeInvalidRequest, "Invalid Request", nil); err != nil {
				return err
			}
			continue
		}
		w := newResponseWriter(enc, req.ID, batch)
		s.Handler.ServeJSONRPC(w, req.WithContext(ctx))
		if err := w.finish(); err != nil {
			return err
		}
	}
	if batch && enc.StackDepth() > 0 {
		return enc.WriteToken(jsontext.EndArray)
	}
	return nil
}
