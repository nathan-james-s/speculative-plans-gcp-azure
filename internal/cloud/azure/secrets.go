package azure

import (
	"context"
	"net/http"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azsecrets"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// SecretStore is iface.SecretStore on Key Vault. Which secrets an identity can
// read is decided by role assignments on individual secrets
// (modules/azure-workspace), never by this code.
type SecretStore struct {
	c *azsecrets.Client
}

// NewSecretStore returns a secret store on the vault at vaultURL.
func NewSecretStore(vaultURL string, cred azcore.TokenCredential) (*SecretStore, error) {
	c, err := azsecrets.NewClient(vaultURL, cred, nil)
	if err != nil {
		return nil, err
	}
	return &SecretStore{c: c}, nil
}

// Get implements iface.SecretStore. It reads the latest version.
func (s *SecretStore) Get(ctx context.Context, name string) ([]byte, error) {
	resp, err := s.c.GetSecret(ctx, name, "", nil)
	if err != nil {
		if statusIs(err, http.StatusNotFound) {
			return nil, iface.ErrNotFound
		}
		return nil, err
	}
	if resp.Value == nil {
		return []byte{}, nil
	}
	return []byte(*resp.Value), nil
}
