package auth

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// A mapper turns verified claims into an identity for one issuer kind. Entra is in
// entra.go and GitHub in github.go.
type mapper func(claims map[string]any) (Identity, error)

var mappers = map[string]mapper{
	model.IssuerEntra:  entraPrincipal,
	model.IssuerGoogle: googlePrincipal,
	model.IssuerGitHub: githubPrincipal,
}

func mapPrincipal(kind string, claims map[string]any) (Identity, error) {
	m, ok := mappers[kind]
	if !ok {
		return Identity{}, fmt.Errorf("no principal mapping for issuer kind %q", kind)
	}
	return m(claims)
}

// googlePrincipal uses the email, which must be verified. Both user and service
// account identity tokens carry it.
func googlePrincipal(c map[string]any) (Identity, error) {
	email, err := claimString(c, "email")
	if err != nil {
		return Identity{}, err
	}
	if v, _ := c["email_verified"].(bool); !v {
		// Some issuers send the flag as a string.
		if s, _ := c["email_verified"].(string); s != "true" {
			return Identity{}, errors.New("email is not verified")
		}
	}
	client, _ := claimString(c, "azp")
	return Identity{Principal: model.IssuerGoogle + ":" + strings.ToLower(email), ClientID: client}, nil
}

func claimString(c map[string]any, name string) (string, error) {
	s, ok := c[name].(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("claim %q is missing", name)
	}
	if strings.ContainsAny(s, "\x00\r\n") || len(s) > 256 {
		return "", fmt.Errorf("claim %q is malformed", name)
	}
	return s, nil
}

// claimID reads a positive decimal ID sent as a string or a number.
func claimID(c map[string]any, name string) (string, error) {
	var s string
	switch v := c[name].(type) {
	case string:
		s = v
	case float64:
		s = strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return "", fmt.Errorf("claim %q is missing", name)
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil || n == 0 {
		return "", fmt.Errorf("claim %q is not a numeric ID", name)
	}
	return strconv.FormatUint(n, 10), nil
}
