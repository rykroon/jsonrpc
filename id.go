package jsonrpc

import (
	"encoding/json/jsontext"
	"errors"
	"strconv"
)

type integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}

type ID struct {
	id string
}

func (i ID) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteValue([]byte(i.id))
}

func (i *ID) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	v, err := dec.ReadValue()
	if err != nil {
		return err
	}
	switch v.Kind() {
	case jsontext.KindString, jsontext.KindNumber, jsontext.KindNull:
		i.id = string(v)
		return nil
	default:
		return errors.New("not a valid id")
	}
}

func (i ID) IsZero() bool {
	return i.id == ""
}

func StringID(id string) ID {
	b, _ := jsontext.AppendQuote(nil, id)
	return ID{string(b)}
}

func IntID[T integer](id T) ID {
	if id < 0 {
		return ID{strconv.FormatInt(int64(id), 10)}
	}
	return ID{strconv.FormatUint(uint64(id), 10)}
}

func nullID() ID {
	return ID{"null"}
}
