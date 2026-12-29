package jsonrpc

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
)

// MessageHandler handles one encoded JSON-RPC message, a request or a batch,
// and returns the reply's bytes, or nil if there is nothing to send. It is the
// server-side mirror of Sender: transports such as jsonrpchttp.Handler hand
// each message they receive to one. *Server implements it, and
// NewMessageHandler makes one from any RequestHandler; wrap one to add
// message-level behaviour such as logging raw traffic.
type MessageHandler interface {
	HandleMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)
}

// MessageHandlerFunc adapts a plain function into a MessageHandler, mirroring
// SenderFunc.
type MessageHandlerFunc func(ctx context.Context, msg jsontext.Value) (jsontext.Value, error)

func (f MessageHandlerFunc) HandleMessage(ctx context.Context, msg jsontext.Value) (jsontext.Value, error) {
	return f(ctx, msg)
}

// messageHandler is the default MessageHandler. It owns decoding, validation,
// and batches, and passes next only valid requests.
type messageHandler struct {
	next RequestHandler
	// maxBatch caps the elements in one batch; 0 means no limit.
	maxBatch int
	// batchMode selects sequential or concurrent batch processing.
	batchMode BatchMode
}

// NewMessageHandler returns a MessageHandler that passes each valid request to
// h, for serving a MethodDispatcher or other RequestHandler without a Server.
// It behaves as Server.HandleMessage does with the default batch settings. An
// error from h is answered as DefaultErrorHandler would; wrap h with
// ErrorHandlerMiddleware to decide otherwise.
func NewMessageHandler(h RequestHandler) MessageHandler {
	return &messageHandler{next: h, maxBatch: DefaultMaxBatchSize}
}

// HandleMessage implements MessageHandler; see Server.HandleMessage.
func (mh *messageHandler) HandleMessage(ctx context.Context, data jsontext.Value) (jsontext.Value, error) {
	if data.Kind() != '[' {
		resp := mh.decodeAndHandle(ctx, data)
		if resp.IsZero() {
			return nil, nil
		}
		return marshalResponse(resp)
	}
	elems, err := mh.splitBatch(data)
	if err != nil {
		// A batch-level failure has no request to blame and no id to echo.
		return marshalResponse(NewErrorResponse(messageError(err), ID{}))
	}
	responses := mh.handleBatch(ctx, elems)
	if len(responses) == 0 {
		return nil, nil // all notifications: no reply at all, not an empty array
	}
	return marshalResponse(responses)
}

// decodeAndHandle decodes one encoded request, a whole message or one batch
// element, and handles it. An invalid request is answered without next. The
// zero Response means no reply.
func (mh *messageHandler) decodeAndHandle(ctx context.Context, data jsontext.Value) Response {
	var req Request
	// Default options: a server's never apply to the envelope.
	err := json.Unmarshal(data, &req)
	if err == nil {
		err = checkRequest(req)
	}
	if err != nil {
		// Answered even without an id, as only a valid request can be a
		// notification. An id read before the failure lets the client correlate.
		return NewErrorResponse(messageError(err), req.ID())
	}

	resp, err := mh.next.HandleRequest(ctx, req)
	if req.IsNotification() {
		return Response{}
	}
	if err == nil {
		err = checkResponse(req, resp)
	}
	if err != nil {
		return NewErrorResponse(DefaultErrorHandler(ctx, req, err), req.ID())
	}
	// Middleware may have changed the id.
	resp.id = req.ID()
	return resp
}

// checkRequest reports a decoded request that is not a valid one.
func checkRequest(req Request) error {
	if req.JSONRPC() != Version {
		return invalidRequest(`jsonrpc must be "2.0"`)
	}
	if req.Method() == "" {
		return invalidRequest("missing method")
	}
	return nil
}

// checkResponse reports a response that could not be marshaled, which only
// middleware or a hand-written RequestHandler can produce.
func checkResponse(req Request, resp Response) error {
	if resp.IsZero() {
		return fmt.Errorf("jsonrpc: method %q returned no response", req.Method())
	}
	if len(resp.result) > 0 && !resp.result.IsValid() {
		return fmt.Errorf("jsonrpc: method %q returned a result that is not valid JSON", req.Method())
	}
	return nil
}

// messageError gives the Error for a message that is not a valid request: Invalid
// Request for an *InvalidRequestError, otherwise a Parse error.
func messageError(err error) Error {
	if ire, ok := errors.AsType[*InvalidRequestError](err); ok {
		return NewError(CodeInvalidRequest, ire.Err.Error())
	}
	// Drop json/v2's *SemanticError framing; the client wants the cause.
	if se, ok := errors.AsType[*json.SemanticError](err); ok && se.Err != nil {
		err = se.Err
	}
	return NewError(CodeParseError, err.Error())
}

// marshalResponse returns no bytes on failure rather than a partial buffer.
func marshalResponse(v any) (jsontext.Value, error) {
	out, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return out, nil
}
