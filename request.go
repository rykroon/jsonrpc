package jsonrpc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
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

type requestReader struct {
	dec *jsontext.Decoder
}

func (r *requestReader) ReadRequest() (*Request, error) {
	return nil, nil
}

func ReadRequests(reader io.Reader) ([]*Request, error) {
	dec := jsontext.NewDecoder(reader)
	switch dec.PeekKind() {
	case jsontext.KindBeginObject:
		req, err := readRequest(dec)
		if err != nil {
			return nil, err
		}
		return append(make([]*Request, 1), req), nil

	case jsontext.KindBeginArray:
		return readBatchedRequests(dec)
	default:
		return nil, errors.New("not a valid jsonrpc message")
	}
}

func readRequest(dec *jsontext.Decoder) (*Request, error) {
	return nil, nil
}

func readBatchedRequests(dec *jsontext.Decoder) ([]*Request, error) {
	return nil, nil
}
