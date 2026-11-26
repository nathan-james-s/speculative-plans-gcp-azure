package conformance

import (
	"context"
	"errors"
	"strings"
	"testing"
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
