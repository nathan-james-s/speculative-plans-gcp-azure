package auth

import (
	"errors"
	"slices"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Caller types the token decides (research.md R12, FR-024, FR-025).
//
//   - A developer acting through a local agent is recorded as local_agent. On the
//     Azure host the token shows it: it was issued to the agent client application
//     (AgentClient). On the GCP host every developer token comes from the same gcloud
//     client, so the agent declares itself with the CallerTypeHeader (DeclaredAgent).
//     Either way it is a governance marker, not a boundary: a local agent has the
//     developer's access and is only made identifiable in the audit trail.
//   - Tokens that can only belong to a cloud agent (GitHub Actions tokens and Entra
//     agent identities) fix the caller type to cloud_agent, whatever an assignment
//     says, so a mis-typed assignment can never give them developer operations.
//
// A declaration can only make a developer more specific. It can't remove the agent
// client marker, and it never changes the type of a cloud agent or service caller:
// the authorizer applies it only where the assignment says developer.

// CallerTypeHeader is the request header a local agent sends to declare itself.
// Its only accepted values are "local_agent" and "developer".
const CallerTypeHeader = "Specplan-Caller-Type"

// ErrBadDeclaration is returned for an unusable caller-type declaration.
var ErrBadDeclaration = errors.New("caller type declaration must be one Specplan-Caller-Type header with value local_agent or developer")

// LocalAgent reports whether a developer principal is acting through a local agent,
// by token or by declaration.
func (id Identity) LocalAgent() bool { return id.AgentClient || id.DeclaredAgent }

// Declare applies the CallerTypeHeader values of a request to an identity.
// No header leaves the identity as it is. More than one header, or any value other
// than local_agent or developer, is refused rather than guessed at. Declaring
// developer is accepted and changes nothing: it can't undo the agent client marker.
func Declare(id Identity, values []string) (Identity, error) {
	switch len(values) {
	case 0:
		return id, nil
	case 1:
	default:
		return id, ErrBadDeclaration
	}
	switch model.CallerType(strings.TrimSpace(values[0])) {
	case model.CallerLocalAgent:
		id.DeclaredAgent = true
	case model.CallerDeveloper:
	default:
		return id, ErrBadDeclaration
	}
	return id, nil
}

// isAgentClient reports whether a token's client application is a configured agent
// client. Client IDs are GUIDs on Entra and numeric strings on Google, so case is
// ignored: a configuration written in upper case still matches.
func isAgentClient(clientID string, agentClients []string) bool {
	return clientID != "" && slices.ContainsFunc(agentClients, func(a string) bool { return strings.EqualFold(a, clientID) })
}
