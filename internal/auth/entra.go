package auth

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Entra tokens (research.md R12, R13, T100).
//
// Users, managed identities, and other service principals are identified by the
// object ID: "entra:<oid>". The client application (azp in v2 tokens, appid in v1)
// is kept to detect the local agent client.
//
// Entra Agent ID identities are recognised by the facet claims Entra adds to their
// tokens ("Token claims reference for agent IDs", Microsoft Learn, 2026-11):
//
//	xms_act_fct  facts about the actor (azp/appid); space-separated positive integers
//	xms_sub_fct  facts about the subject (sub/oid); same encoding
//	idtyp        "app" for an app-only token, "user" for a delegated one
//
// where facet 11 is AgentIdentity and 13 is an agent's user account. Only one
// shape is accepted: an agent identity acting autonomously, which carries
// idtyp "app" and facet 11 in both xms_act_fct and xms_sub_fct. Its principal is
// the agent identity's application ID, "entra:agent:<azp>", and its caller type is
// always cloud_agent (FR-025). The "agent:" namespace keeps agent principals apart
// from object-ID principals in assignments.
//
// Every other token whose actor is an agent identity is refused, in particular an
// agent acting on behalf of a signed-in user: that token's oid is the user's, and
// accepting it would let an agent act with a developer's assignments. A facet claim
// that isn't a well-formed list of numbers is refused too. The facet claims are
// optional claims on the API's app registration; a deployment that doesn't request
// them gets agent tokens without them, and those are treated as ordinary app-only
// tokens of the agent's service principal ("entra:<oid>"), which hold no
// assignment unless an admin grants one.

const (
	facetAgentIdentity = 11
	facetAgentUser     = 13
)

// AgentPrincipalPrefix is the principal prefix of Entra agent identities.
const AgentPrincipalPrefix = model.IssuerEntra + ":agent:"

func entraPrincipal(c map[string]any) (Identity, error) {
	azp, _ := claimString(c, "azp")
	appid, _ := claimString(c, "appid")
	if azp != "" && appid != "" && !strings.EqualFold(azp, appid) {
		return Identity{}, errors.New("claims \"azp\" and \"appid\" disagree")
	}
	client := azp
	if client == "" {
		client = appid
	}

	act, err := facets(c, "xms_act_fct")
	if err != nil {
		return Identity{}, err
	}
	sub, err := facets(c, "xms_sub_fct")
	if err != nil {
		return Identity{}, err
	}
	actorIsAgent := slices.Contains(act, facetAgentIdentity)
	subjectIsAgent := slices.Contains(sub, facetAgentIdentity) || slices.Contains(sub, facetAgentUser)
	if actorIsAgent || subjectIsAgent {
		return agentPrincipal(c, client, act, sub)
	}

	oid, err := claimString(c, "oid")
	if err != nil {
		return Identity{}, err
	}
	return Identity{Principal: model.IssuerEntra + ":" + strings.ToLower(oid), ClientID: client}, nil
}

// agentPrincipal accepts only an agent identity acting autonomously.
func agentPrincipal(c map[string]any, client string, act, sub []int) (Identity, error) {
	idtyp, _ := claimString(c, "idtyp")
	switch {
	case !slices.Contains(act, facetAgentIdentity):
		return Identity{}, errors.New("agent subject without an agent actor")
	case slices.Contains(sub, facetAgentUser):
		return Identity{}, errors.New("tokens of an agent's user account are not accepted")
	case !slices.Contains(sub, facetAgentIdentity) || idtyp != "app":
		return Identity{}, errors.New("an agent acting for a user is not accepted; only an agent identity's app-only token is")
	case client == "":
		return Identity{}, errors.New("agent token has no azp or appid")
	}
	if _, err := claimString(c, "oid"); err != nil {
		return Identity{}, err
	}
	return Identity{
		Principal:  AgentPrincipalPrefix + strings.ToLower(client),
		ClientID:   client,
		CallerType: model.CallerCloudAgent,
	}, nil
}

// facets parses a multivalued facet claim: space-separated positive integers.
// An absent claim is an empty list; anything else malformed is an error. The
// values are not all odd: a user signed in on a real tenant carried
// xms_sub_fct "3 4" (2026-11-23), which an earlier rule that required odd values
// refused, so that no interactive sign-in was accepted.
func facets(c map[string]any, name string) ([]int, error) {
	v, present := c[name]
	if !present {
		return nil, nil
	}
	s, ok := v.(string)
	if !ok || len(s) > 256 {
		return nil, errors.New("claim \"" + name + "\" is malformed")
	}
	var out []int
	for _, f := range strings.Fields(s) {
		n, err := strconv.Atoi(f)
		if err != nil || n <= 0 {
			return nil, errors.New("claim \"" + name + "\" is malformed")
		}
		out = append(out, n)
	}
	return out, nil
}
