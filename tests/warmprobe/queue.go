package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"
)

// queueConfig is the queue mode's settings.
type queueConfig struct {
	QueueURL   string        // https://<account>.queue.core.windows.net/<queue>
	ClientID   string        // the workspace's plan identity (AZURE_CLIENT_ID)
	Poll       time.Duration // between receives
	Visibility time.Duration // the visibility timeout a receive sets
	Hold       time.Duration // how long a taken message is held, standing in for a run
	Wait       time.Duration // how long to wait for a message before exiting
}

// queueAPI is the part of a queue client the probe uses.
type queueAPI interface {
	DequeueMessage(ctx context.Context, o *azqueue.DequeueMessageOptions) (azqueue.DequeueMessagesResponse, error)
	DeleteMessage(ctx context.Context, messageID, popReceipt string, o *azqueue.DeleteMessageOptions) (azqueue.DeleteMessageResponse, error)
}

// queue takes one message the way the warm runner does: receive with a
// visibility timeout, delete, then hold it for cfg.Hold without running it.
// Each message's pickup time is from its insertion to its receipt. The run
// the message names is never executed.
func queue(ctx context.Context, w io.Writer, cfg queueConfig) error {
	if cfg.QueueURL == "" || cfg.ClientID == "" {
		return errors.New("PROBE_QUEUE_URL and AZURE_CLIENT_ID are required")
	}
	cred, err := azidentity.NewManagedIdentityCredential(&azidentity.ManagedIdentityCredentialOptions{ID: azidentity.ClientID(cfg.ClientID)})
	if err != nil {
		return err
	}
	q, err := azqueue.NewQueueClient(cfg.QueueURL, cred, nil)
	if err != nil {
		return err
	}
	return takeOne(ctx, w, q, cfg, time.Now)
}

// takeOne polls q until it receives a message or cfg.Wait passes.
func takeOne(ctx context.Context, w io.Writer, q queueAPI, cfg queueConfig, now func() time.Time) error {
	deadline := now().Add(cfg.Wait)
	secs := min(max(int64(cfg.Visibility/time.Second), 0), 7*24*3600) // the queue's limit is 7 days
	vis := int32(secs)                                                // #nosec G115 -- clamped above
	for {
		resp, err := q.DequeueMessage(ctx, &azqueue.DequeueMessageOptions{VisibilityTimeout: &vis})
		got := now().UTC()
		if err != nil {
			emit(w, Event{Probe: "error", Error: err.Error()})
		} else if len(resp.Messages) > 0 && resp.Messages[0] != nil {
			m := resp.Messages[0]
			e := Event{Probe: "took", Time: got, MessageID: deref(m.MessageID), RunID: runID(deref(m.MessageText))}
			if m.InsertionTime != nil {
				e.Inserted = m.InsertionTime.UTC()
				e.PickupMS = got.Sub(e.Inserted).Milliseconds()
			}
			if m.DequeueCount != nil {
				e.Dequeues = *m.DequeueCount
			}
			if _, err := q.DeleteMessage(ctx, deref(m.MessageID), deref(m.PopReceipt), nil); err != nil {
				e.Error = "delete: " + err.Error()
			}
			emit(w, e)
			if err := sleep(ctx, cfg.Hold); err != nil {
				return err
			}
			emit(w, Event{Probe: "exit"})
			return nil
		}
		if now().After(deadline) {
			emit(w, Event{Probe: "empty"})
			emit(w, Event{Probe: "exit"})
			return nil
		}
		if err := sleep(ctx, cfg.Poll); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// runID reads the run a dispatch message names: JSON with run_id, as is or
// base64-encoded.
func runID(text string) string {
	var m struct {
		RunID string `json:"run_id"`
	}
	if json.Unmarshal([]byte(text), &m) == nil && m.RunID != "" {
		return m.RunID
	}
	if data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text)); err == nil && json.Unmarshal(data, &m) == nil {
		return m.RunID
	}
	return ""
}
