package azure

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/data/aztables"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// Record data is stored base64-encoded in string properties D0..Dn, so that
// Terraform (modules/azure-workspace) can write records with the same layout. A
// string property holds at most 32K UTF-16 characters, which is 24 KiB of data
// once encoded; an entity holds at most 1 MiB.
const (
	propBytes = 24 << 10
	maxProps  = 15
)

// RecordStore is iface.RecordStore on one Table Storage table. The partition key
// is the record kind and the row key is the encoded record key.
type RecordStore struct {
	t *aztables.Client

	mu   sync.Mutex
	last string // last append key from this process, to keep appends increasing
}

// NewRecordStore returns a record store on the table at tableURL.
func NewRecordStore(tableURL string, cred azcore.TokenCredential) (*RecordStore, error) {
	if _, _, err := splitServiceURL(tableURL); err != nil {
		return nil, err
	}
	t, err := aztables.NewClient(tableURL, cred, nil)
	if err != nil {
		return nil, err
	}
	return &RecordStore{t: t}, nil
}

type entity map[string]any

func newEntity(kind, key string, data []byte) (entity, error) {
	n := (len(data) + propBytes - 1) / propBytes
	if n > maxProps {
		return nil, fmt.Errorf("azure records: %s/%s is %d bytes, over the %d-byte limit", kind, key, len(data), maxProps*propBytes)
	}
	e := entity{"PartitionKey": kind, "RowKey": encodeKey(key)}
	for i := range n {
		part := data[i*propBytes : min(len(data), (i+1)*propBytes)]
		e[fmt.Sprintf("D%d", i)] = base64.StdEncoding.EncodeToString(part)
	}
	return e, nil
}

func decodeEntity(raw []byte) (iface.Record, error) {
	var e map[string]any
	if err := json.Unmarshal(raw, &e); err != nil {
		return iface.Record{}, err
	}
	rk, _ := e["RowKey"].(string)
	key, err := decodeKey(rk)
	if err != nil {
		return iface.Record{}, fmt.Errorf("azure records: bad row key %q: %w", rk, err)
	}
	var data []byte
	for i := range maxProps {
		s, ok := e[fmt.Sprintf("D%d", i)].(string)
		if !ok {
			break
		}
		part, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return iface.Record{}, fmt.Errorf("azure records: %q part %d: %w", key, i, err)
		}
		data = append(data, part...)
	}
	if data == nil {
		data = []byte{}
	}
	etag, _ := e["odata.etag"].(string)
	return iface.Record{Key: key, Version: etag, Data: data}, nil
}

// Get implements iface.RecordStore.
func (s *RecordStore) Get(ctx context.Context, kind, key string) (iface.Record, error) {
	resp, err := s.t.GetEntity(ctx, kind, encodeKey(key), nil)
	if err != nil {
		if statusIs(err, http.StatusNotFound) {
			return iface.Record{}, iface.ErrNotFound
		}
		return iface.Record{}, err
	}
	rec, err := decodeEntity(resp.Value)
	if err != nil {
		return iface.Record{}, err
	}
	rec.Version = string(resp.ETag)
	return rec, nil
}

// Put implements iface.RecordStore.
func (s *RecordStore) Put(ctx context.Context, kind, key string, data []byte, cond iface.Precondition) (string, error) {
	e, err := newEntity(kind, key, data)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	switch {
	case cond.MustNotExist:
		resp, err := s.t.AddEntity(ctx, body, nil)
		if statusIs(err, http.StatusConflict) {
			return "", iface.ErrConflict
		}
		if err != nil {
			return "", err
		}
		return string(resp.ETag), nil
	case cond.IfVersion != "":
		etag := azcore.ETag(cond.IfVersion)
		resp, err := s.t.UpdateEntity(ctx, body, &aztables.UpdateEntityOptions{IfMatch: &etag, UpdateMode: aztables.UpdateModeReplace})
		if statusIs(err, http.StatusPreconditionFailed, http.StatusNotFound) {
			return "", iface.ErrConflict
		}
		if err != nil {
			return "", err
		}
		return string(resp.ETag), nil
	default:
		resp, err := s.t.UpsertEntity(ctx, body, &aztables.UpsertEntityOptions{UpdateMode: aztables.UpdateModeReplace})
		if err != nil {
			return "", err
		}
		return string(resp.ETag), nil
	}
}

