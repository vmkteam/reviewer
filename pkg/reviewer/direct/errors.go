package direct

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"

	"reviewsrv/pkg/reviewer"

	"github.com/anthropics/anthropic-sdk-go"
	openai "github.com/sashabaranov/go-openai"
	"github.com/vmkteam/agentkit"
)

// providerFailure classifies a failed LLMProvider.Complete — after the
// provider's own retries — with agentkit, which knows the error kinds of the
// Anthropic and OpenAI APIs: the kind of the error body, its HTTP status, its
// text. No answer at all — a reset stream, EOF, a refused connection that
// outlived the retries — is a failure of the server.
func providerFailure(err error) *agentkit.Failure {
	var (
		ae     *anthropic.Error
		apiErr *openai.APIError
		reqErr *openai.RequestError
		rf     *responseFailedError
	)
	switch {
	case errors.As(err, &ae):
		// Errors inside the SSE stream carry the stream's 200: the kind decides.
		return agentkit.NewFailure("", string(ae.Type()), ae.StatusCode, ae.RawJSON())
	case errors.As(err, &apiErr):
		kind, _ := apiErr.Code.(string)
		if apiErr.Type != "" && agentkit.NewFailure("", kind, 0, "").Reason == agentkit.Other {
			// No code, or one of a gateway's own, such as the status repeated: the type
			// says more.
			kind = apiErr.Type
		}
		return agentkit.NewFailure("", kind, apiErr.HTTPStatusCode, apiErr.Message)
	case errors.As(err, &reqErr):
		// An error body go-openai could not decode (a proxy's HTML page): the
		// status is all there is.
		return agentkit.NewFailure("", "", reqErr.HTTPStatusCode, "")
	case errors.As(err, &rf):
		if rf.code == "" {
			return &agentkit.Failure{Reason: agentkit.Server, Message: rf.Error()}
		}
		return agentkit.NewFailure("", rf.code, 0, rf.message)
	}
	return &agentkit.Failure{Reason: agentkit.Server, Message: err.Error()}
}

// providerReason is the RunReason of a failed LLMProvider.Complete.
func providerReason(err error) string {
	return reviewer.RunReasonOf(providerFailure(err).Reason)
}

// responseFailedError is a Responses API reply that came back with status
// "failed": HTTP 200, the failure in its body.
type responseFailedError struct {
	id, code, message string
}

func newResponseFailedError(r openai.CreateResponseResponse) *responseFailedError {
	e := &responseFailedError{id: r.ID}
	if r.Error != nil {
		e.code, e.message = r.Error.Code, r.Error.Message
	}
	return e
}

func (e *responseFailedError) Error() string {
	if e.code == "" {
		return fmt.Sprintf("response %s failed", e.id)
	}
	return fmt.Sprintf("response %s failed: %s: %s", e.id, e.code, e.message)
}

// isOpenAITransient reports whether an OpenAI-protocol call is worth retrying:
// a rate limit or server-side error — by HTTP status or inside a failed
// Responses reply — or a transport failure with no answer (go-openai returns it
// bare, e.g. a *url.Error). Billing (insufficient_quota also comes as a 429),
// auth and bad requests are definitive, and so is anything else: go-openai's
// own request validation fails the same way every time. A cancelled context is
// withRetry's call.
func isOpenAITransient(err error) bool {
	var (
		apiErr *openai.APIError
		reqErr *openai.RequestError
		rf     *responseFailedError
	)
	if errors.As(err, &apiErr) || errors.As(err, &reqErr) || errors.As(err, &rf) {
		return providerFailure(err).IsTransient()
	}
	return isTransportError(err)
}

// isTransportError reports a failure with no HTTP answer: a reset, refused or
// timed-out connection, or a body cut short.
func isTransportError(err error) bool {
	var (
		urlErr *url.Error
		netErr net.Error
	)
	return errors.As(err, &urlErr) || errors.As(err, &netErr) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// isAnthropicTransient reports whether a failed Messages call is worth
// retrying: anything but a definitive rejection (billing, auth, a bad request).
// It covers what the SDK would retry on request open (408/409/429/5xx), an
// error event inside the SSE stream (200 + api_error/overloaded_error) and a
// reset HTTP/2 stream — a bare transport error, hence retry-by-default. The
// reason of the failure decides, so the retries and the recorded reason agree,
// behind a gateway with its own words for errors too.
func isAnthropicTransient(err error) bool {
	var ae *anthropic.Error
	if !errors.As(err, &ae) {
		return true
	}
	f := providerFailure(err)
	if f.Reason == agentkit.Other {
		// Nothing known of it: an error event mid-stream (200) or a conflict may
		// pass, the rest is a rejection.
		return ae.StatusCode == http.StatusOK || ae.StatusCode == http.StatusConflict
	}
	return f.IsTransient()
}
