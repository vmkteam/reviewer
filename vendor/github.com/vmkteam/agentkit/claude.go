package agentkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/vmkteam/agentkit/claude"
)

func runClaude(ctx context.Context, s Spec) (*Result, error) {
	e := claude.Exec{
		Model:        s.Model,
		Effort:       s.Effort,
		Session:      s.Session,
		Continue:     s.Continue,
		Access:       claude.Access(s.Access),
		Instructions: s.Instructions,
		Isolated:     s.Isolated,
		MCP:          mcpServers[claude.MCPServer](s.MCP),
		Telemetry:    s.Telemetry,
		Attribution:  s.Attribution,
		Options:      s.Claude,
	}
	if s.Claude.Interactive != nil {
		return runClaudeInteractive(ctx, s, e)
	}
	args, err := e.Args()
	if err != nil {
		return nil, fmt.Errorf("agentkit: spec: %w", err)
	}
	env := slices.Concat(e.Env(), s.Env, e.TelemetryEnv())
	c := Cmd{Bin: claude.Bin, Args: args, Env: env, Dir: s.Dir, Stdin: s.Prompt}

	start := time.Now()
	st := claudeStream(s, start)
	took, err := s.exec(ctx, c, st.Line)

	// A result is not the end when a background task woke the agent after it
	// and the process died in the turn that began. One that exited well ended
	// what it had to, whatever lines came after the result.
	ended := st.Completed() || st.Last() != nil && err == nil

	r := claudeResult(st, s, start)
	r.Duration = took
	if !ended {
		r.Stop = "" // of the turn before
	}
	err = runError(err, claudeFailure(st, ended), ended, claudeClassify)
	if err != nil && s.Session != "" && st.Last() != nil && st.Last().NoSession() {
		// The result names a session the failed resume made up and did not
		// keep: continuing it would fail the same way.
		r.Session = ""
		err = fmt.Errorf("%w: %w", ErrNoSession, err)
	}

	return r, err
}

// claudeClassify is the failure of a run that ended without a result, by
// what it said.
func claudeClassify(text string) *Failure {
	return FailureFromClaude(claude.APIError{Message: text})
}

// claudeStream is the reader of a run, its events going to s.OnEvent.
func claudeStream(s Spec, start time.Time) *claude.Stream {
	st := &claude.Stream{Dir: s.absDir()}
	if s.OnEvent == nil {
		return st
	}
	spent := claudeSpending{at: start}
	st.OnEvent = func(e claude.Event) {
		if e.Kind == claude.EventAnswer {
			usage, cost := spent.add(e.Answer)
			s.OnEvent(Event{Kind: Spend, Usage: usage, Cost: cost})

			return
		}
		s.OnEvent(newClaudeEvent(e))
	}

	return st
}

// claudeSpending is what a run spent so far, answer by answer: as
// claudeEstimate of them all, but each is priced when it comes, not all of
// them with each.
type claudeSpending struct {
	at      time.Time
	index   map[string]int // the answers by id: an answer's usage grows as it goes
	answers []ModelUse
	usage   Usage
}

// add counts an answer, new or with new usage, and returns the totals.
func (c *claudeSpending) add(m claude.Message) (Usage, Cost) {
	i, ok := c.index[m.ID]
	if !ok {
		if c.index == nil {
			c.index = make(map[string]int)
		}
		i = len(c.answers)
		c.index[m.ID] = i
		c.answers = append(c.answers, ModelUse{})
	}
	usage, cost, _ := claudeEstimate([]modelSpend{{model: m.Model, usage: UsageFromClaude(m.Usage)}}, c.at, Price.RequestCost)
	c.usage = c.usage.Sub(c.answers[i].Usage).Add(usage)
	c.answers[i] = ModelUse{Usage: usage, Cost: cost}

	total := Cost{Source: Estimated}
	for _, a := range c.answers {
		if a.Cost.Source == Unknown {
			return c.usage, Cost{Source: Unknown}
		}
		total.USD += a.Cost.USD
	}

	return c.usage, total
}

