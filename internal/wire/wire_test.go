package wire

import (
	"context"
	"testing"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

func TestRunnerHostHasNoRecordStoreOrDispatcher(t *testing.T) {
	h, err := RunnerHost(context.Background(), config.Common{Host: config.HostMemory})
	if err != nil {
		t.Fatal(err)
	}
	if h.Records != nil || h.Dispatcher != nil {
		t.Fatal("a runner must not be given the record store or a dispatcher")
	}
	if h.Blobs == nil || h.Secrets == nil || h.Identity == nil {
		t.Fatal("a runner needs blobs, secrets, and its identity")
	}
}

func TestAPIHostIsComplete(t *testing.T) {
	h, err := Host(context.Background(), config.Common{Host: config.HostMemory}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h.Records == nil || h.Dispatcher == nil || h.Blobs == nil {
		t.Fatal("the API host must be complete")
	}
}

func TestUnbuiltHostsFailClearly(t *testing.T) {
	for _, k := range []config.HostKind{config.HostAzure, config.HostGCP, "aws"} {
		if _, err := Host(context.Background(), config.Common{Host: k}, nil); err == nil {
			t.Errorf("host %q: expected an error", k)
		}
	}
}
