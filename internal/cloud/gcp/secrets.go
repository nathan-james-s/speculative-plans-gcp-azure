package gcp

import (
	"context"
	"fmt"
	"strings"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SecretStore is an iface.SecretStore on Secret Manager. Which secrets a runner may
// read is decided by per-secret IAM grants made in modules/gcp-workspace.
type SecretStore struct {
	client *secretmanager.Client
	// parent is "projects/<project>".
	parent string
}

// NewSecretStore wraps a Secret Manager client. The caller owns the client.
func NewSecretStore(client *secretmanager.Client, parent string) *SecretStore {
	return &SecretStore{client: client, parent: parent}
}

func (s *SecretStore) Get(ctx context.Context, name string) ([]byte, error) {
	if !validSecretID(name) {
		return nil, fmt.Errorf("invalid secret name %q", name)
	}
	resp, err := s.client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{
		Name: s.parent + "/secrets/" + name + "/versions/latest",
	})
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return nil, fmt.Errorf("secret %s: %w", name, errNotFound)
		}
		// PermissionDenied is not mapped to ErrNotFound: an identity that may not
		// read a secret must see an error, not an empty credential.
		return nil, fmt.Errorf("secret %s: %w", name, err)
	}
	return resp.GetPayload().GetData(), nil
}

// validSecretID follows Secret Manager's secret ID rule: 1 to 255 letters, digits,
// hyphens, and underscores. Rejecting anything else keeps a name from addressing
// another resource path.
func validSecretID(name string) bool {
	if name == "" || len(name) > 255 {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
		return !ok
	}) < 0
}
