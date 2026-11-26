package azure

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Store names in config.Common.Stores on the Azure host. Terraform sets them.
const (
	// StoreRecords is the URL of the Table Storage table that holds records,
	// for example https://acct.table.core.windows.net/records.
	StoreRecords = "records"
	// StoreBlobs is the URL of the platform blob container, for example
	// https://acct.blob.core.windows.net/platform.
	StoreBlobs = "blobs"
	// StoreDispatch is the queue service URL, for example
	// https://acct.queue.core.windows.net. Each workspace has its own queue,
	// named by QueueName.
	StoreDispatch = "dispatch"
	// StoreSecrets is the Key Vault URL, for example https://kv.vault.azure.net.
	StoreSecrets = "secrets"
	// StoreIdentity is the client ID of the process's user-assigned managed
	// identity. When it is empty the default Azure credential chain is used,
	// which is meant for local development and integration tests only.
	StoreIdentity = "identity"
	// StoreTenant is the Entra tenant ID; the runner passes it to the tools.
	StoreTenant = "tenant"
	// StoreSubscription is the default subscription the tools use. Optional.
	StoreSubscription = "subscription"
)

// QueueName is the Storage Queue that dispatches runs to a workspace's runner
// job. Queue names allow lowercase letters, digits, and single hyphens, 3-63
// characters. A workspace name with consecutive hyphens gets a hashed suffix so
// that the name stays valid and unique. Terraform derives the same name
// (modules/azure-workspace), and a test checks the two agree.
func QueueName(workspace string) string {
	return "run-" + safeName(workspace, 59)
}

// safeName returns name unchanged when it has no consecutive hyphens and fits in
// max characters; otherwise a shortened, hyphen-collapsed form with an 8-hex
// hash of the original.
func safeName(name string, max int) string {
	if !strings.Contains(name, "--") && len(name) <= max {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	h := hex.EncodeToString(sum[:])[:8]
	for strings.Contains(name, "--") {
		name = strings.ReplaceAll(name, "--", "-")
	}
	keep := max - len(h) - 1
	if len(name) > keep {
		name = name[:keep]
	}
	return strings.TrimRight(name, "-") + "-" + h
}

// keyEscape is the escape character in encoded row keys. Table Storage forbids
// '/', '\\', '#', '?' and control characters in keys. '%' is allowed, but a
// client that puts the key into the URL unescaped can't read it back: the
// azurerm provider, which writes the registry records (modules/azure-workspace),
// gets 400 reading its own entity. So no encoded key contains '%', and the
// escape character is '!', which is safe in a URL path.
const keyEscape = '!'

// encodeKey turns a record key into a valid Table Storage RowKey: '!' and every
// character that is forbidden or unsafe in a key or its URL is written as !XX
// (hex of each UTF-8 byte). The encoding works one character at a time, so the
// encoded form of a prefix is a prefix of the encoded key, which keeps prefix
// queries exact. Order is restored after decoding.
func encodeKey(k string) string {
	var b strings.Builder
	for _, r := range k {
		switch {
		case r == keyEscape || r == '%' || r == '/' || r == '\\' || r == '#' || r == '?' || r == '\'' || r == '+' ||
			r < 0x20 || (r >= 0x7f && r <= 0x9f):
			for _, c := range []byte(string(r)) {
				fmt.Fprintf(&b, "%c%02X", keyEscape, c)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func decodeKey(k string) (string, error) {
	var out []byte
	for i := 0; i < len(k); i++ {
		if k[i] != keyEscape {
			out = append(out, k[i])
			continue
		}
		if i+2 >= len(k) {
			return "", fmt.Errorf("truncated escape in %q", k)
		}
		v, err := strconv.ParseUint(k[i+1:i+3], 16, 8)
		if err != nil {
			return "", fmt.Errorf("bad escape in %q", k)
		}
		out = append(out, byte(v))
		i += 2
	}
	return string(out), nil
}

// odataQuote quotes a string literal for an OData filter.
func odataQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// prefixUpperBound returns the smallest string greater than every string that
// starts with p. p is ASCII after encoding except for literal non-ASCII runes,
// which are compared by code point; incrementing the last rune is enough.
func prefixUpperBound(p string) string {
	r := []rune(p)
	r[len(r)-1]++
	return string(r)
}

// splitServiceURL splits https://acct.<svc>.core.windows.net/name into the
// service URL and the trailing name.
func splitServiceURL(raw string) (service, name string, err error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", "", fmt.Errorf("azure: %q is not an https URL", raw)
	}
	name = strings.Trim(u.Path, "/")
	if name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("azure: %q must name exactly one table or container", raw)
	}
	return u.Scheme + "://" + u.Host, name, nil
}
