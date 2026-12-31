package jsonrpc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

const VERSION = "2.0"

type Request struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  Params `json:"params,omitzero"`
	ID      ID     `json:"id,omitzero"`
}

func NewRequest(method string, params any, id ID, opts ...json.Options) (*Request, error) {
	var p Params
	var err error
	if params != nil {
		p, err = NewParams(params, opts...)
		if err != nil {
			return nil, err
		}
	}
	return &Request{JSONRPC: VERSION, Method: method, Params: p, ID: id}, nil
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