// runClaudeInteractive runs the turn in a window of the TUI and reads it
// from the transcript, which must be on this machine: the TUI runs here, in
// the environment of the Host. The TUI reports no cost: it is an estimate of
// the turn's answers, as of a -p run cut short — those of subagents, in
// transcripts of their own, not included.
func runClaudeInteractive(ctx context.Context, s Spec, e claude.Exec) (*Result, error) {
	host, ok := hostOf(s.executor())
	if !ok {
		return nil, errors.New("agentkit: an interactive turn runs on Host: its transcript is read here")
	}
	start := time.Now()
	st := claudeStream(s, start)
	read := st.Entry
	if s.Stdout != nil {
		out := &stdoutCopy{w: s.Stdout}
		read = func(en claude.Entry) {
			_, _ = out.Write(append(slices.Clip(en.Raw), '\n'))
			st.Entry(en)
		}
	}
	tr, err := s.Claude.Interactive.Run(ctx, claude.Turn{
		Exec: e, Dir: s.Dir, Prompt: s.Prompt, Environ: host.Env, Env: s.Env, OnEntry: read,
	})
	if tr == nil {
		switch {
		case errors.Is(err, claude.ErrNoSession):
			return nothingSpent(Claude), fmt.Errorf("%w: %w", ErrNoSession, err)
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			// Before the window: a Result all the same, as Run promises.
			return nothingSpent(Claude), err
		}

		return nil, err
	}

	r := claudeResult(st, s, start)
	r.Session = tr.Session
	r.Duration = time.Since(start)
	r.Turns = len(st.Messages())
	r.Stop = tr.Stop
	// The turn ended unless Run says otherwise: by its count, an interrupt
	// or a failed call, which claudeFailure reads.
	err = runError(err, claudeFailure(st, false), err == nil, claudeClassify)
	if errors.Is(err, claude.ErrNoSession) {
		// --resume did not find the transcript: continuing would fail the
		// same way.
		r.Session = ""
		err = fmt.Errorf("%w: %w", ErrNoSession, err)
	}

	return r, err
}

func newClaudeEvent(e claude.Event) Event {
	return Event{
		Kind: EventKind(e.Kind), Session: e.Session, Text: e.Text, Tool: e.Tool, Detail: e.Detail, Message: e.Message,
		ToolID: e.ToolID, Input: e.Input, Output: e.Output, Failed: e.Failed,
		Background: e.Background,
	}
}

// UsageFromClaude is the usage of Claude Code in the shared meaning: the
// fields map one to one, thinking is a part of the output.
func UsageFromClaude(u claude.Usage) Usage {
	return Usage{
		Input:       u.InputTokens,
		CachedInput: u.CacheReadInputTokens,
		CacheWrite:  u.CacheCreationInputTokens,
		Output:      u.OutputTokens,
		Reasoning:   u.OutputTokensDetails.ThinkingTokens,

		CacheWrite5m: u.CacheCreation.Ephemeral5mInputTokens,
		CacheWrite1h: u.CacheCreation.Ephemeral1hInputTokens,
		WebSearches:  u.ServerToolUse.WebSearchRequests,
		WebFetches:   u.ServerToolUse.WebFetchRequests,
	}
}

// FailureFromClaude classifies a failed API call as Claude Code tells it; of
// the input of a StopFailure hook, Kind is its Error and Message its
// ErrorDetails. The type of the API's own error comes before Claude Code's
// word for it. A status written only in the text — "API Error: 400 {…}" — is
// read from there.
func FailureFromClaude(e claude.APIError) *Failure {
	kind := e.Type
	if kind == "" && e.Kind != "unknown" { // what it could not name
		kind = e.Kind
	}

	return NewFailure(Claude, kind, cmp.Or(e.Status, claude.APIErrorStatus(e.Message)), e.Message)
}

// claudeResult is the Result of a run as far as the stream went; an estimate
// is priced at the start of the run.
func claudeResult(st *claude.Stream, s Spec, start time.Time) *Result {
	r := claudeCounted(st, s, start)
	if st.Last() != nil {
		addPending(r, claudeAnswers(st.Pending()), start)
	}

	return r
}

// addPending adds the answers that came after the last result, a turn cut
// short among them: no result counts them, so they are an estimate, and so is
// the cost of the run with them.
func addPending(r *Result, pending []modelSpend, start time.Time) {
	usage, cost, models := claudeEstimate(pending, start, Price.RequestCost)
	if usage == (Usage{}) {
		return
	}
	r.Usage = r.Usage.Add(usage)
	r.Cost = addCost(r.Cost, cost)
	for id, m := range spentModels(models) {
		have, ok := r.Models[id]
		if ok {
			m = ModelUse{Usage: have.Usage.Add(m.Usage), Cost: addCost(have.Cost, m.Cost)}
		}
		if r.Models == nil {
			r.Models = make(map[string]ModelUse)
		}
		r.Models[id] = m
	}
}

