package agentkit

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Reason is why a run failed, in terms a consumer can act on: wait, retry, fix
// the account, or give up.
type Reason string

const (
	Billing Reason = "billing" // no money on the API account
	// Quota is a subscription limit used up: wait until ResetAt. opencode
	// tells one from an empty balance only by when the provider lets it in
	// again; without that a used-up plan is Billing.
	Quota           Reason = "quota"
	Auth            Reason = "auth"             // no login, a wrong or expired key, an account not allowed
	RateLimit       Reason = "rate_limit"       // too many requests for now
	Overloaded      Reason = "overloaded"       // the provider is overloaded
	Server          Reason = "server"           // a 5xx, a dropped stream, no answer at all
	ContextOverflow Reason = "context_overflow" // the conversation no longer fits the model's context
	Refusal         Reason = "refusal"          // the model's safety filter
	BadRequest      Reason = "bad_request"      // no such model, a wrong parameter
	Cancelled       Reason = "cancelled"
	Timeout         Reason = "timeout"
	Other           Reason = "other"
)

// Failure is a run that failed on the model's side, classified. It says what
// happened and, for a limit, when it lifts — not what to do about it.
type Failure struct { //nolint:errname // the spec's name: a value with a reason and a reset time first, an error second
	Reason  Reason
	Harness Harness // empty for a failure of a model API called directly
	Kind    string  // the kind of failure in the source's own words: rate_limit, usageLimitExceeded
	Status  int     // the HTTP status of the API call, if known
	Message string
	// ResetAt is when it is worth trying again, of a Quota or a RateLimit: zero
	// when the source did not say. Claude Code says it in words, "resets 1am
	// (Europe/Moscow)", and to read the zone takes the zone database of the
	// machine: a program for a bare container imports time/tzdata.
	ResetAt time.Time
}

// NewFailure classifies a failure by what its source told about it: the kind
// in the source's own words, the HTTP status and the message; any of them may
// be empty. The source is a harness, or no harness for a failure of a model API
// that a loop of your own called — the kinds of the Anthropic and OpenAI APIs
// are known too.
//
// The structured signals come first: the kind — but for the words for a bad
// request, which say less than the status —, then the status, then the text.
// Text is the last resort and is matched by narrow phrases, because the same
// status means different things: a used-up subscription often comes as a 429,
// an empty balance as a 400 or a 429, and a 429 with "Quota exceeded for quota
// metric" is a per-minute limit.
func NewFailure(h Harness, kind string, status int, message string) *Failure {
	return newFailure(h, kind, status, message, time.Now())
}

func newFailure(h Harness, kind string, status int, message string, now time.Time) *Failure {
	text := strings.ToLower(message)
	word := kind
	switch {
	case status == 0:
		status = statusIn(text)
	case kinds[kind] == BadRequest && statusReason(status) != "":
		// A gateway calls whatever it refuses an invalid request, under a 429
		// or a 502 too, and OpenAI a model the key has no access to not found,
		// under a 403: the status of the answer says more.
		word = ""
	}
	f := &Failure{
		Reason:  classify(word, status, text),
		Harness: h,
		Kind:    kind,
		Status:  status,
		Message: message,
	}
	if f.Reason == Quota || f.Reason == RateLimit {
		f.ResetAt = resetAt(message, now)
	}

	return f
}

func (f *Failure) Error() string {
	var b strings.Builder
	if f.Harness != "" {
		b.WriteString(string(f.Harness) + ": ")
	}
	b.WriteString(string(f.Reason))

	var details []string
	if f.Kind != "" && f.Kind != string(f.Reason) {
		details = append(details, f.Kind)
	}
	if f.Status != 0 {
		details = append(details, "status "+strconv.Itoa(f.Status))
	}
	if len(details) > 0 {
		b.WriteString(" (" + strings.Join(details, ", ") + ")")
	}
	if f.Message != "" {
		b.WriteString(": " + f.Message)
	}

	return b.String()
}

// IsTransient reports whether the same request may pass if repeated soon.
// Quota is not: it passes only after ResetAt.
func (f *Failure) IsTransient() bool {
	switch f.Reason {
	case RateLimit, Overloaded, Server:
		return true
	case Billing, Quota, Auth, ContextOverflow, Refusal, BadRequest, Cancelled, Timeout, Other:
	}

	return false
}

