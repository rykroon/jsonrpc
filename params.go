package jsonrpc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

type Params struct {
	value jsontext.Value
}

func paramsFromValue(v jsontext.Value) (Params, error) {
	switch v.Kind() {
	case jsontext.KindBeginObject, jsontext.KindBeginArray:
		return Params{v}, nil
	default:
		return Params{}, errors.New("params must be an object or an array")
	}
}

func NewParams(in any, opts ...jsontext.Options) (Params, error) {
	b, err := json.Marshal(in, opts...)
	if err != nil {
		return Params{}, err
	}
	return paramsFromValue(jsontext.Value(b))
}

func (p *Params) DecodeInto(out any, opts ...jsontext.Options) error {
	return json.Unmarshal(p.value, out, opts...)
}

func (p Params) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteValue(p.value)
}

func (p *Params) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return nil
}
