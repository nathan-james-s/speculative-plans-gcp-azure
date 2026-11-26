package azure

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/streaming"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/to"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// maxBlobBytes bounds one blob. Bundles are capped well below this by the API.
const maxBlobBytes = 256 << 20

// BlobStore is iface.BlobStore on one blob container. Blob names are the keys.
//
// A runner's role is limited by an ABAC condition to ws/<workspace>/ and to
// creating new blobs under out/ (modules/azure-workspace); this code relies on
// that, it doesn't enforce it.
type BlobStore struct {
	c *container.Client
}

// NewBlobStore returns a blob store on the container at containerURL.
func NewBlobStore(containerURL string, cred azcore.TokenCredential) (*BlobStore, error) {
	if _, _, err := splitServiceURL(containerURL); err != nil {
		return nil, err
	}
	c, err := container.NewClient(containerURL, cred, nil)
	if err != nil {
		return nil, err
	}
	return &BlobStore{c: c}, nil
}

// Put implements iface.BlobStore. The body is sent as one Put Blob request (the
// platform's blobs are well under the single-request limit), so a blob is either
// written whole or not at all. With ifAbsent the request carries
// If-None-Match: *, so the service refuses it atomically when the blob exists.
func (s *BlobStore) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	body, err := io.ReadAll(io.LimitReader(r, maxBlobBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxBlobBytes {
		return fmt.Errorf("azure blobs: %s is over %d bytes", key, maxBlobBytes)
	}
	opts := &blockblob.UploadOptions{}
	if ifAbsent {
		opts.AccessConditions = &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: to.Ptr(azcore.ETagAny)},
		}
	}
	_, err = s.c.NewBlockBlobClient(key).Upload(ctx, streaming.NopCloser(bytes.NewReader(body)), opts)
	if ifAbsent && (bloberror.HasCode(err, bloberror.BlobAlreadyExists, bloberror.ConditionNotMet) ||
		statusIs(err, http.StatusConflict, http.StatusPreconditionFailed)) {
		return iface.ErrExists
	}
	return err
}

// Get implements iface.BlobStore.
func (s *BlobStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	resp, err := s.c.NewBlobClient(key).DownloadStream(ctx, nil)
	if err != nil {
		if bloberror.HasCode(err, bloberror.BlobNotFound) || statusIs(err, http.StatusNotFound) {
			return nil, iface.ErrNotFound
		}
		return nil, err
	}
	return resp.Body, nil
}

// Exists implements iface.BlobStore.
func (s *BlobStore) Exists(ctx context.Context, key string) (bool, error) {
	return blobExists(ctx, s.c.NewBlobClient(key))
}

func blobExists(ctx context.Context, b *blob.Client) (bool, error) {
	_, err := b.GetProperties(ctx, nil)
	if err == nil {
		return true, nil
	}
	if bloberror.HasCode(err, bloberror.BlobNotFound, bloberror.ContainerNotFound) || statusIs(err, http.StatusNotFound) {
		return false, nil
	}
	return false, err
}

// List implements iface.BlobStore. The service lists blob names in lexical
// order; keys up to and including `after` are skipped.
func (s *BlobStore) List(ctx context.Context, prefix, after string) ([]string, error) {
	pager := s.c.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &prefix})
	var out []string
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Segment.BlobItems {
			if item.Name != nil && *item.Name > after {
				out = append(out, *item.Name)
			}
		}
	}
	return out, nil
}