// ReasonOf is the reason of any error a run returned; empty for nil. A done
// context wins over everything else in the chain: a run cancelled mid-request
// fails with whatever the request failed with, and it is still a cancel. Then
// a process stopped by SIGTERM or SIGINT from outside, then a *Failure; any
// other error is Other.
func ReasonOf(err error) Reason {
	var (
		ee *ExitError
		f  *Failure
	)
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return Timeout
	case errors.Is(err, context.Canceled):
		return Cancelled
	case errors.As(err, &ee) && ee.Signal:
		return Cancelled
	case errors.As(err, &f):
		return f.Reason
	}

	return Other
}

// kinds maps the kind of a failure, in the words of its source, to a reason.
// The sources do not use each other's words for different things, so one
// table serves them all. Kinds missing here fall through to the status and
// the text.
var kinds = map[string]Reason{
	// Claude Code: the top-level "error" of the synthetic assistant message of
	// a failed API call, the "error" of StopFailure. A used-up subscription
	// comes as rate_limit, the safety filter as invalid_request; refine tells
	// them apart by the text.
	"billing_error":          Billing,
	"authentication_failed":  Auth,
	"oauth_org_not_allowed":  Auth,
	"account_on_hold":        Auth,
	"verification_required":  Auth,
	"cloud_credential_error": Auth,
	"rate_limit":             RateLimit,
	"overloaded":             Overloaded,
	"server_error":           Server, // also an OpenAI error code
	"invalid_request":        BadRequest,
	"model_not_found":        BadRequest, // also an OpenAI error code
	"max_output_tokens":      Other,      // the answer outgrew the output limit: the same request fails the same way

	// The Anthropic API: error.type.
	"authentication_error":  Auth,
	"permission_error":      Auth,
	"rate_limit_error":      RateLimit,
	"overloaded_error":      Overloaded,
	"api_error":             Server,
	"timeout_error":         Server,
	"invalid_request_error": BadRequest,
	"not_found_error":       BadRequest,
	"request_too_large":     BadRequest,

	// The OpenAI API: error.code.
	"insufficient_quota":      Billing,
	"rate_limit_exceeded":     RateLimit,
	"context_length_exceeded": ContextOverflow,
	"invalid_api_key":         Auth,

	// DeepSeek: error.type of its OpenAI-compatible API, live 2026-12-11.
	"insufficient_balance_error": Billing,

	// Codex: CodexErrorInfo of 0.180.0, every variant. The connection kinds are
	// in connectionKinds.
	"apiKeySpendLimitExceeded":       Billing,
	"projectSpendLimitExceeded":      Billing,
	"organizationSpendLimitExceeded": Billing,
	"gatewaySpendLimitExceeded":      Billing,
	"usageLimitExceeded":             Quota,
	"rateLimitExceeded":              RateLimit,
	"serverOverloaded":               Overloaded,
	"flexUnavailable":                Overloaded,
	"policyCapacityUnavailable":      Overloaded,
	"internalServerError":            Server,
	"unauthorized":                   Auth,
	"contextWindowExceeded":          ContextOverflow,
	"cyberPolicy":                    Refusal,
	"bioPolicy":                      Refusal,
	"misalignmentPolicyViolation":    Refusal,
	"badRequest":                     BadRequest,
	"modelNotFound":                  BadRequest,
	"sessionBudgetExceeded":          Other, // a budget of the session, not of the account
	"inferenceHookDenied":            Other,
	"tooManyDenials":                 Other,
	"sandboxError":                   Other,
	"activeTurnNotSteerable":         Other,
	"threadRollbackFailed":           Other,
	"other":                          Other,

	// opencode: error.type of a failed turn. provider.quota is an empty
	// balance unless the text says a subscription limit.
	"provider.rate-limit":            RateLimit,
	"provider.quota":                 Billing,
	"provider.auth":                  Auth,
	"provider.transport":             Server,
	"provider.internal":              Server,
	"provider.timeout":               Server,
	"provider.invalid-request":       BadRequest,
	"provider.unsupported-operation": BadRequest,
	"provider.content-filter":        Refusal,
	"provider.no-route":              BadRequest, // also a variant the model lacks
	// opencode 2.5.1: the limits of plans, the budgets of a config.
	"provider.free-limit":              Quota,
	"provider.go-limit":                Quota,
	"provider.chatgpt-limit":           Quota,
	"provider.chatgpt-workspace-limit": Quota,
	"provider.go-access":               Auth,
	"provider.connect":                 Server,
	"provider.budget-limit":            Other, // a budget the config set, not the account's
	"provider.model-budget-limit":      Other,
	"output-limit":                     Other, // the answer outgrew the output limit
	"permission.rejected":              Other,
}

