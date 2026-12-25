package claude

import (
	"encoding/json"
	"io"
	"time"
)

// Status is what a statusline command reads on stdin. Claude Code runs the
// command when the session starts and after each answer, and cancels a run
// that a newer one overtakes. Raw is the input as it came, for the fields not
// here.
type Status struct {
	SessionID      string    `json:"session_id"`
	SessionName    string    `json:"session_name"` // --name, /rename or the generated title; none before either
	PromptID       string    `json:"prompt_id"`    // none before the first prompt
	TranscriptPath string    `json:"transcript_path"`
	Cwd            string    `json:"cwd"`
	Version        string    `json:"version"` // of Claude Code
	Model          ModelName `json:"model"`
	Effort         struct {
		Level string `json:"level"` // none for a model without effort
	} `json:"effort"`
	Workspace struct {
		CurrentDir string   `json:"current_dir"`
		ProjectDir string   `json:"project_dir"` // where the session started
		AddedDirs  []string `json:"added_dirs"`
	} `json:"workspace"`
	Cost struct {
		// TotalCostUSD is Claude Code's estimate at list prices; it starts
		// over at /clear, which starts a new session.
		TotalCostUSD       float64 `json:"total_cost_usd"`
		TotalDurationMS    int64   `json:"total_duration_ms"`
		TotalAPIDurationMS int64   `json:"total_api_duration_ms"`
	} `json:"cost"`
	ContextWindow struct {
		Size int `json:"context_window_size"`
		// UsedPercentage is nil before the first answer.
		UsedPercentage    *float64 `json:"used_percentage"`
		TotalInputTokens  int      `json:"total_input_tokens"` // cache reads and writes included
		TotalOutputTokens int      `json:"total_output_tokens"`
	} `json:"context_window"`
	// RateLimits are the windows of a subscription, from the first answer on;
	// none with an API key.
	RateLimits StatusLimits `json:"rate_limits"`

	Raw json.RawMessage `json:"-"`
}

// StatusLimits are the rate-limit windows of a subscription; a window is nil
// when Claude Code does not report it, or after it resets.
type StatusLimits struct {
	FiveHour *StatusLimit `json:"five_hour"`
	SevenDay *StatusLimit `json:"seven_day"`
}

// StatusLimit is a rate-limit window.
type StatusLimit struct {
	UsedPercentage float64 `json:"used_percentage"` // 0 to 100
	ResetsAt       int64   `json:"resets_at"`       // Unix seconds
}

// limitUsedUp is the used percentage of a window that takes no more requests.
const limitUsedUp = 100

// Resets is when the window starts over; zero when it does not say.
func (l StatusLimit) Resets() time.Time {
	if l.ResetsAt == 0 {
		return time.Time{}
	}

	return time.Unix(l.ResetsAt, 0)
}

// IsUsedUp reports whether the window takes no more requests until it resets.
func (l StatusLimit) IsUsedUp() bool {
	return l.UsedPercentage >= limitUsedUp
}

// UsedUpUntil is when the subscription takes requests again: the latest reset
// of the windows that are used up; zero when none is.
func (r StatusLimits) UsedUpUntil() time.Time {
	var until time.Time
	for _, l := range []*StatusLimit{r.FiveHour, r.SevenDay} {
		if l != nil && l.IsUsedUp() && l.Resets().After(until) {
			until = l.Resets()
		}
	}

	return until
}

// ReadStatus reads the input of a statusline command. A field of another type
// than here is left empty rather than failing the rest.
func ReadStatus(r io.Reader) (Status, error) {
	var s Status
	raw, err := readInput(r, "statusline", &s)
	if err != nil {
		return Status{}, err
	}
	s.Raw = raw

	return s, nil
}
