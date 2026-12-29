// Package jsonrpc implements JSON-RPC 2.0 with a small, transport-agnostic API.
//
// The package has three parts: the message types both sides share, a Client
// for calling methods, and a Server for implementing them. Transports live in
// subpackages such as jsonrpchttp.
//
// # Messages
//
// Request, Response, Params, ID, and Error are immutable values, so neither
// side can alter what the other sent.
//
// Response holds one of two shapes: exactly one of Result and Error is set,
// and ID is always present. NewSuccessResponse and NewErrorResponse normalize
// an empty result or id to JSON null. The zero Response means no response:
// Client.Send returns it for a notification, and IsZero detects it.
//
// Response.Result and Error.Data are jsontext.Value because the spec leaves
// their types open; both return copies, so the bytes a Response or Error holds
// cannot be altered.
//
// The two fields the spec does constrain have their own types. Params holds
// an object or array, or is zero when absent; NewParams enforces the shape,
// and Params.Bytes, like Result and Data, returns a copy. ID holds a string,
// number, or null as its JSON encoding, so ids compare with == and work as map
// keys; StringID and IntID cannot fail. IsNotification reports whether the
// request's ID is zero.
//
// Error is the error object as data, and does not implement error. Error.Err
// wraps it in an error, and FromError recovers it through any %w wrapping, on
// either side of the wire.
//
// # Wire format
//
// Request and Response carry their own wire forms in UnmarshalJSONFrom and
// MarshalJSONTo, so every json.Unmarshal or json.Marshal of them, under v1 or
// v2, gets the spec's checks.
//
// The decode enforces what the spec requires and no more: members the spec
// does not define are ignored, in the envelope and inside params alike.
// Duplicate member names anywhere are an invalid request under json/v2's
// defaults, which the Server uses; encoding/json v1 accepts them. Per the spec
// params must be structured when present, so "params":null is rejected; a
// request with no parameters omits the member, as NewParams(nil) does.
// NewParams holds the sending side to the same rule, so a request the far end
// would reject is not built in the first place.
//
// Unmarshaling into a Request reports valid JSON that is not a valid request as
// an *InvalidRequestError, and malformed JSON as a *jsontext.SyntacticError.
//
// Unmarshal refuses a response holding both result and error, or neither. The
// response encode writes the canonical object (version, result or error, id)
// and refuses the zero Response, which holds neither.
//
// # Client
//
// Client wraps a Sender, which moves one encoded message over some transport
// and returns the reply's bytes: Server.Sender in-process, jsonrpchttp over
// HTTP, or your own. The Client encodes every request and decodes and checks
// every reply, so a transport never touches the envelope.
//
//   - Client.Call marshals params, sends, and decodes the result.
//   - Client.Notify sends a notification and expects no response.
//   - Client.Send sends a Request you built with NewRequest or
//     NewNotification, for full control, and returns the Response as is.
//   - Client.SendBatch sends several such Requests as one batch.
//
// A RequestBatch collects Requests with AddRequest and is passed as
// c.SendBatch(ctx, b...); the ids are yours to choose, and SendBatch refuses
// duplicates. The reply is a ResponseBatch: Get finds a Response by id, and
// DecodeResult decodes one as Call would, reporting a missing response or a
// server error. A batch the server rejects as a whole, such as one over its
// size limit, comes back as an error that FromError recovers.
//
// Client.SetIDGenerator replaces the default counter that numbers Call's
// requests. Like SetOptions, it must be called before Call or Notify.
//
// # Client errors
//
// Call returns a server-reported error as an error that FromError recovers the
// Error from. A reply that is valid JSON but not a valid response to the call
// (not a response object, no response at all, or another request's id) wraps
// ErrInvalidResponse; match it with errors.Is. Malformed JSON stays a
// *jsontext.SyntacticError, and anything else is the transport's own error.
//
// # Client options
//
// Client.SetOptions installs one json.Options for the params Client.Call and
// Client.Notify marshal and the result Call decodes. It mirrors
// Server.SetOptions, so a wire form a server installs is one a client can
// speak. It must be called before either, and Client.Send is outside it: the
// Request is already built, and the envelope's form is fixed by the spec, so
// the Client encodes and decodes it its own way and ignores the options.
//
// # Server
//
// The server has three layers, each usable without the ones outside it:
//
//   - MessageHandler turns an encoded message, batches included, into validated
//     Requests and encodes the replies. NewMessageHandler makes the default one.
//   - RequestHandler returns the Response to one Request. Middleware wraps it,
//     and MethodDispatcher is the innermost one, looking methods up by name.
//   - Handler, func(context.Context, P) (R, error), is the method itself.
//
// Server combines them. A message passes through its MessageHandler, then the
// ErrorHandler, the middleware given to Server.Use, the MethodDispatcher, and the
// Handler:
//
//   - Server.Register installs a Handler under a method name. For raw JSON, P can
//     be Params and R jsontext.Value.
//   - Server.HandleMessage serves raw bytes and turns every failure into an error
//     response. Transports call this.
//   - Server.HandleRequest runs one decoded Request through everything inside the
//     message layer, for callers that decode requests themselves.
//
// A Handler that needs more than its params gets the whole Request from
// RequestFromContext.
//
// Without middleware or configuration, a MethodDispatcher is enough:
//
//	md := jsonrpc.MethodDispatcher{}
//	md.Register("add", add)
//	h := jsonrpc.NewMessageHandler(md)
//
// MessageHandler is the server-side mirror of Sender. Transports such as
// jsonrpchttp.Handler take one, so a Server can be wrapped with message-level
// behaviour, such as logging raw traffic, before it is mounted;
// MessageHandlerFunc adapts a function.
//
// Params must be structured when present, so P is a struct or slice, never a
// scalar. Omitted params yield the zero P without consulting any unmarshaler.
//
// The decode owns structural failure only: params that do not fit P are
// a *ParamsError, sent as Invalid params by default. Params.Decode, Map, and
// Slice return the same error, so a handler can return it as is. Whether the
// values are acceptable is the Handler's judgment, so validation lives there,
// not in middleware that decodes twice.
//
// # Server middleware
//
// Middleware, func(RequestHandler) RequestHandler, is installed with Server.Use
// and wraps every method. A RequestHandler takes the whole Request and returns a
// Response, so middleware can tell methods, ids, and notifications apart; check
// Request.Method to act on some methods only. RequestHandlerFunc adapts a
// function. Middleware can pass values to handlers through the context.
//
// Middleware wraps the method lookup: it runs for unknown methods too, seeing
// the Method not found error, and can reroute a call by passing next a Request
// with another method. Invalid requests are rejected before any middleware runs.
//
// To replace a result, return NewSuccessResponse(result, req.ID()). The reply
// always carries the id of the request the server received. Report a failure as
// an error; an error Response returned with a nil error is sent as is, without
// the ErrorHandler. Next returns a notification's Response like any other, and
// the message layer drops it.
//
// # Server errors
//
// Handler and RequestHandler return a plain error, which passes through
// middleware unconverted. The ErrorHandler installed with Server.SetErrorHandler
// then decides the Error the client sees. It is the outermost middleware, so it
// runs once per failure, last, notifications included. ErrorHandlerMiddleware is
// the same thing for a RequestHandler used without a Server; with neither,
// NewMessageHandler falls back to DefaultErrorHandler.
//
// The ErrorHandler works on requests, not messages. Malformed JSON, an invalid
// request, and an empty or oversized batch are answered by the message layer
// with a Parse error or Invalid Request, as is middleware that returns no
// Response or a result that is not JSON, with an Internal error. Wrap the
// MessageHandler to observe those.
//
// To report a specific Error from a handler, return its Err:
//
//	return nil, jsonrpc.NewError(-32004, "user not found").Err()
//
// DefaultErrorHandler sends an error carrying an Error verbatim, so returning
// one names the code, message, and Data yourself. It sends a *ParamsError as
// Invalid params, and anything else as an Internal error carrying its message.
// A server that must not leak internals installs its own, checking for
// *ParamsError before FromError:
//
//	s.SetErrorHandler(func(ctx context.Context, req jsonrpc.Request, err error) jsonrpc.Error {
//		if pe, ok := errors.AsType[*jsonrpc.ParamsError](err); ok {
//			return jsonrpc.NewError(jsonrpc.CodeInvalidParams, pe.Err.Error())
//		}
//		if e, ok := jsonrpc.FromError(err); ok {
//			return e // a classified failure is already client-safe
//		}
//		log.Printf("rpc %s: %v", req.Method(), err)
//		return jsonrpc.NewError(jsonrpc.CodeInternalError, "internal error")
//	})
//
// # Server options
//
// Server.SetOptions installs one json.Options for the payload: params into P
// and R into the result. json.WithUnmarshalers and json.WithMarshalers give a
// method's types a wire form they do not define themselves. Options are
// captured at registration, so SetOptions runs before any Register; for one
// method pass options to Register.
//
// The options never reach the envelope. Its wire form is fixed by the spec,
// so the server always encodes Request and Response its own way, and a
// marshaler or unmarshaler for either is ignored there. Error data is
// payload too: marshal it with Error.WithData's options.
//
// Server.SetMaxBatchSize caps the elements in one batch. A larger batch is
// answered with a single Invalid Request error and no handler runs. The
// default is DefaultMaxBatchSize (100); 0 means no limit.
//
// Server.SetBatchMode chooses how a batch's elements run: BatchSequential,
// the default, serves them one at a time; BatchConcurrent serves each in its
// own goroutine, all at once, so the batch size limit bounds how many run.
// Responses keep the batch's order either way.
// A handler panic under BatchConcurrent is re-raised on the goroutine that
// called HandleMessage.
//
// # Concurrency
//
// A Server is safe for concurrent use once its methods are registered.
// Overlapping HandleMessage calls, such as two HTTP requests, and the elements
// of a batch under BatchConcurrent run handlers, middleware, and the
// ErrorHandler at the same time, so these must be safe for concurrent use.
package jsonrpc
