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

func NewParams(in any, opts ...json.Options) (Params, error) {
	if in == nil {
		return Params{}, nil
	}
	b, err := json.Marshal(in, opts...)
	if err != nil {
		return Params{}, err
	}
	return paramsFromValue(jsontext.Value(b))
}

func (p Params) IsZero() bool {
	return len(p.value) == 0
}

func (p Params) DecodeInto(out any, opts ...json.Options) error {
	if p.IsZero() {
		return nil
	}
	return json.Unmarshal(p.value, out, opts...)
}

func (p Params) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteValue(p.value)
}

func (p *Params) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	v, err := dec.ReadValue()
	if err != nil {
		return err
	}
	*p, err = paramsFromValue(v.Clone())
	return err
}