// Query implements iface.RecordStore.
func (s *RecordStore) Query(ctx context.Context, kind, keyPrefix string) ([]iface.Record, error) {
	filter := "PartitionKey eq " + odataQuote(kind)
	if keyPrefix != "" {
		p := encodeKey(keyPrefix)
		filter += " and RowKey ge " + odataQuote(p) + " and RowKey lt " + odataQuote(prefixUpperBound(p))
	}
	pager := s.t.NewListEntitiesPager(&aztables.ListEntitiesOptions{Filter: &filter})
	var out []iface.Record
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, raw := range page.Entities {
			rec, err := decodeEntity(raw)
			if err != nil {
				return nil, err
			}
			if strings.HasPrefix(rec.Key, keyPrefix) {
				out = append(out, rec)
			}
		}
	}
	slices.SortFunc(out, func(a, b iface.Record) int { return strings.Compare(a.Key, b.Key) })
	return out, nil
}

// Delete implements iface.RecordStore. Without a version the delete matches any
// ETag ("*"), and an absent entity is not an error.
func (s *RecordStore) Delete(ctx context.Context, kind, key string, cond iface.Precondition) error {
	if cond.MustNotExist {
		return fmt.Errorf("azure records: delete %s/%s: MustNotExist is not a delete precondition", kind, key)
	}
	opts := &aztables.DeleteEntityOptions{}
	if cond.IfVersion != "" {
		etag := azcore.ETag(cond.IfVersion)
		opts.IfMatch = &etag
	}
	_, err := s.t.DeleteEntity(ctx, kind, encodeKey(key), opts)
	switch {
	case err == nil:
		return nil
	case cond.IfVersion != "" && statusIs(err, http.StatusPreconditionFailed, http.StatusNotFound):
		return iface.ErrConflict
	case cond.IfVersion == "" && statusIs(err, http.StatusNotFound):
		return nil
	}
	return err
}

// Scan implements iface.RecordStore. Table Storage returns a partition's
// entities in RowKey order, which is the encoded key's order: lexical for keys
// that encodeKey leaves alone, and stable for every key, so a walk that passes
// the last key back as `after` neither repeats nor skips.
func (s *RecordStore) Scan(ctx context.Context, kind, after string, limit int) ([]iface.Record, error) {
	if limit <= 0 {
		return nil, nil
	}
	top := int32(min(limit, 1000)) // #nosec G115 -- bounded above
	pager := s.t.NewListEntitiesPager(&aztables.ListEntitiesOptions{Filter: ptrTo(scanFilter(kind, after)), Top: &top})
	var out []iface.Record
	for pager.More() && len(out) < limit {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, raw := range page.Entities {
			if len(out) == limit {
				break
			}
			rec, err := decodeEntity(raw)
			if err != nil {
				return nil, err
			}
			out = append(out, rec)
		}
	}
	return out, nil
}

// scanFilter selects a partition's entities after a key, by encoded row key.
func scanFilter(kind, after string) string {
	filter := "PartitionKey eq " + odataQuote(kind)
	if after != "" {
		filter += " and RowKey gt " + odataQuote(encodeKey(after))
	}
	return filter
}

func ptrTo[T any](v T) *T { return &v }

// Append implements iface.RecordStore. Keys are a zero-padded UTC timestamp in
// nanoseconds plus a random suffix, kept strictly increasing within a process.
// The insert fails rather than overwrite if the key somehow exists.
func (s *RecordStore) Append(ctx context.Context, kind string, data []byte) (string, error) {
	for range 3 {
		key, err := s.nextAppendKey()
		if err != nil {
			return "", err
		}
		_, err = s.Put(ctx, kind, key, data, iface.Precondition{MustNotExist: true})
		if errors.Is(err, iface.ErrConflict) {
			continue
		}
		return key, err
	}
	return "", fmt.Errorf("azure records: could not find a free append key")
}

func (s *RecordStore) nextAppendKey() (string, error) {
	var r [4]byte
	if _, err := rand.Read(r[:]); err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := fmt.Sprintf("%020d-%s", time.Now().UTC().UnixNano(), hex.EncodeToString(r[:]))
	if key <= s.last {
		// Clock didn't move (or moved back): step just past the previous key.
		key = s.last[:20] + "-" + hex.EncodeToString(r[:]) + "z"
		if key <= s.last {
			key = s.last + "z"
		}
	}
	s.last = key
	return key, nil
}

func statusIs(err error, codes ...int) bool {
	var re *azcore.ResponseError
	if !errors.As(err, &re) {
		return false
	}
	return slices.Contains(codes, re.StatusCode)
}