// addCost is a with the estimate b added: Unknown when either is, as a part
// of the sum is not the sum.
func addCost(a, b Cost) Cost {
	if a.Source == Unknown || b.Source == Unknown {
		return Cost{Source: Unknown, Raw: a.Raw}
	}

	return Cost{USD: a.USD + b.USD, Source: Estimated, Raw: a.Raw}
}

// claudeCounted is the Result by the results of the stream, or without one by
// its answers.
func claudeCounted(st *claude.Stream, s Spec, start time.Time) *Result {
	r := &Result{Harness: Claude, Session: st.Session, Text: st.Text(), Texts: st.Texts()}
	last := st.Last()
	if last == nil {
		r.Model = claudeModel(st.Model, nil, s.Model)
		var models map[string]ModelUse
		r.Usage, r.Cost, models = claudeEstimate(claudeAnswers(st.Messages()), start, Price.RequestCost)
		r.Models = spentModels(models)

		return r
	}

	r.Session = cmp.Or(r.Session, last.SessionID)
	var fetches int
	for _, res := range st.Results {
		r.Turns += res.NumTurns
		fetches += res.Usage.ServerToolUse.WebFetchRequests
	}
	r.Stop = last.Stop()
	r.Model = claudeModel(st.Model, last.ModelUsage, s.Model)
	r.APIDuration = claudeAPIDuration(last.DurationAPIMS, s)

	if models, usd, ok := claudeSpentByProcess(st.Results); ok {
		addFetches(models, r.Model, fetches)
		var byModel map[string]ModelUse
		r.Usage, r.Cost, byModel = claudeCost(models, usd, last.TotalCostUSD, start)
		r.Models = spentModels(byModel)

		return r
	}

	// Without the count of the process, the last result has the totals of
	// the process — and of the session, when it is continued.
	models := make(map[string]ModelUse)
	addModelUsage(models, last.ModelUsage)
	if len(models) == 0 {
		models[r.Model] = ModelUse{Usage: UsageFromClaude(last.Usage), Cost: Cost{USD: last.TotalCostUSD, Source: Reported}}
	} else {
		addFetches(models, r.Model, fetches)
	}
	usage, cost, byModel := claudeCost(models, last.TotalCostUSD, last.TotalCostUSD, start)
	if !s.continues() {
		r.Usage, r.Cost, r.Models = usage, cost, spentModels(byModel)

		return r
	}
	// The totals are the session's or the run's depending on the release, so
	// the cost is chosen by what the tokens of the run would cost. The web
	// fetches are the run's own: the usage of its results has them, not the
	// totals.
	r.Usage = usage.since(s.Spent.Usage)
	r.Usage.WebFetches = fetches
	counted := st.Messages()
	counted = counted[:len(counted)-len(st.Pending())] // those the last result is of
	_, est, _ := claudeEstimate(claudeAnswers(counted), start, Price.RequestCost)
	usd := resolveCost(last.TotalCostUSD, s.Spent.USD, est.USD)
	switch {
	case usd > 0 || r.Usage.Total() == 0:
		r.Cost = Cost{USD: usd, Source: Reported}
	case len(models) == 1:
		// A zero for tokens spent is no price, as in claudeCost.
		_, r.Cost, _ = claudeEstimate([]modelSpend{{model: r.Model, usage: r.Usage}}, start, Price.Cost)
	case est.USD == 0 && est.Source == Estimated: // no answers in the stream
		r.Cost = Cost{Source: Unknown}
	default:
		// Of several models, whose tokens the run's are is not told: the
		// totals by model are the session's, and Spent has none. Its answers
		// tell, as for a run cut short: a lower bound.
		r.Cost = est
	}
	r.Cost.Raw = last.TotalCostUSD
	r.Models = oneModel(r) // the totals by model are the session's

	return r
}

// claudeAPIDuration is the time in API calls of the run. Claude Code counts
// it for the session, so a continued run takes off what was spent before; a
// count under that started over and is the run's.
func claudeAPIDuration(ms int, s Spec) time.Duration {
	d := time.Duration(ms) * time.Millisecond
	if s.continues() && d >= s.Spent.APIDuration {
		return d - s.Spent.APIDuration
	}

	return d
}

