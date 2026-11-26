// Package apierr is the Plan API's error type: an RFC 9457 problem document with a
// `check` field naming the check that denied the request (FR-046).
//
// Detail text is shown to callers. It says what was denied and what to do about it,
// and it must never contain protected data such as state content or secret values.
package apierr

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
)

// Check names the check that produced an error. The values match the `check` enum
// in the OpenAPI contract.
type Check string

const (
	CheckAuthentication      Check = "authentication"
	CheckAuthorization       Check = "authorization"
	CheckOperationNotAllowed Check = "operation_not_allowed"
	CheckQuota               Check = "quota"
	CheckRateLimit           Check = "rate_limit"
	CheckBundleValidation    Check = "bundle_validation"
	CheckNotOnboarded        Check = "not_onboarded"
	CheckSourcePolicy        Check = "source_policy"
	CheckLocationRule        Check = "location_rule"
	CheckPlanPolicy          Check = "plan_policy"
	CheckNotFound            Check = "not_found"
	CheckNotReady            Check = "not_ready"
	// CheckInternal is an internal error (HTTP 500): the platform failed, not
	// the request. It names no cause.
	CheckInternal Check = "internal"
)

var statusFor = map[Check]int{
	CheckAuthentication:      http.StatusUnauthorized,
	CheckAuthorization:       http.StatusForbidden,
	CheckOperationNotAllowed: http.StatusForbidden,
	CheckQuota:               http.StatusTooManyRequests,
	CheckRateLimit:           http.StatusTooManyRequests,
	CheckBundleValidation:    http.StatusUnprocessableEntity,
	CheckNotOnboarded:        http.StatusUnprocessableEntity,
	CheckSourcePolicy:        http.StatusUnprocessableEntity,
	CheckLocationRule:        http.StatusUnprocessableEntity,
	CheckPlanPolicy:          http.StatusUnprocessableEntity,
	CheckNotFound:            http.StatusNotFound,
	CheckNotReady:            http.StatusConflict,
	CheckInternal:            http.StatusInternalServerError,
}

// Finding points at one place in submitted code that a check rejected.
type Finding struct {
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// Problem is an error a caller can act on.
type Problem struct {
	Title    string    `json:"title"`
	Status   int       `json:"status"`
	Check    Check     `json:"check"`
	Detail   string    `json:"detail,omitempty"`
	Findings []Finding `json:"findings,omitempty"`
}

func (p *Problem) Error() string {
	if p.Detail == "" {
		return fmt.Sprintf("%s: %s", p.Check, p.Title)
	}
	return fmt.Sprintf("%s: %s: %s", p.Check, p.Title, p.Detail)
}

// New builds a Problem for a check. The HTTP status is derived from the check.
func New(check Check, title, detail string) *Problem {
	status, ok := statusFor[check]
	if !ok {
		status = http.StatusInternalServerError
	}
	return &Problem{Title: title, Status: status, Check: check, Detail: detail}
}

// WithFindings returns a copy of the problem carrying findings.
func (p *Problem) WithFindings(f []Finding) *Problem {
	cp := *p
	cp.Findings = append([]Finding(nil), f...)
	return &cp
}

// Write sends err as a problem document. An error that isn't a Problem is logged
// and reported as an opaque 500, so internal details never reach the caller.
func Write(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	var p *Problem
	if !errors.As(err, &p) {
		log.ErrorContext(r.Context(), "internal error", "error", err, "method", r.Method, "path", r.URL.Path)
		p = &Problem{Title: "Internal error", Status: http.StatusInternalServerError, Check: CheckInternal}
	}
	w.Header().Set("Content-Type", "application/problem+json")
	if p.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	w.WriteHeader(p.Status)
	if encErr := json.NewEncoder(w).Encode(p); encErr != nil {
		log.ErrorContext(r.Context(), "writing problem response", "error", encErr)
	}
}

// NewLogger returns the process logger: structured JSON on stderr.
func NewLogger(component string) *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("component", component)
}
