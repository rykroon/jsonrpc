package jsonrpc

import "encoding/json/jsontext"

type ID interface {
	closedInterface()
	MarshalJSONTo(*jsontext.Encoder) error
}

type tokenID struct {
	token jsontext.Token
}

func (id *tokenID) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteToken(id.token)
}

func (id *tokenID) closedInterface() {}

func StringID(id string) ID {
	return &tokenID{jsontext.String(id)}
}

func IntID(id int64) ID {
	return &tokenID{jsontext.Int(id)}
}

func UintID(id uint64) ID {
	return &tokenID{jsontext.Uint(id)}
}

type valueID struct {
	value jsontext.Value
}

func (id *valueID) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteValue(id.value)
}

func (id *valueID) closedInterface() {}