// addFetches puts the web fetches of the run on the model of the session:
// they are in the usage of the main loop only, not in the usage by model.
func addFetches(models map[string]ModelUse, model string, n int) {
	if n == 0 {
		return
	}
	m := models[model]
	m.Usage.WebFetches += n
	models[model] = m
}

// claudeSpentByProcess sums by model what each result spent since the one
// before it: what the process spent, subagents included, whatever the session
// spent before. It is false when a result lacks the count.
func claudeSpentByProcess(results []claude.Result) (map[string]ModelUse, float64, bool) {
	models := make(map[string]ModelUse)
	var usd float64
	for _, res := range results {
		if res.ModelUsageSinceLastResult == nil {
			return nil, 0, false
		}
		usd += addModelUsage(models, res.ModelUsageSinceLastResult)
	}

	return models, usd, true
}

// addModelUsage adds the usage and the reported cost of each model to models,
// under the model's id, and returns what they cost together. Sorted, so that
// a sum of floats is the same from run to run.
func addModelUsage(models map[string]ModelUse, usage map[string]claude.ModelUsage) float64 {
	var usd float64
	for _, name := range slices.Sorted(maps.Keys(usage)) {
		u := usage[name]
		id := cmp.Or(u.CanonicalModel, name)
		m := models[id]
		m.Usage = m.Usage.Add(UsageFromClaude(u.Usage()))
		m.Cost = Cost{USD: m.Cost.USD + u.CostUSD, Source: Reported}
		models[id] = m
		usd += u.CostUSD
	}

	return usd
}

// modelSpend is what a model spent: in one API answer, or in a run.
type modelSpend struct {
	model string
	usage Usage
}

// claudeAnswers are the API answers of a run, each a request of its own.
func claudeAnswers(msgs []claude.Message) []modelSpend {
	out := make([]modelSpend, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, modelSpend{model: m.Model, usage: UsageFromClaude(m.Usage)})
	}

	return out
}

// claudeSpends are the usage by model as spends, a model each, in the order
// of the model ids.
func claudeSpends(models map[string]ModelUse) []modelSpend {
	out := make([]modelSpend, 0, len(models))
	for _, model := range slices.Sorted(maps.Keys(models)) {
		out = append(out, modelSpend{model: model, usage: models[model].Usage})
	}

	return out
}

// claudeCost is the cost Claude Code reported for the usage by model. A zero
// for tokens spent is no price — a model Claude Code could not price, behind
// a gateway — and the table here prices them, by model too: a sum by model
// is not a request, so at the short rates.
func claudeCost(models map[string]ModelUse, usd, raw float64, at time.Time) (Usage, Cost, map[string]ModelUse) {
	usage, est, estimated := claudeEstimate(claudeSpends(models), at, Price.Cost)
	if usd == 0 && usage.Total() > 0 {
		est.Raw = raw

		return usage, est, estimated
	}

	return usage, Cost{USD: usd, Source: Reported, Raw: raw}, models
}

// spentModels is models without the ones that spent nothing — the synthetic
// message of a failure — and without a model whose id is not known.
func spentModels(models map[string]ModelUse) map[string]ModelUse {
	maps.DeleteFunc(models, func(id string, m ModelUse) bool {
		return id == "" || m.Usage == (Usage{}) && m.Cost.USD == 0
	})
	if len(models) == 0 {
		return nil
	}

	return models
}

// claudeModel is the id of the run's model: the canonical id of the session's
// model in the usage, or of the model that cost most there, or what the
// session or the spec named.
func claudeModel(session string, usage map[string]claude.ModelUsage, asked string) string {
	if u, ok := usage[session]; ok {
		return cmp.Or(u.CanonicalModel, session)
	}
	best, bestUSD := "", -1.0
	for _, name := range slices.Sorted(maps.Keys(usage)) {
		if u := usage[name]; u.CostUSD > bestUSD {
			best, bestUSD = cmp.Or(u.CanonicalModel, name), u.CostUSD
		}
	}

	return cmp.Or(best, claude.ModelID(cmp.Or(session, asked)))
}

