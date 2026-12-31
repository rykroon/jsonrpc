package jsonrpc

import (
	"encoding/json/jsontext"
	"strconv"
)

type ID struct {
	id string
}

func (i ID) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteValue([]byte(i.id))
}

func (i ID) IsZero() bool {
	return i.id == ""
}

func StringID(id string) ID {
	b, _ := jsontext.AppendQuote(nil, []byte(id))
	return ID{string(b)}
}

func IntID(id int) ID {
	return ID{strconv.Itoa(id)}
}

func nullID() ID {
	return ID{"null"}
}
