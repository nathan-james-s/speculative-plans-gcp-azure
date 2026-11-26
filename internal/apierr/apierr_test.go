package apierr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestEveryContractCheckHasAStatus(t *testing.T) {
	// The enum in the OpenAPI contract is the source of truth.
	raw, err := os.ReadFile("../../specs/001-speculative-plan-platform/contracts/plan-api.openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)check:\s+type: string\s+enum: \[([^\]]+)\]`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("check enum not found in the contract")
	}
	var contract []string
	for _, c := range strings.Split(string(m[1]), ",") {
		contract = append(contract, strings.TrimSpace(c))
	}
	if len(contract) != len(statusFor) {
		t.Errorf("contract has %d checks, code has %d", len(contract), len(statusFor))
	}
	for _, c := range contract {
		if _, ok := statusFor[Check(c)]; !ok {
			t.Errorf("check %q is in the contract but has no status in code", c)
		}
	}
}

func TestWriteProblem(t *testing.T) {
	p := New(CheckSourcePolicy, "Source policy denied the bundle", "Remove run_cmd.").
		WithFindings([]Finding{{File: "terragrunt.hcl", Line: 3, Rule: "terragrunt.run_cmd", Message: "run_cmd is not allowed"}})
	rec := httptest.NewRecorder()
	Write(rec, httptest.NewRequest(http.MethodPost, "/v1/runs", nil), quiet, fmt.Errorf("wrapped: %w", p))

	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("content type = %q", ct)
	}
	var got Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Check != CheckSourcePolicy || got.Status != 422 || len(got.Findings) != 1 || got.Findings[0].Line != 3 {
		t.Errorf("body = %+v", got)
	}
}

func TestWriteHidesInternalErrors(t *testing.T) {
	rec := httptest.NewRecorder()
	Write(rec, httptest.NewRequest(http.MethodGet, "/v1/runs/x", nil), quiet, errors.New("table storage: key=hunter2 denied"))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "table storage") {
		t.Errorf("internal error text leaked to the caller: %s", rec.Body.String())
	}
}

func TestUnauthorizedSetsChallenge(t *testing.T) {
	rec := httptest.NewRecorder()
	Write(rec, httptest.NewRequest(http.MethodGet, "/v1/whoami", nil), quiet, New(CheckAuthentication, "Sign in required", ""))
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("status %d, challenge %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}

func TestWithFindingsDoesNotMutate(t *testing.T) {
	base := New(CheckBundleValidation, "Bundle rejected", "")
	_ = base.WithFindings([]Finding{{File: "a"}})
	if len(base.Findings) != 0 {
		t.Error("WithFindings changed the original problem")
	}
}
