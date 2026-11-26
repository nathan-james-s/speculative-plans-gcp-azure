package gcp

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/firestore"
	"google.golang.org/api/iterator"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
)

// Firestore document layout. Each record kind is a collection; each record is one
// document whose ID is the escaped record key. Terraform writes workspace and
// assignment documents in the same layout (modules/gcp-workspace), so the field
// names here are part of the contract with that module.
const (
	fieldKey  = "key"  // the record key, unescaped; queries order and filter on it
	fieldData = "data" // the record bytes
	fieldRev  = "rev"  // random per write, so every write changes the document
)

// RecordStore is an iface.RecordStore on Firestore.
//
// A record's version is its document's update time. Firestore keeps the previous
// update time for a write that changes nothing, so every write also sets a random
// revision field; two writes therefore never share a version.
type RecordStore struct {
	client *firestore.Client
	// prefix is prepended to every collection name. It is empty in production and
	// lets tests share one database.
	prefix string

	mu         sync.Mutex
	lastAppend int64
}

// NewRecordStore wraps a Firestore client. The caller owns the client.
func NewRecordStore(client *firestore.Client, collectionPrefix string) *RecordStore {
	return &RecordStore{client: client, prefix: collectionPrefix}
}

func (s *RecordStore) doc(kind, key string) (*firestore.DocumentRef, error) {
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	if key == "" {
		return nil, errors.New("record key is empty")
	}
	return s.client.Collection(s.prefix + kind).Doc(EncodeDocID(key)), nil
}

func checkKind(kind string) error {
	if kind == "" || strings.ContainsAny(kind, "/") || strings.HasPrefix(kind, "__") {
		return fmt.Errorf("invalid record kind %q", kind)
	}
	return nil
}

func (s *RecordStore) Get(ctx context.Context, kind, key string) (iface.Record, error) {
	ref, err := s.doc(kind, key)
	if err != nil {
		return iface.Record{}, err
	}
	snap, err := ref.Get(ctx)
	if err != nil {
		if status.Code(err) == codes.NotFound {
			return iface.Record{}, fmt.Errorf("%s/%s: %w", kind, key, iface.ErrNotFound)
		}
		return iface.Record{}, fmt.Errorf("firestore get %s/%s: %w", kind, key, err)
	}
	return recordOf(snap)
}

func recordOf(snap *firestore.DocumentSnapshot) (iface.Record, error) {
	key, err := snap.DataAt(fieldKey)
	if err != nil {
		return iface.Record{}, fmt.Errorf("document %s: %w", snap.Ref.Path, err)
	}
	k, ok := key.(string)
	if !ok {
		return iface.Record{}, fmt.Errorf("document %s: field %q is not a string", snap.Ref.Path, fieldKey)
	}
	var data []byte
	switch v := snap.Data()[fieldData].(type) {
	case []byte:
		data = v
	case string:
		data = []byte(v)
	case nil:
	default:
		return iface.Record{}, fmt.Errorf("document %s: field %q has type %T", snap.Ref.Path, fieldData, v)
	}
	return iface.Record{Key: k, Version: versionOf(snap.UpdateTime), Data: data}, nil
}

func versionOf(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func newRev() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.BigEndian.Uint64(b[:]) >> 1)
}

func (s *RecordStore) Put(ctx context.Context, kind, key string, data []byte, cond iface.Precondition) (string, error) {
	ref, err := s.doc(kind, key)
	if err != nil {
		return "", err
	}
	if data == nil {
		data = []byte{}
	}
	if cond.MustNotExist && cond.IfVersion != "" {
		return "", errors.New("precondition: MustNotExist and IfVersion are exclusive")
	}
	switch {
	case cond.MustNotExist:
		wr, err := ref.Create(ctx, map[string]any{fieldKey: key, fieldData: data, fieldRev: newRev()})
		if err != nil {
			if status.Code(err) == codes.AlreadyExists {
				return "", fmt.Errorf("%s/%s exists: %w", kind, key, iface.ErrConflict)
			}
			return "", fmt.Errorf("firestore create %s/%s: %w", kind, key, err)
		}
		return versionOf(wr.UpdateTime), nil

	case cond.IfVersion != "":
		t, err := time.Parse(time.RFC3339Nano, cond.IfVersion)
		if err != nil {
			// A version this store never issued can't match.
			return "", fmt.Errorf("%s/%s version %q: %w", kind, key, cond.IfVersion, iface.ErrConflict)
		}
		// Update with a last-update-time precondition is one atomic server-side
		// check and write. It replaces every field this store owns.
		wr, err := ref.Update(ctx, []firestore.Update{
			{Path: fieldKey, Value: key},
			{Path: fieldData, Value: data},
			{Path: fieldRev, Value: newRev()},
		}, firestore.LastUpdateTime(t))
		if err != nil {
			switch status.Code(err) {
			case codes.FailedPrecondition, codes.NotFound:
				return "", fmt.Errorf("%s/%s version mismatch: %w", kind, key, iface.ErrConflict)
			}
			return "", fmt.Errorf("firestore update %s/%s: %w", kind, key, err)
		}
		return versionOf(wr.UpdateTime), nil

	default:
		wr, err := ref.Set(ctx, map[string]any{fieldKey: key, fieldData: data, fieldRev: newRev()})
		if err != nil {
			return "", fmt.Errorf("firestore set %s/%s: %w", kind, key, err)
		}
		return versionOf(wr.UpdateTime), nil
	}
}

