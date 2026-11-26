package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
	"github.com/nathan-james-s/speculative-plans-gcp-azure/internal/config"
)

func azureRunnerConfig() config.Runner {
	return config.Runner{
		Common:    config.Common{Host: config.HostAzure, Stores: map[string]string{azure.StoreDispatch: "https://plat.queue.core.windows.net", azure.StoreIdentity: "client"}},
		Workspace: ws,
		Mode:      config.ModeWarm,
		RunClaim:  true,
	}
}

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

// The Azure host registers its offer source.
func TestAzureRegistersAWarmSource(t *testing.T) {
	if warmSources[config.HostAzure] == nil {
		t.Fatal("no warm source for the Azure host")
	}
}

func TestWarmPollInterval(t *testing.T) {
	for v, want := range map[string]string{"": "3s", "1s": "1s", "10s": "10s", "2500ms": "2.5s"} {
		got, err := warmPollInterval(v)
		if err != nil || got.String() != want {
			t.Errorf("%q: %v, %v; want %s", v, got, err, want)
		}
	}
	for _, v := range []string{"0s", "999ms", "11s", "3", "-3s", "soon"} {
		if _, err := warmPollInterval(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// The source hands the instance each message it holds, as an offer with the
// message's insertion time and its delete as the acknowledgement, and waits at
// the configured interval while the queue is empty.
func TestAzureWarmSourceOffersWhatItHolds(t *testing.T) {
	inserted := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	calls, deletes := 0, 0
	build := func(cfg config.Runner) (func(context.Context) (azure.Held, error), error) {
		if cfg.Workspace != ws {
			t.Errorf("receiver for %q", cfg.Workspace)
		}
		return func(context.Context) (azure.Held, error) {
			calls++
			if calls < 2 {
				return azure.Held{}, azure.ErrNoRun
			}
			return azure.Held{Received: azure.Received{Workspace: ws, RunID: runA, Inserted: inserted},
				Delete: func(context.Context) error { deletes++; return nil }}, nil
		}, nil
	}
	src, err := newAzureWarmSource(azureRunnerConfig(), envOf(map[string]string{warmPollEnv: "1s", "CONTAINER_APP_REPLICA_NAME": "wr-payments-dev--abc-1"}), build)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	o, err := src.Next(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if o.Workspace != ws || o.RunID != runA || !o.Sent.Equal(inserted) || o.Ack == nil {
		t.Fatalf("offer %+v", o)
	}
	if deletes != 0 {
		t.Fatal("the message was deleted before the instance acknowledged it")
	}
	if err := o.Ack(context.Background()); err != nil || deletes != 1 {
		t.Fatalf("ack: %v, %d deletes", err, deletes)
	}
	if d := time.Since(start); d < time.Second {
		t.Fatalf("took %s; the source must wait the poll interval after an empty queue", d)
	}
	if src.Instance == "" {
		t.Fatal("no instance name")
	}
}

// An offer the receiver refused is never handed on; the source keeps waiting.
func TestAzureWarmSourceSkipsRefusedMessages(t *testing.T) {
	results := []error{fmt.Errorf("x: %w", azure.ErrMessageRefused), fmt.Errorf("y: %w", azure.ErrMessageRefused), nil}
	i := 0
	build := func(config.Runner) (func(context.Context) (azure.Held, error), error) {
		return func(context.Context) (azure.Held, error) {
			err := results[i]
			i++
			if err != nil {
				return azure.Held{}, err
			}
			return azure.Held{Received: azure.Received{Workspace: ws, RunID: runB}, Delete: func(context.Context) error { return nil }}, nil
		}, nil
	}
	src, err := newAzureWarmSource(azureRunnerConfig(), envOf(nil), build)
	if err != nil {
		t.Fatal(err)
	}
	o, err := src.Next(context.Background())
	if err != nil || o.RunID != runB || i != 3 {
		t.Fatalf("offer %+v, %v after %d receives", o, err, i)
	}
}

// A misconfigured source stops the instance before it waits.
func TestAzureWarmSourceRefusesBadSettings(t *testing.T) {
	ok := func(config.Runner) (func(context.Context) (azure.Held, error), error) {
		return func(context.Context) (azure.Held, error) { return azure.Held{}, azure.ErrNoRun }, nil
	}
	cfg := azureRunnerConfig()
	if _, err := newAzureWarmSource(cfg, envOf(map[string]string{warmPollEnv: "30s"}), ok); err == nil {
		t.Error("a poll interval of 30s was accepted")
	}
	noQueue := azureRunnerConfig()
	delete(noQueue.Stores, azure.StoreDispatch)
	if _, err := newAzureWarmSource(noQueue, envOf(nil), ok); err == nil {
		t.Error("a source without a queue endpoint was built")
	}
	boom := errors.New("no credential")
	if _, err := newAzureWarmSource(cfg, envOf(nil), func(config.Runner) (func(context.Context) (azure.Held, error), error) {
		return nil, boom
	}); !errors.Is(err, boom) {
		t.Errorf("err = %v, want the receiver's error", err)
	}
}

// Two containers of one replica (an in-place restart) get different names;
// the cgroup path is the one Container Apps gives a container.
func TestAzureInstanceNamesTheContainer(t *testing.T) {
	now := time.Date(2026, 11, 22, 7, 0, 0, 5, time.UTC)
	v1 := "12:pids:/default/5f3c9e1a7b2d4c6e8f0a1b3c5d7e9f02\n0::/default/5f3c9e1a7b2d4c6e8f0a1b3c5d7e9f02\n"
	v2 := "0::/kubepods/besteffort/pod1/cri-containerd-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef.scope\n"
	for _, tc := range []struct{ replica, cgroup, want string }{
		{"wr-payments-dev--r1-5d9c-x", v1, "wr-payments-dev--r1-5d9c-x/5f3c9e1a7b2d"},
		{"wr-payments-dev--r1-5d9c-x", v2, "wr-payments-dev--r1-5d9c-x/0123456789ab"},
		{"wr-payments-dev--r1-5d9c-x", "0::/\n", "wr-payments-dev--r1-5d9c-x@20261122T070000.000000005Z"},
		{"", "0::/default/short\n", "replica@20261122T070000.000000005Z"},
		{"r", "0::/default/5F3C9E1A7B2D4C6E8F0A1B3C5D7E9F02\n", "r@20261122T070000.000000005Z"},
	} {
		if got := instanceOf(tc.replica, tc.cgroup, now); got != tc.want {
			t.Errorf("instanceOf(%q, %q) = %q, want %q", tc.replica, tc.cgroup, got, tc.want)
		}
	}
}

// When the instance is stopped while it waits, the source returns at once.
func TestAzureWarmSourceStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	build := func(config.Runner) (func(context.Context) (azure.Held, error), error) {
		return func(context.Context) (azure.Held, error) {
			cancel()
			return azure.Held{}, azure.ErrNoRun
		}, nil
	}
	src, err := newAzureWarmSource(azureRunnerConfig(), envOf(map[string]string{warmPollEnv: "10s"}), build)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := src.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the source kept waiting after its context ended")
	}
}
