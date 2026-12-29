package jsonrpc

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

const Version = "2.0"

// Request is a JSON-RPC 2.0 request, or a notification when ID is zero.
type Request struct {
	jsonrpc string
	method  string
	params  Params
	id      ID
}

func (req Request) JSONRPC() string {
	return req.jsonrpc
}

func (req Request) Method() string {
	return req.method
}

func (req Request) Params() Params {
	return req.params
}

func (req Request) ID() ID {
	return req.id
}

func (r Request) IsNotification() bool {
	return r.id.IsZero()
}

// NewRequest assembles a Request; see NewParams, StringID, and IntID.
func NewRequest(method string, params Params, id ID) Request {
	return Request{jsonrpc: Version, method: method, params: params, id: id}
}

// NewNotification assembles a Request without an id.
func NewNotification(method string, params Params) Request {
	return Request{jsonrpc: Version, method: method, params: params}
}

var (
	_ json.MarshalerTo     = Request{}
	_ json.UnmarshalerFrom = (*Request)(nil)
)

// MarshalJSONTo writes the request, omitting zero params and id. The version
// written is always Version.
func (req Request) MarshalJSONTo(enc *jsontext.Encoder) error {
	return json.MarshalEncode(enc, struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  Params `json:"params,omitzero"`
		ID      ID     `json:"id,omitzero"`
	}{Version, req.method, req.params, req.id})
}

// UnmarshalJSONFrom decodes one request object. A non-string method, params
// that are not an object or array, an id that is not a string, number, or
// null, or a duplicate member name is an *InvalidRequestError; malformed JSON
// is a *jsontext.SyntacticError. Unknown members are skipped. A missing method
// or wrong version is left to the MessageHandler. Members read before a failure stay
// set, so the server can still echo the id.
func (req *Request) UnmarshalJSONFrom(d *jsontext.Decoder) error {
	// json/v2 does not zero the destination.
	*req = Request{}

	tok, err := d.ReadToken()
	if err != nil {
		return decodeRequestError(err)
	}
	if tok.Kind() != jsontext.KindBeginObject {
		return invalidRequest("request must be a JSON object")
	}

	for d.PeekKind() != jsontext.KindEndObject {
		tok, err := d.ReadToken()
		if err != nil {
			return decodeRequestError(err)
		}
		// Token.String allocates; the Token itself dies at the next read.
		switch tok.String() {
		case "jsonrpc":
			tok, err := d.ReadToken()
			if err != nil {
				return decodeRequestError(err)
			}
			if tok.Kind() != jsontext.KindString {
				return invalidRequest("jsonrpc must be a string")
			}
			// The MessageHandler judges the version; failing here would discard the id.
			req.jsonrpc = tok.String()

		case "method":
			tok, err := d.ReadToken()
			if err != nil {
				return decodeRequestError(err)
			}
			if tok.Kind() != jsontext.KindString {
				return invalidRequest("method must be a string")
			}
			req.method = tok.String()

		case "params":
			val, err := d.ReadValue()
			if err != nil {
				return decodeRequestError(err)
			}
			p, err := paramsFromValue(val)
			if err != nil {
				// null is present but unstructured; omit params to send none.
				return invalidRequest("params must be an object or array")
			}
			req.params = p

		case "id":
			val, err := d.ReadValue()
			if err != nil {
				return decodeRequestError(err)
			}
			id, err := idFromValue(val)
			if err != nil {
				return invalidRequest("id must be a string, number, or null")
			}
			req.id = id

		default:
			// The spec does not forbid extra members, so they are ignored.
			if err := d.SkipValue(); err != nil {
				return decodeRequestError(err)
			}
		}
	}

	// Consume the closing brace.
	if _, err := d.ReadToken(); err != nil {
		return decodeRequestError(err)
	}
	return nil
}

// decodeRequestError makes a duplicate name an *InvalidRequestError and passes
// anything else, malformed JSON, through.
func decodeRequestError(err error) error {
	if errors.Is(err, jsontext.ErrDuplicateName) {
		return &InvalidRequestError{Err: err}
	}
	return err
}
