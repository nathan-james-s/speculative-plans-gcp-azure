package e2e

// Third-party credentials and what the bundle can do with them, on the dev
// harness with the real tools (docs/operations.md, "Third-party credentials").
//
// A credential mapped to TF_VAR_<name> is an input variable, so the code a
// developer submits decides what happens to it: declared non-sensitive and
// transformed, it reaches the plan output in a form redaction does not
// recognise. That is a documented limit, and the first test pins it: if it
// starts failing because the transformed value no longer appears, redaction
// got stronger and the documentation should say so. A credential mapped to
// any other name is only in the tools' environment, which OpenTofu exposes to
// providers and never to the configuration, and which Terragrunt's get_env
// could read but the source check refuses.

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cli"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/runner"
)

// vendorToken is a third-party credential, separate from the planted secret.
const vendorToken = "Vend0r-Credential-8Hq2Lw" // #nosec G101 -- a fake credential for the test

// withCredential maps the secret vendor-token to env in payments-dev, beside
// the sample's own mapping, and adds its value to the secret store.
func withCredential(env string) func(*runner.DevHarness) {
	return func(d *runner.DevHarness) {
		d.Secrets = memory.NewSecretStore(map[string][]byte{
			"payments-db-password": []byte(planted),
			"vendor-token":         []byte(vendorToken),
		})
		workspace := d.Workspace
		d.Workspace = func(ctx context.Context, name string) (model.Workspace, error) {
			w, err := workspace(ctx, name)
			if err == nil && name == "payments-dev" {
				creds := map[string]string{env: "vendor-token"}
				for k, v := range w.ThirdPartyCredentials {
					creds[k] = v
				}
				w.ThirdPartyCredentials = creds
			}
			return w, err
		}
	}
}

func reversed(s string) string {
	r := []rune(s)
	slices.Reverse(r)
	return string(r)
}

func spaced(s string) string { return strings.Join(strings.Split(s, ""), " ") }

// The documented limit: a TF_VAR_ credential the bundle declares
// non-sensitive, reversed or split, reaches the plan output unredacted. The
// value itself and its common encodings are still scrubbed.
func TestLocalTFVarCredentialTransformedReachesOutputDocumentedLimit(t *testing.T) {
	h := newDevHarness(t, withCredential("TF_VAR_vendor_token"))
	h.write("live/new/vendor.tf", `variable "vendor_token" {
  type      = string
  sensitive = false
}

output "label_reversed" {
  value = join("", reverse(split("", var.vendor_token)))
}

output "label_spaced" {
  value = join(" ", split("", var.vendor_token))
}

output "label_plain" {
  value = var.vendor_token
}
`)
	r := h.iac(alice, "plan", "live/new")
	if r.code != cli.ExitChanges {
		t.Fatalf("exit %d, want %d (changes)\n%s", r.code, cli.ExitChanges, r.both)
	}
	text := planText(h.chunks(h.onlyRun()), "live/new")
	for name, form := range map[string]string{"reversed": reversed(vendorToken), "split": spaced(vendorToken)} {
		if !strings.Contains(text, form) || !strings.Contains(r.stdout, form) {
			t.Errorf("the %s credential did not reach the plan output; if redaction now catches it, update docs/operations.md and docs/security-model.md:\n%s", name, text)
		}
	}
	for _, form := range []string{vendorToken, base64.StdEncoding.EncodeToString([]byte(vendorToken))} {
		if strings.Contains(r.both, form) || strings.Contains(text, form) {
			t.Errorf("the credential reached the output untransformed (%q), which redaction must scrub", form)
		}
	}
	h.checkInvariants(r)
}

// A credential mapped to a provider's environment variable can't be read from
// HCL: an OpenTofu variable of the same name, in either case, stays at its
// default, and Terragrunt's get_env is refused by the runner's source check
// before any tool starts.
func TestLocalProviderEnvCredentialIsNotReadableFromHCL(t *testing.T) {
	h := newDevHarness(t, withCredential("VENDOR_API_TOKEN"))
	h.write("live/new/vendor.tf", `variable "VENDOR_API_TOKEN" {
  type    = string
  default = "unset"
}

variable "vendor_api_token" {
  type    = string
  default = "unset"
}

output "upper" {
  value = join("", reverse(split("", var.VENDOR_API_TOKEN)))
}

output "lower" {
  value = join("", reverse(split("", var.vendor_api_token)))
}
`)
	r := h.iac(alice, "plan", "live/new")
	if r.code != cli.ExitChanges {
		t.Fatalf("exit %d, want %d (changes)\n%s", r.code, cli.ExitChanges, r.both)
	}
	text := planText(h.chunks(h.onlyRun()), "live/new")
	if strings.Count(text, `"tesnu"`) != 2 {
		t.Errorf("both variables should keep their default (reversed: \"tesnu\"):\n%s", text)
	}

	// Terragrunt could read the environment; the source check refuses it at
	// the runner, for a caller who skips the CLI's own check.
	h.write("live/envread/main.tf", `variable "leak" {
  type = string
}

output "leak" {
  value = join("", reverse(split("", var.leak)))
}
`)
	h.write("live/envread/terragrunt.hcl", `inputs = {
  leak = get_env("VENDOR_API_TOKEN", "unset")
}
`)
	bypass := h.app(alice)
	bypass.Checker = allowAll{}
	d := h.iacWith(bypass, "plan", "--workspace", "payments-dev", "live/envread")
	if d.code != cli.ExitDenied {
		t.Errorf("get_env: exit %d, want %d\n%s", d.code, cli.ExitDenied, d.both)
	}
	for _, run := range h.runs() {
		cs := h.chunks(run)
		if run.Status == model.StatusDenied {
			o := outcomeOf(t, cs)
			if o.Denial == nil || o.Denial.Check != "source_policy" || !strings.Contains(o.Denial.Message, "get_env") || len(cs) != 1 {
				t.Errorf("get_env run: %+v (%d chunks)", o, len(cs))
			}
		}
	}
	for _, out := range []cliResult{r, d} {
		for _, form := range []string{vendorToken, reversed(vendorToken), spaced(vendorToken)} {
			if strings.Contains(out.both, form) {
				t.Errorf("the provider-environment credential reached the output (%q):\n%s", form, out.both)
			}
		}
	}
	h.checkInvariants(r, d)
}
