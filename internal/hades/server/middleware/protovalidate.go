package middleware

import (
	"context"

	"buf.build/go/protovalidate"
	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/alipourhabibi/Hades/utils/connerr"
)

// NewProtovalidateInterceptor returns a Connect unary interceptor that validates
// every inbound request message against its buf.validate constraints.
// Returns CodeInvalidArgument if validation fails.
func NewProtovalidateInterceptor() (connect.Interceptor, error) {
	v, err := protovalidate.New()
	if err != nil {
		return nil, err
	}
	return connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			if msg, ok := req.Any().(proto.Message); ok {
				if vErr := v.Validate(msg); vErr != nil {
					return nil, connerr.InvalidArgument(vErr.Error())
				}
			}
			return next(ctx, req)
		}
	}), nil
}

// NewResponseValidateInterceptor validates outbound responses against their own
// buf.validate rules and fails the call when one does not hold.
//
// This is a development and test assertion, not a production check. It is wired
// only when server.validateResponses is set, because validating a
// DownloadResponse walks every file in the module.
//
// A broken response is our bug, not the caller's, so it is Internal. The
// detail stays attached for the log and the client gets a generic message.
//
// Without this, nothing checked the server's own output: the buf endpoints
// emitted ids that the request interceptor two lines above would have rejected
// (E2E-036), and every test passed.
func NewResponseValidateInterceptor() (connect.Interceptor, error) {
	v, err := protovalidate.New()
	if err != nil {
		return nil, err
	}
	return connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			res, err := next(ctx, req)
			if err != nil {
				return nil, err
			}
			if msg, ok := res.Any().(proto.Message); ok {
				if vErr := v.Validate(msg); vErr != nil {
					return nil, connerr.InternalCause(
						"response does not satisfy its own schema on "+req.Spec().Procedure, vErr)
				}
			}
			return res, nil
		}
	}), nil
}
