// Package azure implements the cloud interfaces on the Azure host: Storage
// Queues for dispatch, Table Storage for records, Blob Storage for bundles and
// output, Key Vault for third-party credentials, and a user-assigned managed
// identity for the runner.
package azure

import (
	"context"
	"fmt"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/hostreg"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

func init() { hostreg.Register(config.HostAzure, New) }

// New builds the host from cfg.Stores (see the Store* constants). When forRunner
// is true it creates no dispatcher and no record-store client: a runner identity
// has no access to either.
func New(_ context.Context, cfg config.Common, forRunner bool) (iface.Host, error) {
	cred, err := Credential(cfg.Stores[StoreIdentity])
	if err != nil {
		return iface.Host{}, err
	}
	return newHost(cfg, forRunner, cred)
}

func newHost(cfg config.Common, forRunner bool, cred azcore.TokenCredential) (iface.Host, error) {
	need := func(name string) (string, error) {
		v := cfg.Stores[name]
		if v == "" {
			return "", fmt.Errorf("azure host: store %q is not configured", name)
		}
		return v, nil
	}
	var h iface.Host
	blobsURL, err := need(StoreBlobs)
	if err != nil {
		return iface.Host{}, err
	}
	if h.Blobs, err = NewBlobStore(blobsURL, cred); err != nil {
		return iface.Host{}, err
	}
	if forRunner {
		// The runner needs secrets only when its workspace has third-party
		// credentials; the vault URL is set whenever the platform has a vault.
		if v := cfg.Stores[StoreSecrets]; v != "" {
			if h.Secrets, err = NewSecretStore(v, cred); err != nil {
				return iface.Host{}, err
			}
		}
		h.Identity = NewRunnerIdentity(cred, cfg.Stores[StoreIdentity], cfg.Stores[StoreTenant], cfg.Stores[StoreSubscription])
		return h, nil
	}
	recordsURL, err := need(StoreRecords)
	if err != nil {
		return iface.Host{}, err
	}
	if h.Records, err = NewRecordStore(recordsURL, cred); err != nil {
		return iface.Host{}, err
	}
	dispatchURL, err := need(StoreDispatch)
	if err != nil {
		return iface.Host{}, err
	}
	if h.Dispatcher, err = NewDispatcher(dispatchURL, cred); err != nil {
		return iface.Host{}, err
	}
	return h, nil
}

// Credential returns the managed identity credential for clientID. With an empty
// clientID it returns the default credential chain, for local development and
// integration tests; deployed processes always have clientID set by Terraform.
func Credential(clientID string) (azcore.TokenCredential, error) {
	if clientID != "" {
		return azidentity.NewManagedIdentityCredential(&azidentity.ManagedIdentityCredentialOptions{
			ID: azidentity.ClientID(clientID),
		})
	}
	return azidentity.NewDefaultAzureCredential(nil)
}