// claudeEstimate prices spends with the table here at a time, each by price
// — Price.RequestCost for an API answer, Price.Cost for a sum — and adds them
// up by model. A model not in the table makes the whole cost Unknown — a part
// of the sum is not the sum — and its own; the others keep theirs.
func claudeEstimate(spends []modelSpend, at time.Time, price func(Price, Usage) float64) (Usage, Cost, map[string]ModelUse) {
	var (
		total   Usage
		usd     float64
		unknown bool
	)
	priced := make(map[string]ModelUse)
	for _, sp := range spends {
		total = total.Add(sp.usage)
		m := priced[sp.model]
		m.Usage = m.Usage.Add(sp.usage)
		if m.Cost.Source == "" {
			m.Cost.Source = Estimated
		}
		if p, ok := PriceAt(claude.ModelID(sp.model), at); ok {
			c := price(p, sp.usage)
			m.Cost.USD += c
			usd += c
		} else if sp.usage.Total() > 0 {
			m.Cost.Source, unknown = Unknown, true
		}
		priced[sp.model] = m
	}
	if unknown {
		return total, Cost{Source: Unknown}, priced
	}

	return total, Cost{USD: usd, Source: Estimated}, priced
}

// sameUSD is how near two sums of costs are the same one, added up in another
// order or rounded to six digits where they were kept: no run costs as little.
const sameUSD = 1e-6

// resolveCost picks the cost of a continued run from the reported figure —
// the session's or the run's depending on the release — what the session had
// spent before, and an estimate from the run's tokens. The estimate is a lower
// bound: the messages carry the output as each one started. The cost never
// goes above what was reported or below zero.
//
//	nothing reported               → 0
//	reported just what was spent   → 0: the session's, and nothing since
//	nothing spent before           → reported
//	reported not over spent        → reported: it cannot be the session's
//	no estimate                    → reported − spent
//	otherwise                      → whichever of reported − spent and reported is nearer the estimate
func resolveCost(reported, spent, est float64) float64 {
	delta := reported - spent
	switch {
	case reported <= 0, spent > 0 && math.Abs(delta) < sameUSD:
		return 0
	case spent <= 0, delta <= 0:
		return reported
	case est <= 0:
		return delta
	case math.Abs(math.Log(delta/est)) <= math.Abs(math.Log(reported/est)):
		return delta
	}

	return reported
}

// claudeFailure is the failure the stream reports, or nil; ended tells that
// its last result is of the end of the run. The kind that
// classifies it is the API's: error.type of the response body, then Claude
// Code's word for the failed call. The terminal reason and the subtype only
// name it: "api_error" there is any failed call, not the API's 5xx.
func claudeFailure(st *claude.Stream, ended bool) *Failure {
	res, apiErr := st.Last(), st.APIError
	if !ended { // the last result is of the turn before
		res = nil
	}
	failed := res != nil && (res.IsError || strings.HasPrefix(res.Subtype, "error"))
	if !failed && (res != nil || apiErr == nil) {
		return nil
	}
	if res != nil && strings.HasPrefix(res.Subtype, "error_max_") {
		// The run met a limit of its own; a call that failed before was of a
		// subagent, and the turn went on.
		apiErr = nil
	}

	var e claude.APIError
	if apiErr != nil {
		e = *apiErr
	}
	if res != nil {
		e.Type = cmp.Or(res.APIErrorType, e.Type)
		e.Status = cmp.Or(res.APIErrorStatus, e.Status)
		errs := slices.DeleteFunc(slices.Clone(res.Errors), func(e string) bool { return strings.TrimSpace(e) == "" })
		e.Message = cmp.Or(strings.Join(errs, "; "), e.Message, res.Text)
	}

	f := FailureFromClaude(e)
	if res != nil {
		if res.TerminalReason == "prompt_too_long" {
			f.Reason = ContextOverflow
		}
		f.Kind = cmp.Or(f.Kind, res.TerminalReason, res.Subtype)
	}
	// Every run reports the window of the subscription; it is what failed
	// the run, and its end dates the failure, only when it refused the call.
	if rl := st.RateLimit; rl != nil && rl.Status == "rejected" && (f.Reason == Quota || f.Reason == RateLimit) {
		f.Reason = Quota
		if rl.ResetsAt > 0 {
			f.ResetAt = time.Unix(rl.ResetsAt, 0)
		}
	}

	return f
}