func (s *RecordStore) Query(ctx context.Context, kind, keyPrefix string) ([]iface.Record, error) {
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	q := s.client.Collection(s.prefix+kind).OrderBy(fieldKey, firestore.Asc)
	if keyPrefix != "" {
		// Firestore orders strings by their UTF-8 bytes, the same order as Go's
		// string comparison, so every key with the prefix follows this bound
		// contiguously. Iteration stops at the first key without it.
		q = q.Where(fieldKey, ">=", keyPrefix)
	}
	it := q.Documents(ctx)
	defer it.Stop()
	var out []iface.Record
	for {
		snap, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("firestore query %s %q: %w", kind, keyPrefix, err)
		}
		rec, err := recordOf(snap)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(rec.Key, keyPrefix) {
			return out, nil
		}
		out = append(out, rec)
	}
}

// Delete implements iface.RecordStore. A delete with a version uses the same
// last-update-time precondition as a conditional Put. Firestore deletes an absent
// document without error, which is what an unconditional delete promises.
func (s *RecordStore) Delete(ctx context.Context, kind, key string, cond iface.Precondition) error {
	if cond.MustNotExist {
		return fmt.Errorf("delete %s/%s: MustNotExist is not a delete precondition", kind, key)
	}
	ref, err := s.doc(kind, key)
	if err != nil {
		return err
	}
	var pre []firestore.Precondition
	if cond.IfVersion != "" {
		t, err := time.Parse(time.RFC3339Nano, cond.IfVersion)
		if err != nil {
			return fmt.Errorf("%s/%s version %q: %w", kind, key, cond.IfVersion, iface.ErrConflict)
		}
		pre = append(pre, firestore.LastUpdateTime(t))
	}
	if _, err := ref.Delete(ctx, pre...); err != nil {
		switch status.Code(err) {
		case codes.FailedPrecondition, codes.NotFound:
			return fmt.Errorf("%s/%s version mismatch: %w", kind, key, iface.ErrConflict)
		}
		return fmt.Errorf("firestore delete %s/%s: %w", kind, key, err)
	}
	return nil
}

// Scan implements iface.RecordStore, ordered by the key field like Query.
func (s *RecordStore) Scan(ctx context.Context, kind, after string, limit int) ([]iface.Record, error) {
	if err := checkKind(kind); err != nil {
		return nil, err
	}
	if limit <= 0 {
		return nil, nil
	}
	q := s.client.Collection(s.prefix+kind).OrderBy(fieldKey, firestore.Asc)
	if after != "" {
		q = q.Where(fieldKey, ">", after)
	}
	it := q.Limit(limit).Documents(ctx)
	defer it.Stop()
	var out []iface.Record
	for {
		snap, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("firestore scan %s after %q: %w", kind, after, err)
		}
		rec, err := recordOf(snap)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
}

// Append writes under a key made of the time in nanoseconds, kept strictly
// increasing within this process, and a random suffix. Create never overwrites, so
// a clash with another process is retried under a new key.
func (s *RecordStore) Append(ctx context.Context, kind string, data []byte) (string, error) {
	for range 5 {
		key := s.nextAppendKey()
		_, err := s.Put(ctx, kind, key, data, iface.Precondition{MustNotExist: true})
		if err == nil {
			return key, nil
		}
		if !errors.Is(err, iface.ErrConflict) {
			return "", err
		}
	}
	return "", fmt.Errorf("append %s: could not find a free key", kind)
}

func (s *RecordStore) nextAppendKey() string {
	s.mu.Lock()
	now := time.Now().UnixNano()
	if now <= s.lastAppend {
		now = s.lastAppend + 1
	}
	s.lastAppend = now
	s.mu.Unlock()
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%020d-%08x", now, binary.BigEndian.Uint32(b[:]))
}

// EncodeDocID turns a record key into a valid Firestore document ID. A key made
// only of letters, digits, and "_.@:+-", starting with a letter or digit, is its
// own ID, so workspace documents are readable in the console. Any other key (one
// holding "/", which Firestore reserves, for example) becomes "~" followed by its
// unpadded base64url form. Plain IDs never start with "~", so the mapping is one
// to one. Ordering comes from the key field, not the ID. The ID is URL-safe
// because Terraform writes documents through the REST API
// (modules/gcp-workspace uses the same rule).
func EncodeDocID(key string) string {
	if plainDocID.MatchString(key) {
		return key
	}
	return "~" + base64.RawURLEncoding.EncodeToString([]byte(key))
}

var plainDocID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:+-]*$`)
