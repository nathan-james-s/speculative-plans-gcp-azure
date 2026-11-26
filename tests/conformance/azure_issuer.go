package conformance

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/go-jose/go-jose/v4"
)

// testIssuer is the conformance suite's own OpenID issuer. Its signing key
// exists only in this process; the public half is published to the sample
// estate's issuer container for the duration of the run (see
// modules/sample-estate-azure/conformance.tf). Entra exchanges a token it signs
// for a token of any managed identity with a federated credential trusting it.
type testIssuer struct {
	url    string // https://<account>.blob.core.windows.net/oidc
	key    *rsa.PrivateKey
	kid    string
	signer jose.Signer
	blobs  *container.Client // the issuer container, as the deployer
}

const exchangeAudience = "api://AzureADTokenExchange"

func newTestIssuer(issuerURL string, blobs *container.Client) (*testIssuer, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	kidBytes := make([]byte, 8)
	if _, err := rand.Read(kidBytes); err != nil {
		return nil, err
	}
	kid := hex.EncodeToString(kidBytes)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: kid}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return nil, err
	}
	return &testIssuer{url: strings.TrimSuffix(issuerURL, "/"), key: key, kid: kid, signer: signer, blobs: blobs}, nil
}

// publish uploads the discovery document and the public key. The deployer's
// role on the container may still be propagating, so 403s are retried.
func (i *testIssuer) publish(ctx context.Context) error {
	disc, err := json.Marshal(map[string]any{
		"issuer":                                i.url,
		"jwks_uri":                              i.url + "/openid/v1/jwks",
		"response_types_supported":              []string{"id_token"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
	})
	if err != nil {
		return err
	}
	jwks, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &i.key.PublicKey, KeyID: i.kid, Algorithm: "RS256", Use: "sig"}}})
	if err != nil {
		return err
	}
	for name, body := range map[string][]byte{".well-known/openid-configuration": disc, "openid/v1/jwks": jwks} {
		err := retryDenied(ctx, 6*time.Minute, func() error {
			ct := "application/json"
			_, err := i.blobs.NewBlockBlobClient(name).Upload(ctx, streaming.NopCloser(bytes.NewReader(body)),
				&blockblob.UploadOptions{HTTPHeaders: &blobHeaders{BlobContentType: &ct}})
			return err
		})
		if err != nil {
			return fmt.Errorf("publishing %s: %w", name, err)
		}
	}
	return nil
}

// unpublish deletes the documents, after which nobody can obtain a token for
// the test identities.
func (i *testIssuer) unpublish(ctx context.Context) error {
	var errs []error
	for _, name := range []string{".well-known/openid-configuration", "openid/v1/jwks"} {
		if _, err := i.blobs.NewBlobClient(name).Delete(ctx, nil); err != nil && !isStatus(err, http.StatusNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// assertion signs a short-lived token for subject, for Entra's token exchange.
func (i *testIssuer) assertion(subject string) (string, error) {
	now := time.Now()
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{
		"iss": i.url,
		"sub": subject,
		"aud": exchangeAudience,
		"iat": now.Unix(),
		"nbf": now.Add(-time.Minute).Unix(),
		"exp": now.Add(10 * time.Minute).Unix(),
		"jti": hex.EncodeToString(jti),
	})
	if err != nil {
		return "", err
	}
	sig, err := i.signer.Sign(claims)
	if err != nil {
		return "", err
	}
	return sig.CompactSerialize()
}

// credential is an Entra credential for the managed identity clientID whose
// federated credential trusts this issuer with subject.
func (i *testIssuer) credential(tenant, clientID, subject string) (azcore.TokenCredential, error) {
	return azidentity.NewClientAssertionCredential(tenant, clientID, func(context.Context) (string, error) {
		return i.assertion(subject)
	}, nil)
}

// retryDenied retries f while it fails with 403 (a role assignment or
// federated credential still propagating), up to max.
func retryDenied(ctx context.Context, max time.Duration, f func() error) error {
	deadline := time.Now().Add(max)
	for {
		err := f()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		if !isStatus(err, http.StatusForbidden) && !isStatus(err, http.StatusUnauthorized) && !strings.Contains(err.Error(), "AADSTS") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
}

func isStatus(err error, status int) bool {
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		return re.StatusCode == status
	}
	return false
}