// connectionKinds are the Codex kinds of a request that did not get through:
// the status of the answer, when there was one, says why; without it the
// stream is taken for dropped.
var connectionKinds = map[string]bool{
	"httpConnectionFailed":           true,
	"responseStreamConnectionFailed": true,
	"responseStreamDisconnected":     true,
	"responseTooManyFailedAttempts":  true,
}

// Narrow phrases of real failure texts, lowercased, each with a case in the
// tests. A phrase as broad as "authentication" would turn the agent's own
// words ("implement authentication") into a failure, and "unauthorized" alone
// would take a failed MCP login early in stderr for the run's failure.
var (
	billingPhrases = []string{
		"credit balance", "insufficient_quota", "out of credits", "out of usage credits", "out of extra usage",
		"spend cap", "spend limit",
		"quota exceeded. check your plan", // Codex's text for insufficient_quota
	}
	quotaPhrases = []string{
		"usage limit", "session limit", "weekly limit",
		"hit your limit", "opus limit", "sonnet limit", "fable limit", // Claude Code names a window by its model
	}
	authPhrases     = []string{"401 unauthorized", "invalid api key", "invalid_api_key", "not logged in", "please run /login"}
	contextPhrases  = []string{"prompt is too long", "context_length_exceeded", "ran out of room in the model's context window"}
	refusalPhrases  = []string{"safeguards flagged this message"}
	ratePhrases     = []string{"rate limit", "rate_limit", "too many requests", "quota metric"}
	overloadPhrases = []string{"overloaded", "at capacity"}
	serverPhrases   = []string{"internal server error", "server_error", "service unavailable", "bad gateway", "connection error"}
	badPhrases      = []string{"model is not supported when using codex", "no rollout found for thread id"}
)

// classify picks the reason of a failure; text is lowercased.
func classify(kind string, status int, text string) Reason {
	if r, ok := kinds[kind]; ok {
		return refine(r, text)
	}
	if r := statusReason(status); r != "" {
		return refine(r, text)
	}
	if connectionKinds[kind] {
		return Server
	}

	return textReason(text)
}

// refine corrects a reason given by a kind or a status where the source uses
// one word for several things: an empty balance comes as a 400, a 429 or a
// usage limit, a used-up subscription as a rate limit, the safety filter and
// an overflowing context as a bad request. An empty balance is one under any
// other word too: to repeat the request would not help.
func refine(r Reason, text string) Reason {
	switch r {
	case Billing:
		if containsAny(text, quotaPhrases) {
			return Quota
		}
	case Quota:
		if containsAny(text, billingPhrases) {
			return Billing
		}
	case RateLimit, BadRequest:
		switch {
		case containsAny(text, billingPhrases):
			return Billing
		case containsAny(text, quotaPhrases):
			return Quota
		case r == BadRequest && containsAny(text, contextPhrases):
			return ContextOverflow
		case r == BadRequest && containsAny(text, refusalPhrases):
			return Refusal
		}
	case Auth, Overloaded, Server:
		if containsAny(text, billingPhrases) {
			return Billing
		}
	case ContextOverflow, Refusal, Cancelled, Timeout, Other:
	}

	return r
}

// statusReason maps an HTTP status to a reason; empty when the status says
// nothing on its own.
func statusReason(status int) Reason {
	switch {
	case status == http.StatusBadRequest, status == http.StatusNotFound,
		status == http.StatusRequestEntityTooLarge, status == http.StatusUnprocessableEntity:
		return BadRequest
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return Auth
	case status == http.StatusPaymentRequired:
		return Billing
	case status == http.StatusTooManyRequests:
		return RateLimit
	case status == 529: // Anthropic: overloaded
		return Overloaded
	case status == http.StatusRequestTimeout, status >= http.StatusInternalServerError:
		return Server
	}

	return ""
}

