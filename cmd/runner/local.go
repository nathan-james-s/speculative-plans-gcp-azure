package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/iface"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/memory"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/model"
)

// Local mode runs one plan on a laptop or in a local container with the memory
// host, which starts empty. With SPECPLAN_HOST=memory and SPECPLAN_LOCAL_RUN_DIR
// set, the runner seeds the memory host from that directory and prints every
// chunk as a JSON line on stdout when the run ends:
//
//	request.json          model.RunRequest
//	bundle.tar.zst        the bundle
//	secrets.json          optional: secret name -> value
//	existing-state.json   optional: model.StateRef list the identity reports as existing
//
// It exists for development and image smoke tests only; the memory host never
// runs in a deployment.
func seedLocal(ctx context.Context, h *iface.Host, dir, workspace, runID string) error {
	put := func(name, key string) error {
		data, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 G703 -- developer-supplied directory, memory host only
		if err != nil {
			return err
		}
		return h.Blobs.Put(ctx, key, bytes.NewReader(data), true)
	}
	if err := put("request.json", model.RequestKey(workspace, runID)); err != nil {
		return fmt.Errorf("local mode: %w", err)
	}
	if err := put("bundle.tar.zst", model.BundleKey(workspace, runID)); err != nil {
		return fmt.Errorf("local mode: %w", err)
	}
	var secrets map[string]string
	if err := readOptionalJSON(filepath.Join(dir, "secrets.json"), &secrets); err != nil {
		return err
	}
	bs := map[string][]byte{}
	for k, v := range secrets {
		bs[k] = []byte(v)
	}
	h.Secrets = memory.NewSecretStore(bs)
	var refs []model.StateRef
	if err := readOptionalJSON(filepath.Join(dir, "existing-state.json"), &refs); err != nil {
		return err
	}
	h.Identity = memory.NewRunnerIdentity(refs...)
	return nil
}

func readOptionalJSON(path string, out any) error {
	data, err := os.ReadFile(path) // #nosec G304 G703 -- developer-supplied directory, memory host only
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("local mode: %w", err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("local mode: %s: %w", filepath.Base(path), err)
	}
	return nil
}

// printChunks writes the run's chunks to w, one JSON object per line.
func printChunks(ctx context.Context, blobs iface.BlobStore, workspace, runID string, w io.Writer) error {
	prefix := model.ChunkPrefix(workspace, runID)
	keys, err := blobs.List(ctx, prefix, "")
	if err != nil {
		return err
	}
	for _, k := range keys {
		if !isChunkName(strings.TrimPrefix(k, prefix)) {
			continue // the run's claim, not a chunk
		}
		rc, err := blobs.Get(ctx, k)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(rc)
		if cerr := rc.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%s\n", data); err != nil {
			return err
		}
	}
	return nil
}

// isChunkName reports whether name, relative to a run's out/ prefix, is a
// chunk's: eight digits (model.ChunkKey).
func isChunkName(name string) bool {
	if len(name) != 8 {
		return false
	}
	for _, r := range name {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
