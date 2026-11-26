package auth

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// GitHub Actions OIDC tokens (T094, research.md R12).
//
// The principal is "github:<repository owner id>/<repository id>". The numeric IDs
// survive renames and transfers and can't be reclaimed by whoever registers a freed
// name, so a repository is never matched on its name. Names are only checked for
// consistency: the subject must describe the same repository as the ID claims, or
// the token is refused.
//
// Two subject formats are accepted, both from GitHub's default subject template:
//
//	legacy     repo:<owner>/<repo>:<context>
//	immutable  repo:<owner>@<owner id>/<repo>@<repo id>:<context>
//
// where <context> is "ref:<ref>", "environment:<name>", or "pull_request". The
// immutable IDs in the subject must equal the repository_owner_id and
// repository_id claims. A legacy subject's names must equal the repository claim,
// which is then required. Any other subject (an organisation's customised template,
// or GitHub's withdrawn "<name>-<id>" form) is refused: an unknown shape is never
// guessed at.
//
// The sha claim, the commit the workflow run is for, becomes the identity's
// Commit when it is a whole lowercase commit ID. A GitHub caller's drift upload is
// recorded for a workspace only when its commit is that one, and only when the
// token's ref and event_name claims (the identity's Ref and Event) show a branch
// and not a pull request (internal/api/drift.go).

// maxSubject bounds the subject claim; a ref may be up to 255 bytes on its own.
const maxSubject = 1024

var (
	githubOwnerName = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	githubRepoName  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	githubSHA       = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// githubCommit is the token's sha claim when it is a whole lowercase commit ID:
// SHA-1 (40 hex characters) or SHA-256 (64). Anything else is not a commit the
// platform can compare, so it is dropped rather than guessed at, and the caller
// has no verified commit.
func githubCommit(c map[string]any) string {
	sha, _ := c["sha"].(string)
	if !githubSHA.MatchString(sha) {
		return ""
	}
	return sha
}

func githubPrincipal(c map[string]any) (Identity, error) {
	owner, err := claimID(c, "repository_owner_id")
	if err != nil {
		return Identity{}, err
	}
	repo, err := claimID(c, "repository_id")
	if err != nil {
		return Identity{}, err
	}
	sub, _ := c["sub"].(string)
	if err := checkGitHubSubject(sub, c, owner, repo); err != nil {
		return Identity{}, err
	}
	return Identity{Principal: model.IssuerGitHub + ":" + owner + "/" + repo, CallerType: model.CallerCloudAgent,
		Commit: githubCommit(c), Ref: githubRef(c), Event: githubEvent(c)}, nil
}

var githubEventName = regexp.MustCompile(`^[a-z_]{1,64}$`)

// githubRef is the token's ref claim when it is a plausible Git ref: refs/...,
// at most 255 bytes, no control characters or spaces. Anything else is dropped,
// and the caller has no verified ref.
func githubRef(c map[string]any) string {
	ref, _ := c["ref"].(string)
	if !strings.HasPrefix(ref, "refs/") || len(ref) > 255 || strings.ContainsFunc(ref, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return ""
	}
	return ref
}

// githubEvent is the token's event_name claim when it is a well-formed event
// name, or empty.
func githubEvent(c map[string]any) string {
	ev, _ := c["event_name"].(string)
	if !githubEventName.MatchString(ev) {
		return ""
	}
	return ev
}

// checkGitHubSubject checks that the subject has a known format and names the same
// repository as the claims. ownerID and repoID are canonical decimal strings.
func checkGitHubSubject(sub string, c map[string]any, ownerID, repoID string) error {
	if sub == "" || len(sub) > maxSubject || strings.ContainsAny(sub, "\x00\r\n") {
		return errors.New("claim \"sub\" is missing or malformed")
	}
	rest, ok := strings.CutPrefix(sub, "repo:")
	if !ok {
		return errors.New("subject is not in a recognised GitHub format")
	}
	repoPart, context, ok := strings.Cut(rest, ":")
	if !ok || !knownContext(context) {
		return errors.New("subject is not in a recognised GitHub format")
	}
	ownerPart, repoNamePart, ok := strings.Cut(repoPart, "/")
	if !ok {
		return errors.New("subject is not in a recognised GitHub format")
	}
	ownerName, subOwnerID, ownerHasID := strings.Cut(ownerPart, "@")
	repoName, subRepoID, repoHasID := strings.Cut(repoNamePart, "@")
	if ownerHasID != repoHasID {
		return errors.New("subject mixes the legacy and immutable formats")
	}
	if !githubOwnerName.MatchString(ownerName) || !githubRepoName.MatchString(repoName) {
		return errors.New("subject names an invalid owner or repository")
	}
	if ownerHasID {
		// Immutable format: the IDs in the subject are authoritative and must be
		// the ones the principal is built from.
		if subOwnerID != ownerID || subRepoID != repoID {
			return errors.New("subject IDs do not match repository_owner_id and repository_id")
		}
	}
	// The repository claim is the token's own statement of the repository name. A
	// legacy subject has no IDs, so it must agree with that claim; an immutable
	// one must too, when the claim is present.
	fullName, err := claimString(c, "repository")
	switch {
	case err != nil && !ownerHasID:
		return errors.New("claim \"repository\" is required with a legacy subject")
	case err == nil && !strings.EqualFold(fullName, ownerName+"/"+repoName):
		return fmt.Errorf("subject repository does not match the repository claim")
	}
	if o, err := claimString(c, "repository_owner"); err == nil && !strings.EqualFold(o, ownerName) {
		return errors.New("subject owner does not match the repository_owner claim")
	}
	return nil
}

// knownContext reports whether the part of a subject after the repository is one
// of GitHub's default contexts.
func knownContext(s string) bool {
	if s == "pull_request" {
		return true
	}
	for _, p := range []string{"ref:", "environment:"} {
		if v, ok := strings.CutPrefix(s, p); ok {
			return v != ""
		}
	}
	return false
}