// textReason classifies by the text alone: billing and the subscription first,
// since their texts also mention limits and quotas.
func textReason(text string) Reason {
	switch {
	case containsAny(text, billingPhrases):
		return Billing
	case containsAny(text, quotaPhrases):
		return Quota
	case containsAny(text, authPhrases):
		return Auth
	case containsAny(text, contextPhrases):
		return ContextOverflow
	case containsAny(text, refusalPhrases):
		return Refusal
	case containsAny(text, ratePhrases):
		return RateLimit
	case containsAny(text, overloadPhrases):
		return Overloaded
	case containsAny(text, serverPhrases):
		return Server
	case containsAny(text, badPhrases):
		return BadRequest
	}

	return Other
}

// statusRe finds an HTTP status in a lowercased failure text: "unexpected
// status 401", "last status: 429", "statusCode: 429", "HTTP 502". The last one
// wins: stderr ends with the final error, and the lines before it may be a
// failed MCP login. Claude Code's own form, "API Error: 400 {…}", is read by
// FailureFromClaude.
var statusRe = regexp.MustCompile(`\b(?:status(?:\s*code)?|http)[\s:=]*([45]\d\d)\b`)

func statusIn(text string) int {
	m := statusRe.FindAllStringSubmatch(text, -1)
	if m == nil {
		return 0
	}
	status, _ := strconv.Atoi(m[len(m)-1][1])

	return status
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}

	return false
}

// resetRe finds when a limit lifts, as Claude Code and Codex write it:
// "resets 1am (Europe/Moscow)", "resets at 12:20am", "resets Jun 12, 3pm
// (UTC)", "try again at 10:17 PM", "try again at Jun 12th, 2026 3:04 PM".
// Groups: month, day, year, hour, minute, am/pm, zone.
var resetRe = regexp.MustCompile(`(?i)(?:resets?|try again)(?:\s+at)?\s+` +
	`(?:([a-z]{3})[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?,?\s+(?:(\d{4}),?\s+)?)?` +
	`(\d{1,2})(?::(\d{2}))?\s*(am|pm)\b(?:\s*\(([^)\s]+)\))?`)

// resetGrace is how far in the past a reset time may be and still be taken as
// is: the harness drops the seconds, and "resets 2:59pm" read at 15:00 means
// now, not tomorrow — nor does "resets 11:59pm" read at midnight mean the day
// to come.
const resetGrace = time.Hour

// resetAt is the moment a limit lifts according to its text, or zero. The time
// is in the zone the text names; without one, in the zone of now — the harness
// printed it in the zone of the machine it ran on. A named zone that does not
// load gives zero rather than a guess. A time without a date that has passed
// today is tomorrow's.
func resetAt(text string, now time.Time) time.Time {
	m := resetRe.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}
	}
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5]) // empty is 0
	if hour < 1 || hour > 12 || minute > 59 {
		return time.Time{}
	}
	hour %= 12 // 12am is midnight, 12pm is noon
	if strings.EqualFold(m[6], "pm") {
		hour += 12
	}

	loc := now.Location()
	if m[7] != "" {
		l, err := time.LoadLocation(m[7])
		if err != nil {
			return time.Time{}
		}
		loc = l
	}

	year, month, day := now.In(loc).Date()
	dated := m[1] != ""
	if dated {
		if month = months[strings.ToLower(m[1])]; month == 0 {
			return time.Time{}
		}
		day, _ = strconv.Atoi(m[2])
		if m[3] != "" {
			year, _ = strconv.Atoi(m[3])
		}
	}

	reset := time.Date(year, month, day, hour, minute, 0, 0, loc)
	years, days := 0, 0 // what the text leaves out: the day, or the year of a date
	switch {
	case !dated:
		days = 1
	case m[3] == "":
		years = 1
	}
	past := now.Add(-resetGrace)
	if last := reset.AddDate(-years, 0, -days); !last.Before(past) {
		return last // "resets 11:59pm" read just after midnight is yesterday's
	}
	if reset.Before(past) {
		return reset.AddDate(years, 0, days)
	}

	return reset
}

var months = map[string]time.Month{
	"jan": time.January, "feb": time.February, "mar": time.March, "apr": time.April,
	"may": time.May, "jun": time.June, "jul": time.July, "aug": time.August,
	"sep": time.September, "oct": time.October, "nov": time.November, "dec": time.December,
}
