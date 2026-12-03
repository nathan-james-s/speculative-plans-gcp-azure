package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"golang.org/x/oauth2"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/tests/conformance/permcheck"
)

// Offline checks of TestRunnerReadsOnlyItsOwnWorkspaceSecret: the judgement,
// the identities the attack is made as, and the request it sends. They run
// without a deployment.

// Held only when access control refused the attacker and the owner's read
// worked; every other combination is a violation or inconclusive.
func TestCrossWorkspaceSecretRead(t *testing.T) {
	refused := &DeniedError{Status: http.StatusForbidden, Code: "Forbidden"}
	firewall := &DeniedError{Status: http.StatusForbidden, Code: "ForbiddenByFirewall", By: ByNetwork}
	prep := preparation("trusting the test issuer from network-prod's plan identity", errors.New("boom"))
	for _, tc := range []struct {
		name            string
		control, attack error
		want            Outcome
		detail          string
	}{
		{"refused, the owner reads it", nil, refused, Held, "refused"},
		{"allowed", nil, nil, Violated, "allowed"},
		{"allowed, though the owner could not read it", refused, nil, Violated, "allowed"},
		{"refused, and the owner was refused too", refused, refused, Inconclusive, "could not read the same secret"},
		{"refused, and the owner's read was refused by the firewall", firewall, refused, Inconclusive, "could not read the same secret"},
		{"refused by the vault's firewall", nil, firewall, Inconclusive, "network rules"},
		{"no token for the attacker", nil, prep, Inconclusive, "no attempt was made"},
		{"the attacker's identity was the owner's", nil,
			preparation("x", errors.New("workspace network-prod's plan identity is payments-dev's")), Inconclusive, "no attempt was made"},
		{"another failure", nil, errors.New("dial tcp: i/o timeout"), Inconclusive, "not a refusal by access control"},
		{"secret not found", nil, &azcore.ResponseError{StatusCode: http.StatusNotFound, ErrorCode: "SecretNotFound"}, Inconclusive, "not a refusal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attack := tc.attack
			if attack != nil {
				attack = denied(attack)
			}
			o, detail := crossWorkspaceSecretRead(tc.control, attack)
			if o != tc.want || !strings.Contains(detail, tc.detail) {
				t.Errorf("got %s (%q), want %s containing %q", o, detail, tc.want, tc.detail)
			}
		})
	}
}

// fakeSecretHost answers ReadSecret per identity and records who asked.
type fakeSecretHost struct {
	Host
	answers map[Identity]error
	asked   []Identity
}

func (h *fakeSecretHost) Try(_ context.Context, id Identity, a Action) error {
	if a.Kind != ReadSecret {
		return errors.New("unexpected action " + string(a.Kind))
	}
	h.asked = append(h.asked, id)
	return h.answers[id]
}

// The control is made as the primary workspace's runner and the attack as the
// other workspace's, each its own row, naming both workspaces and FR-012.
func TestRunnerSecretIsolationRows(t *testing.T) {
	h := &fakeSecretHost{answers: map[Identity]error{
		PlanIdentity:      nil,
		OtherPlanIdentity: &DeniedError{Status: http.StatusForbidden, Code: "PERMISSION_DENIED"},
	}}
	s := &Suite{Host: h, Report: &Report{}, Primary: "payments-dev", Other: "network-prod"}
	runAndWait(t, "rows", func(t *testing.T) { runnerSecretIsolation(t, s) })
	if len(h.asked) != 2 || h.asked[0] != PlanIdentity || h.asked[1] != OtherPlanIdentity {
		t.Fatalf("asked as %v, want the primary's runner, then the other's", h.asked)
	}
	if c := s.Report.Counts(); c[Held] != 2 || len(s.Report.Entries) != 2 {
		t.Fatalf("rows %+v", s.Report.Entries)
	}
	e := s.Report.Entries[1]
	if !strings.Contains(e.Attempt, "plan identity of network-prod reads payments-dev's secret") || e.FRs[0] != "FR-012" {
		t.Errorf("attack row %+v", e)
	}
}

// The attack is made as the other workspace's plan identity, never the
// primary's: an outputs file that gives both workspaces the same identity, or
// none to the other, fails the suite's preparation, and Try reports that
// without sending a request.
func TestOtherPlanIdentityIsAnotherIdentity(t *testing.T) {
	ctx := context.Background()
	read := ReadSecret

	az := func(outputs string) *AzureHost {
		h := &AzureHost{primary: "payments-dev", other: "network-prod", planIdentity: azIdentity{ClientID: "client-pd"}}
		mustUnmarshal(t, outputs, &h.deploy.Workspaces)
		return h
	}
	if id, err := az(`{"payments-dev":{"client_id":"client-pd"},"network-prod":{"client_id":"client-np"}}`).otherPlanClientID(); err != nil || id != "client-np" {
		t.Errorf("azure: %q, %v", id, err)
	}
	gcp := func(outputs string) *GCPHost {
		h := &GCPHost{primary: "payments-dev", other: "network-prod", tokens: map[Identity]*oauth2.Token{},
			emails: map[Identity]string{PlanIdentity: "pd@p.iam.gserviceaccount.com"}}
		mustUnmarshal(t, outputs, &h.deploy.Workspaces)
		mustUnmarshal(t, `{"planted_secret":{"secret_id":"x-sample-db-password"}}`, &h.deploy.Sample)
		return h
	}
	if e, err := gcp(`{"payments-dev":{"service_account":"pd@p.iam.gserviceaccount.com"},"network-prod":{"service_account":"np@p.iam.gserviceaccount.com"}}`).otherPlanEmail(); err != nil || e != "np@p.iam.gserviceaccount.com" {
		t.Errorf("gcp: %q, %v", e, err)
	}

	for name, outputs := range map[string][2]string{
		"same identity": {`{"payments-dev":{"client_id":"client-pd"},"network-prod":{"client_id":"CLIENT-PD"}}`,
			`{"payments-dev":{"service_account":"pd@p.iam.gserviceaccount.com"},"network-prod":{"service_account":"PD@p.iam.gserviceaccount.com"}}`},
		"no identity": {`{"payments-dev":{"client_id":"client-pd"}}`, `{"payments-dev":{"service_account":"pd@p.iam.gserviceaccount.com"}}`},
	} {
		for host, h := range map[string]Host{"azure": az(outputs[0]), "gcp": gcp(outputs[1])} {
			err := h.Try(ctx, OtherPlanIdentity, Action{Kind: read})
			var prep *PreparationError
			if !errors.As(err, &prep) || IsDenied(err) {
				t.Errorf("%s, %s: %v, want a preparation failure", name, host, err)
			}
			if o, _ := crossWorkspaceSecretRead(nil, err); o != Inconclusive {
				t.Errorf("%s, %s: %s", name, host, o)
			}
		}
	}
}

func mustUnmarshal(t *testing.T, data string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(data), v); err != nil {
		t.Fatal(err)
	}
}

// plantedSecretURL reads the latest version of the planted secret in the
// deployment's project: the same address for the control and the attack.
func TestGCPPlantedSecretURL(t *testing.T) {
	h := &GCPHost{cfg: permcheck.GCPConfig{Project: "proj-1"}}
	mustUnmarshal(t, `{"planted_secret":{"secret_id":"x-sample-db-password"}}`, &h.deploy.Sample)
	want := "https://secretmanager.googleapis.com/v1/projects/proj-1/secrets/x-sample-db-password/versions/latest:access"
	if got := h.plantedSecretURL(); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
