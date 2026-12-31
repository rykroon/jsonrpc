package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

const VERSION = "2.0"

type Request struct {
	ctx     context.Context
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  Params `json:"params,omitzero"`
	ID      ID     `json:"id,omitzero"`
}

func NewRequest(method string, params any, id ID, opts ...json.Options) (*Request, error) {
	p, err := NewParams(params, opts...)
	if err != nil {
		return nil, err
	}
	return &Request{JSONRPC: VERSION, Method: method, Params: p, ID: id}, nil
}

func (r *Request) IsNotification() bool {
	return r.ID.IsZero()
}

func (r *Request) Context() context.Context {
	if r.ctx == nil {
		return context.Background()
	}
	return r.ctx
}

func (r *Request) WithContext(ctx context.Context) *Request {
	r2 := *r
	r2.ctx = ctx
	return &r2
}

func readMessage(dec *jsontext.Decoder) (elems []jsontext.Value, batch bool, err error) {
	v, err := dec.ReadValue()
	if err != nil {
		return nil, false, err
	}
	if v.Kind() == jsontext.KindBeginArray {
		if err := json.Unmarshal(v, &elems); err != nil {
			return nil, false, err
		}
		if len(elems) > 0 {
			return elems, true, nil
		}
	}
	return []jsontext.Value{v}, false, nil
}

func parseRequest(v jsontext.Value) (*Request, error) {
	req := &Request{}
	if err := json.Unmarshal(v, req); err != nil {
		return nil, err
	}
	if req.JSONRPC != VERSION {
		return nil, errors.New("invalid jsonrpc version")
	}
	if req.Method == "" {
		return nil, errors.New("missing method")
	}
	return req, nil
}
