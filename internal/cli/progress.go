package cli

import (
	"encoding/json"
	"fmt"
	"strings"
)

// progressLine turns a progress chunk body into one line of text. The runner
// writes a small JSON object (phase, address, action, counts, exit code); any
// other body is shown as it is.
func progressLine(body string) string {
	body = strings.TrimRight(body, "\n")
	var p struct {
		Phase   string `json:"phase"`
		Address string `json:"address"`
		Action  string `json:"action"`
		Count   int    `json:"count"`
		Counts  *struct {
			Add, Change, Destroy, Import int
		} `json:"counts"`
		ExitCode *int `json:"exit_code"`
		Elapsed  int  `json:"elapsed_s"`
	}
	if !strings.HasPrefix(body, "{") || json.Unmarshal([]byte(body), &p) != nil || p.Phase == "" {
		return body
	}
	switch p.Phase {
	case "start":
		return "starting"
	case "validate":
		return "checking the code (tofu validate, with no credentials)"
	case "planning":
		if p.Elapsed > 0 {
			return fmt.Sprintf("planning (%d s)", p.Elapsed)
		}
		return "planning"
	case "refresh":
		return fmt.Sprintf("refreshed %d resources", p.Count)
	case "plan", "drift":
		verb := "will " + p.Action
		if p.Phase == "drift" {
			verb = "changed outside OpenTofu (" + p.Action + ")"
		}
		return sanitize(p.Address) + " " + sanitize(verb)
	case "summary":
		if p.Counts != nil {
			return fmt.Sprintf("%d to add, %d to change, %d to destroy, %d to import",
				p.Counts.Add, p.Counts.Change, p.Counts.Destroy, p.Counts.Import)
		}
	case "done":
		if p.ExitCode != nil {
			return fmt.Sprintf("done (exit code %d)", *p.ExitCode)
		}
		return "done"
	}
	return sanitize(p.Phase)
}
