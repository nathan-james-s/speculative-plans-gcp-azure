package gcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
)

// BlobStore is an iface.BlobStore on one Cloud Storage bucket.
//
// A runner's access is limited by IAM on the managed folder ws/<workspace>/:
// object read and create. Create without delete means an existing object can't be
// replaced, so a runner can never overwrite a chunk, with or without ifAbsent.
type BlobStore struct {
	bucket *storage.BucketHandle
	// root is prepended to every key. It is empty in production and lets tests
	// share one bucket.
	root string
}

// NewBlobStore wraps a bucket handle. The caller owns the client.
func NewBlobStore(client *storage.Client, bucket, root string) *BlobStore {
	return &BlobStore{bucket: client.Bucket(bucket), root: root}
}

func (s *BlobStore) Put(ctx context.Context, key string, r io.Reader, ifAbsent bool) error {
	if key == "" {
		return errors.New("blob key is empty")
	}
	obj := s.bucket.Object(s.root + key)
	if ifAbsent {
		// The generation-match-zero precondition is checked by the service when
		// the upload completes, so exactly one of several concurrent writers wins.
		obj = obj.If(storage.Conditions{DoesNotExist: true})
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // abandons the upload if anything below fails
	w := obj.NewWriter(ctx)
	w.ContentType = "application/octet-stream"
	// Upload in one request for small objects; the writer still streams large ones.
	w.ChunkSize = 0
	if _, err := io.Copy(w, r); err != nil {
		_ = w.Close()
		return fmt.Errorf("gcs put %s: %w", key, err)
	}
	if err := w.Close(); err != nil {
		if ifAbsent && isStatus(err, http.StatusPreconditionFailed) {
			return fmt.Errorf("%s: %w", key, errExists)
		}
		return fmt.Errorf("gcs put %s: %w", key, err)
	}
	return nil
}

func (s *BlobStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := s.bucket.Object(s.root + key).NewReader(ctx)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotExist) {
			return nil, fmt.Errorf("%s: %w", key, errNotFound)
		}
		return nil, fmt.Errorf("gcs get %s: %w", key, err)
	}
	return rc, nil
}

func (s *BlobStore) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.bucket.Object(s.root + key).Attrs(ctx)
	if errors.Is(err, storage.ErrObjectNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("gcs stat %s: %w", key, err)
	}
	return true, nil
}

// List relies on Cloud Storage listing names in lexical (UTF-8 byte) order.
// StartOffset is inclusive, so the key equal to `after` is skipped here.
func (s *BlobStore) List(ctx context.Context, prefix, after string) ([]string, error) {
	q := &storage.Query{Prefix: s.root + prefix}
	if after != "" {
		q.StartOffset = s.root + after
	}
	if err := q.SetAttrSelection([]string{"Name"}); err != nil {
		return nil, err
	}
	it := s.bucket.Objects(ctx, q)
	keys := []string{}
	for {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return keys, nil
		}
		if err != nil {
			return nil, fmt.Errorf("gcs list %s: %w", prefix, err)
		}
		k := strings.TrimPrefix(attrs.Name, s.root)
		if after != "" && k <= after {
			continue
		}
		keys = append(keys, k)
	}
}

func isStatus(err error, code int) bool {
	var gerr *googleapi.Error
	return errors.As(err, &gerr) && gerr.Code == code
}
