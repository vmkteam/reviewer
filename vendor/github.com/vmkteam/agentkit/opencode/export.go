package opencode

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// ExportArgs are the arguments that print a session as JSON: the model of a run
// is there and not in its events, and the rules of the session. The session
// goes as the last argument; Spec keeps an id that would be a flag out.
func ExportArgs(session string) []string {
	return []string{"session", "export", "--sanitize", standalone, session}
}

// NoSession reports whether the stderr of a failed ExportArgs says the session
// is not there. A run with --session would not say it: it makes an empty
// session under the id.
func NoSession(stderr string) bool {
	return strings.Contains(stderr, "Session not found")
}

type exportModel struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
}

func (m exportModel) name() string {
	if m.ID == "" {
		return ""
	}

	return strings.Trim(m.ProviderID+"/"+m.ID, "/")
}

// ExportModel reads the model, provider/model, out of the output of ExportArgs:
// the model of the last answer — a continued session may have switched — or
// else the one the session was started with. A session that names none is an
// empty model, not an error.
func ExportModel(out []byte) (string, error) {
	var doc struct {
		Info struct {
			Model exportModel `json:"model"`
		} `json:"info"`
		Messages []struct {
			Model exportModel `json:"model"`
		} `json:"messages"`
	}
	if !parse.Decode(out, &doc) {
		return "", errors.New("opencode: the export is not JSON")
	}
	for i := len(doc.Messages) - 1; i >= 0; i-- {
		if m := doc.Messages[i].Model.name(); m != "" {
			return m, nil
		}
	}

	return doc.Info.Model.name(), nil
}

// ExportRules reads the rules of the session out of the output of ExportArgs:
// those Client.CreateSession or UpdateSession gave it, or its parent; none for
// a session of a run. Unlike the rest here it is strict: rules it could not
// read are an error, not no rules.
func ExportRules(out []byte) ([]Rule, error) {
	var doc struct {
		Info *struct {
			Permissions []Rule `json:"permissions"`
		} `json:"info"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("opencode: the rules of the export: %w", err)
	}
	if doc.Info == nil {
		return nil, errors.New("opencode: the rules of the export: no session in it")
	}

	return doc.Info.Permissions, nil
}
