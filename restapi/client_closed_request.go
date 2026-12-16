package restapi

import (
	"context"
	"errors"

	"github.com/gin-gonic/gin"
)

// statusClientClosedRequest is the status code of a request whose client closed the connection before the response
// was written (the nginx convention; net/http has no constant for it). The client never receives it, but it shows in
// the request log and the HTTP metrics, where it counts as a client error instead of a server error.
const statusClientClosedRequest = 499

// clientClosedRequest reports whether err is the result of the client closing the connection: err is
// [context.Canceled], and the request context was cancelled. net/http cancels the request context when the
// connection closes. A request that timed out has [context.DeadlineExceeded] instead, and a [context.Canceled] error
// while the request context is still live means that something else cancelled the work, so neither counts.
func clientClosedRequest(c *gin.Context, err error) bool {
	return errors.Is(err, context.Canceled) && requestCancelled(c.Request.Context())
}

// requestCancelled reports whether the request context ctx was cancelled, rather than timed out or still live.
func requestCancelled(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.Canceled)
}
