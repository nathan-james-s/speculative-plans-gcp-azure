package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// tokenCache keeps signed-in sessions in a JSON file beside the config file. The
// file is created with mode 0600 in a 0700 directory, replaced atomically, and
// refused when it is a symlink or readable by anyone but its owner: a cached
// refresh token is a credential. The repository has no OS keychain integration, so
// this follows the file-based caches of the az and gcloud CLIs.
type tokenCache struct {
	path string
	mu   sync.Mutex
}

// cachedToken is one signed-in session.
type cachedToken struct {
	// Bearer is the token sent to the Plan API: an Entra access token, or a
	// Google ID token.
	Bearer       string    `json:"bearer"`
	ExpiresAt    time.Time `json:"expires_at"`
	RefreshToken string    `json:"refresh_token,omitempty"`
}

type cacheFile struct {
	Version int                    `json:"version"`
	Tokens  map[string]cachedToken `json:"tokens"`
}

// errCacheExposed means the cache file's permissions are too open to trust it.
var errCacheExposed = errors.New("token cache is readable by other users")

// tokenCachePath is tokens.json beside the config file.
func tokenCachePath(getenv func(string) string) (string, error) {
	p, err := ConfigPath(getenv)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "tokens.json"), nil
}

// get returns the cached session for key.
func (c *tokenCache) get(key string) (cachedToken, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := c.read()
	if err != nil {
		return cachedToken{}, false, err
	}
	t, ok := f.Tokens[key]
	return t, ok, nil
}

// put stores the session for key. A cache that can't be trusted (bad
// permissions, unreadable) is replaced rather than merged into.
func (c *tokenCache) put(key string, t cachedToken) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := c.read()
	if err != nil {
		f = cacheFile{}
	}
	if f.Tokens == nil {
		f.Tokens = map[string]cachedToken{}
	}
	f.Version = 1
	f.Tokens[key] = t
	return c.write(f)
}

// remove deletes the session for key, if any.
func (c *tokenCache) remove(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, err := c.read()
	if err != nil || f.Tokens == nil {
		return nil
	}
	if _, ok := f.Tokens[key]; !ok {
		return nil
	}
	delete(f.Tokens, key)
	return c.write(f)
}

func (c *tokenCache) read() (cacheFile, error) {
	var f cacheFile
	info, err := os.Lstat(c.path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, fmt.Errorf("reading the token cache: %w", err)
	}
	if !info.Mode().IsRegular() {
		return f, fmt.Errorf("token cache %s is not a regular file; delete it and run `iac login`", c.path)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return f, fmt.Errorf("%w: %s has mode %04o; delete it and run `iac login`", errCacheExposed, c.path, info.Mode().Perm())
	}
	data, err := os.ReadFile(c.path)
	if err != nil {
		return f, fmt.Errorf("reading the token cache: %w", err)
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return cacheFile{}, fmt.Errorf("token cache %s is corrupt; delete it and run `iac login`", c.path)
	}
	return f, nil
}

func (c *tokenCache) write(f cacheFile) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(c.path, data)
}

// writePrivateFile replaces path with data, readable by the owner only. The
// directory is created with mode 0700. The temporary file is created 0600, so the
// content is never readable by others, not even briefly.
func writePrivateFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".iac-*.tmp")
	if err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	name := tmp.Name()
	defer os.Remove(name) // after a successful rename this is a no-op
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}
