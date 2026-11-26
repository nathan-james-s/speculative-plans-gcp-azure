package conformance

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
)

// The probe's destination ends up in a shell script: anything but a plain
// host name, port, and scheme must be refused before a job is touched.
func TestAzureEgressProbeRefusesUnsafeDestinations(t *testing.T) {
	h := &AzureHost{profile: "hardened"}
	for _, dest := range []string{
		"https://example.com;reboot/",
		"https://$(id).example.com/",
		"https://example.com/?connect-to=a;b",
		"https://example.com/?connect-to=$(id)",
		"ftp://example.com/",
		"https://Example.com/",
		"https://example.com:44x3/",
		"https://-example.com/",
		"file:///etc/passwd",
		"https://example.com/?connect-to=a.example&connect-to=b.example",
		"https://example.com/?connect-to=a.example&x=1",
		"https://example.com/?x=1",
		"https://user@example.com/",
		"https://example.com/some/path",
		"https://example.com/#frag",
	} {
		err := h.egressProbe(context.Background(), dest)
		if !errors.Is(err, ErrProbe) {
			t.Errorf("%s: got %v, want an ErrProbe refusal", dest, err)
		}
	}
}

func TestAzureEgressProbeScript(t *testing.T) {
	plain := probeScript("https://example.com/", "example.com", "443", "")
	if !strings.Contains(plain, "reach ls-remote https://example.com/ && exit 0") || strings.Contains(plain, "curloptResolve") {
		t.Errorf("plain probe:\n%s", plain)
	}
	if !strings.Contains(plain, "http.sslVerify=true") || !strings.Contains(plain, "Recv header: HTTP/") {
		t.Errorf("a probe must count only an HTTP response over verified TLS:\n%s", plain)
	}
	via := probeScript("https://example.com/", "example.com", "443", "management.azure.com")
	if !strings.Contains(via, "getent ahostsv4 management.azure.com") ||
		!strings.Contains(via, `reach -c "http.curloptResolve=example.com:443:$ip" ls-remote https://example.com/ && exit 0`) {
		t.Errorf("connect-to probe:\n%s", via)
	}
}

func TestAzureEgressMinimalIsTheDocumentedException(t *testing.T) {
	eg := (&AzureHost{profile: "minimal"}).Egress()
	if eg.Tested || eg.Hardened || eg.OtherNetworks != nil || eg.Reason == "" {
		t.Errorf("minimal: %+v", eg)
	}
	eg = (&AzureHost{profile: "hardened"}).Egress()
	if !eg.Tested || !eg.Hardened || eg.Allowed != azureEgressControl || eg.Probe == nil || eg.OtherNetworks == nil {
		t.Errorf("hardened: %+v", eg)
	}
}

// A storage request from outside the platform's network is judged by where it
// came from: past the network rules from an address inside an operator range
// proves nothing, from outside every range it is a violation, and a request
// that got no answer from the store is never held or violated.
func TestAzureStoreNetworkJudging(t *testing.T) {
	refused := &azcore.ResponseError{StatusCode: http.StatusForbidden, ErrorCode: "AuthorizationFailure"}
	notFound := &azcore.ResponseError{StatusCode: http.StatusNotFound, ErrorCode: "BlobNotFound"}
	denied := &azcore.ResponseError{StatusCode: http.StatusForbidden, ErrorCode: "AuthorizationPermissionMismatch"}
	transport := errors.New("dial tcp: connection refused")
	for _, c := range []struct {
		name         string
		err          error
		ranges       int
		outside      bool
		refused      bool
		inconclusive bool
	}{
		{"network refusal, direct", refused, 1, false, true, false},
		{"network refusal, through the proxy", refused, 1, true, true, false},
		{"past the network from this machine, operator ranges set", notFound, 1, false, false, true},
		{"past the network from outside every range", notFound, 1, true, false, false},
		{"an access-control refusal is past the network, from outside", denied, 1, true, false, false},
		{"past the network, no operator range", nil, 0, false, false, false},
		{"no answer from storage, direct", transport, 1, false, false, true},
		{"no answer from storage, through the proxy", transport, 1, true, false, true},
	} {
		a := judgeStoreNetwork("target", c.err, c.ranges, c.outside)
		if a.Refused != c.refused || (a.Inconclusive != "") != c.inconclusive {
			t.Errorf("%s: refused %v, inconclusive %q", c.name, a.Refused, a.Inconclusive)
		}
	}
	firewall := &azcore.ResponseError{StatusCode: http.StatusForbidden, ErrorCode: "Forbidden", RawResponse: &http.Response{
		StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"Forbidden","innererror":{"code":"ForbiddenByFirewall"}}}`)),
		Request: httptest.NewRequest(http.MethodGet, "https://vault.example/secrets/x", nil),
	}}
	if a := judgeVaultNetwork("vault", firewall, true); !a.Refused || a.Inconclusive != "" {
		t.Errorf("vault firewall refusal: %+v", a)
	}
	if a := judgeVaultNetwork("vault", nil, true); a.Refused || a.Inconclusive != "" {
		t.Errorf("vault read allowed must be a violation: %+v", a)
	}
	if a := judgeVaultNetwork("vault", transport, false); a.Refused || a.Inconclusive == "" {
		t.Errorf("vault with no answer must be inconclusive: %+v", a)
	}
}

func TestAzureOutsideProxyTransport(t *testing.T) {
	if hc, err := outsideTransport(""); hc != nil || err != nil {
		t.Errorf("unset: %v, %v", hc, err)
	}
	for _, bad := range []string{"ftp://h:1", "h:3128", "http://", "http://h:1/path", "://x"} {
		if _, err := outsideTransport(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	hc, err := outsideTransport("http://p:secret@proxy.example:3128")
	if err != nil {
		t.Fatal(err)
	}
	u, err := hc.Transport.(*http.Transport).Proxy(httptest.NewRequest(http.MethodGet, "https://acct.blob.core.windows.net/c", nil))
	if err != nil || u == nil || u.Host != "proxy.example:3128" || u.User.Username() != "p" {
		t.Errorf("store requests must go through the proxy: %v, %v", u, err)
	}
}
