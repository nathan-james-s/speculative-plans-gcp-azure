package auth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/auth/authtest"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

const agentApp = "11112222-BBBB-3333-cccc-4444dddd5555"

// agentClaims is an app-only token of an Entra agent identity acting autonomously,
// shaped like Microsoft's published example (v1, appid, facets with extra values).
func agentClaims(is *authtest.Issuer) map[string]any {
	c := is.Claims(aud, "bbbbbbbb-1111-2222-3333-cccccccccccc")
	c["appid"] = agentApp
	c["oid"] = "aaaaaaaa-0000-1111-2222-bbbbbbbbbbbb"
	c["idtyp"] = "app"
	c["xms_act_fct"] = "3 9 11"
	c["xms_sub_fct"] = "9 3 11"
	c["xms_par_app_azp"] = "00000000-0000-0000-0000-0000000000b1"
	return c
}

func TestEntraAgentIdentity(t *testing.T) {
	is := authtest.New(t)
	// Even if the agent's app ID were configured as a local agent client, it stays a
	// cloud agent.
	v := newVerifier(t, is, model.IssuerEntra, auth.Options{AgentClientIDs: []string{agentApp}})
	ctx := context.Background()
	want := "entra:agent:11112222-bbbb-3333-cccc-4444dddd5555"

	v1 := agentClaims(is)
	v2 := agentClaims(is)
	delete(v2, "appid")
	v2["azp"] = agentApp
	v2["xms_act_fct"], v2["xms_sub_fct"] = "11", "11"
	for name, c := range map[string]map[string]any{"v1": v1, "v2": v2} {
		id, err := v.Verify(ctx, is.Sign(t, c, ""))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if id.Principal != want || id.CallerType != model.CallerCloudAgent || id.AgentClient || id.LocalAgent() {
			t.Errorf("%s: identity %+v", name, id)
		}
	}

	// An ordinary app-only token (a managed identity, a service caller) is still
	// identified by its object ID and has no fixed caller type.
	sp := is.Claims(aud, "s")
	sp["oid"], sp["azp"], sp["idtyp"] = "SP-OID", "some-app", "app"
	if id, err := v.Verify(ctx, is.Sign(t, sp, "")); err != nil || id.Principal != "entra:sp-oid" || id.CallerType != "" {
		t.Errorf("service principal: %+v, %v", id, err)
	}
}

// Any other agent token shape is refused rather than mapped to someone.
func TestEntraAgentTokenShapesRefused(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerEntra, auth.Options{})
	ctx := context.Background()
	with := func(changes map[string]any) map[string]any {
		c := agentClaims(is)
		for k, val := range changes {
			if val == nil {
				delete(c, k)
			} else {
				c[k] = val
			}
		}
		return c
	}
	cases := map[string]map[string]any{
		// The agent acting for a developer: oid is the developer's. Accepting it
		// would give the agent the developer's assignments, generate included.
		"on behalf of a user":      with(map[string]any{"idtyp": "user", "xms_sub_fct": nil, "oid": "developer-oid", "scp": "access"}),
		"agent's user account":     with(map[string]any{"idtyp": "user", "xms_sub_fct": "13"}),
		"agent user facet with 11": with(map[string]any{"xms_sub_fct": "11 13"}),
		"no identity type":         with(map[string]any{"idtyp": nil}),
		"wrong identity type":      with(map[string]any{"idtyp": "device"}),
		"agent subject, no actor":  with(map[string]any{"xms_act_fct": nil}),
		"actor not an agent":       with(map[string]any{"xms_act_fct": "3 9"}),
		"no client":                with(map[string]any{"appid": nil}),
		"no object id":             with(map[string]any{"oid": nil}),
		"facet not a string":       with(map[string]any{"xms_act_fct": float64(11)}),
		"facet list":               with(map[string]any{"xms_act_fct": []any{"11"}}),
		"facet not numeric":        with(map[string]any{"xms_sub_fct": "AgentIdentity"}),
		"facet zero":               with(map[string]any{"xms_sub_fct": "0 11"}),
		"facet negative":           with(map[string]any{"xms_act_fct": "-11 11"}),
		"azp and appid disagree":   with(map[string]any{"azp": "another-app"}),
		"facet on a user token too": func() map[string]any {
			c := is.Claims(aud, "s")
			c["oid"] = "dev"
			c["xms_sub_fct"] = "garbage"
			return c
		}(),
	}
	for name, c := range cases {
		if _, err := v.Verify(ctx, is.Sign(t, c, "")); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}

	// The generic checks hold for agent tokens.
	other := authtest.New(t)
	wrongAud := agentClaims(is)
	wrongAud["aud"] = "api://other"
	expired := agentClaims(is)
	expired["exp"] = time.Now().Add(-time.Minute).Unix()
	for name, tok := range map[string]string{
		"wrong audience":          is.Sign(t, wrongAud, ""),
		"expired":                 is.Sign(t, expired, ""),
		"alg none":                unsigned(t, agentClaims(is)),
		"key from another issuer": other.Sign(t, agentClaims(is), ""),
	} {
		if _, err := v.Verify(ctx, tok); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
}

// A user who signs in interactively gets a delegated token whose facet claims
// include an even value and which has no idtyp claim. Seen on a real tenant on
// 2026-11-23; requiring odd facets refused every such sign-in.
func TestEntraUserTokenWithEvenFacet(t *testing.T) {
	is := authtest.New(t)
	v := newVerifier(t, is, model.IssuerEntra, auth.Options{})
	c := is.Claims(aud, "user-sub")
	c["oid"], c["azp"], c["ver"] = "Developer-OID", "cli-client", "2.0"
	c["scp"], c["roles"] = "access_as_user", []any{"caller"}
	c["xms_act_fct"], c["xms_sub_fct"] = "3 9", "3 4"
	id, err := v.Verify(context.Background(), is.Sign(t, c, ""))
	if err != nil {
		t.Fatalf("a user's delegated token was refused: %v", err)
	}
	if id.Principal != "entra:developer-oid" || id.ClientID != "cli-client" || id.CallerType != "" {
		t.Errorf("identity %+v, want the user's object ID, the CLI's client, and no forced caller type", id)
	}
}
