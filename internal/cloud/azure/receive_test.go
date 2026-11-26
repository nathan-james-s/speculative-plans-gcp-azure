package azure

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azqueue"
)

// fakeQueue serves the two queue operations a receiver uses: dequeue (GET
// /<queue>/messages) and delete (DELETE /<queue>/messages/<id>). A received
// message stays hidden until it is deleted or its hold ends (expire); a
// message received again gets a new pop receipt, and a delete with an old
// one is refused, as Azure Storage does.
type fakeQueue struct {
	mu       sync.Mutex
	queue    string
	messages []string // message texts never received, oldest first
	inserted time.Time
	// deleteStatus, when set, is returned by every delete instead of 204.
	deleteStatus int
	// dequeueStatus, when set, is returned by every dequeue.
	dequeueStatus int
	dequeues      []string          // the visibilitytimeout of each dequeue
	deletes       []string          // "<id>/<pop receipt>"
	hidden        map[string]string // id -> text of every received message not deleted
	receipts      map[string]string // id -> its current pop receipt
	back          []string          // ids of received messages whose hold ended
	received      map[string]int64  // id -> how many times it was received
}

// expire ends the hold of every received message not deleted: each is
// visible again, ahead of messages never received.
func (f *fakeQueue) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.hidden))
	for id := range f.hidden {
		if !slices.Contains(f.back, id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	f.back = append(f.back, ids...)
}

func mapHas(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

// left counts messages on the queue, visible or hidden.
func (f *fakeQueue) left() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.messages) + len(f.hidden)
}

type xmlMessage struct {
	XMLName         xml.Name `xml:"QueueMessage"`
	MessageID       string   `xml:"MessageId"`
	InsertionTime   string   `xml:"InsertionTime"`
	ExpirationTime  string   `xml:"ExpirationTime"`
	PopReceipt      string   `xml:"PopReceipt"`
	TimeNextVisible string   `xml:"TimeNextVisible"`
	DequeueCount    int64    `xml:"DequeueCount"`
	MessageText     string   `xml:"MessageText"`
}

type xmlList struct {
	XMLName  xml.Name     `xml:"QueueMessagesList"`
	Messages []xmlMessage `xml:"QueueMessage"`
}

func (f *fakeQueue) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(r.URL.Path, "/"+f.queue+"/messages") {
		http.Error(w, "unknown queue "+r.URL.Path, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodGet:
		f.dequeues = append(f.dequeues, r.URL.Query().Get("visibilitytimeout"))
		if f.dequeueStatus != 0 {
			w.Header().Set("x-ms-error-code", "AuthorizationPermissionMismatch")
			w.WriteHeader(f.dequeueStatus)
			return
		}
		list := xmlList{}
		var id, text, receipt string
		switch {
		case len(f.back) > 0:
			id = f.back[0]
			f.back = f.back[1:]
			text, receipt = f.hidden[id], fmt.Sprintf("pr-%s-%d", id, len(f.dequeues))
		case len(f.messages) > 0:
			id = fmt.Sprintf("m%d", len(f.dequeues))
			text, receipt = f.messages[0], "pr-"+id
			f.messages = f.messages[1:]
		}
		if id != "" {
			f.hidden[id], f.receipts[id] = text, receipt
			f.received[id]++
			ts := f.inserted.UTC().Format(http.TimeFormat)
			list.Messages = []xmlMessage{{MessageID: id, InsertionTime: ts, ExpirationTime: ts, PopReceipt: receipt,
				TimeNextVisible: ts, DequeueCount: f.received[id], MessageText: text}}
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(list)
	case http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/"+f.queue+"/messages/")
		receipt := r.URL.Query().Get("popreceipt")
		f.deletes = append(f.deletes, id+"/"+receipt)
		switch {
		case f.deleteStatus != 0:
			w.Header().Set("x-ms-error-code", "MessageNotFound")
			w.WriteHeader(f.deleteStatus)
			return
		case !mapHas(f.hidden, id):
			w.Header().Set("x-ms-error-code", "MessageNotFound")
			w.WriteHeader(http.StatusNotFound)
			return
		case f.receipts[id] != receipt:
			w.Header().Set("x-ms-error-code", "PopReceiptMismatch")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		delete(f.hidden, id)
		delete(f.receipts, id)
		f.back = slices.DeleteFunc(f.back, func(b string) bool { return b == id })
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
	}
}

type staticToken struct{}

func (staticToken) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "t", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

func newFakeReceiver(t *testing.T, workspace string, messages ...string) (*QueueReceiver, *fakeQueue) {
	t.Helper()
	f := &fakeQueue{queue: QueueName(workspace), messages: messages, hidden: map[string]string{}, receipts: map[string]string{}, received: map[string]int64{},
		inserted: time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	opts := &azqueue.ClientOptions{ClientOptions: azcore.ClientOptions{
		Transport: srv.Client(),
		Retry:     policy.RetryOptions{MaxRetries: -1},
	}}
	r, err := NewQueueReceiver(srv.URL, staticToken{}, workspace, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r, f
}

func msg(ws, run string) string { return fmt.Sprintf(`{"workspace":%q,"run_id":%q}`, ws, run) }

func TestReceiveTakesOneMessageAndDeletesItFirst(t *testing.T) {
	r, f := newFakeReceiver(t, "payments-dev", msg("payments-dev", "run-1"), msg("payments-dev", "run-2"))
	got, err := r.Receive(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := Received{Workspace: "payments-dev", RunID: "run-1", Inserted: f.inserted, Deliveries: 1}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if len(f.dequeues) != 1 || f.dequeues[0] != "300" {
		t.Fatalf("dequeues %v, want one with a 300 s visibility timeout", f.dequeues)
	}
	if len(f.deletes) != 1 || f.deletes[0] != "m1/pr-m1" || len(f.hidden) != 0 {
		t.Fatalf("deletes %v (hidden %v), want the message deleted with its pop receipt", f.deletes, f.hidden)
	}
	if len(f.messages) != 1 {
		t.Fatalf("%d messages left, want 1: one receive takes one message", len(f.messages))
	}
}

func TestReceiveOnAnEmptyQueue(t *testing.T) {
	r, f := newFakeReceiver(t, "payments-dev")
	if _, err := r.Receive(context.Background()); !errors.Is(err, ErrNoRun) {
		t.Fatalf("err = %v, want ErrNoRun", err)
	}
	if len(f.deletes) != 0 {
		t.Fatalf("deleted %v from an empty queue", f.deletes)
	}
}

// A message the runner may not use is still taken off the queue (deleted
// before it is read), so it never starts another execution, and it is refused.
func TestReceiveRefusesAndConsumesUnusableMessages(t *testing.T) {
	for name, text := range map[string]string{
		"another workspace":    msg("network-prod", "run-1"),
		"malformed run ID":     msg("payments-dev", "../../content"),
		"empty run ID":         msg("payments-dev", ""),
		"not JSON":             "run-1",
		"workspace by prefix":  msg("payments-dev-2", "run-1"),
		"workspace with a dot": msg("payments-dev.", "run-1"),
	} {
		t.Run(name, func(t *testing.T) {
			r, f := newFakeReceiver(t, "payments-dev", text)
			_, err := r.Receive(context.Background())
			if !errors.Is(err, ErrMessageRefused) {
				t.Fatalf("err = %v, want ErrMessageRefused", err)
			}
			if len(f.deletes) != 1 || len(f.hidden) != 0 {
				t.Fatalf("deletes %v, want the refused message deleted", f.deletes)
			}
		})
	}
}

// The message is hidden from every other receiver once received, so a delete
// that finds it gone was an earlier attempt of the same delete: the message is
// gone, and the run is this receiver's.
func TestReceiveTreatsAMessageAlreadyGoneAsDeleted(t *testing.T) {
	r, f := newFakeReceiver(t, "payments-dev", msg("payments-dev", "run-1"))
	f.deleteStatus = http.StatusNotFound
	got, err := r.Receive(context.Background())
	if err != nil || got.RunID != "run-1" {
		t.Fatalf("got %+v, %v; want run-1", got, err)
	}
}

func TestReceiveFailsWhenTheDeleteFails(t *testing.T) {
	r, f := newFakeReceiver(t, "payments-dev", msg("payments-dev", "run-1"))
	f.deleteStatus = http.StatusInternalServerError
	_, err := r.Receive(context.Background())
	if err == nil || errors.Is(err, ErrMessageRefused) || errors.Is(err, ErrNoRun) {
		t.Fatalf("err = %v, want a delete error", err)
	}
}

func TestReceiveFailsWhenTheDequeueIsRefused(t *testing.T) {
	r, f := newFakeReceiver(t, "payments-dev", msg("payments-dev", "run-1"))
	f.dequeueStatus = http.StatusForbidden
	_, err := r.Receive(context.Background())
	if err == nil || errors.Is(err, ErrNoRun) || errors.Is(err, ErrMessageRefused) {
		t.Fatalf("err = %v, want the dequeue error", err)
	}
	if len(f.deletes) != 0 {
		t.Fatalf("deleted %v", f.deletes)
	}
}

func TestNewQueueReceiverNeedsAWorkspace(t *testing.T) {
	if _, err := NewQueueReceiver("https://acct.queue.core.windows.net", staticToken{}, "", nil); err == nil {
		t.Fatal("a receiver without a workspace was built")
	}
}

// A warm instance holds a message: received hidden for holdTimeout and
// validated, not deleted. Only Held.Delete, after the claim, deletes it.
func TestHoldKeepsTheMessageUntilItIsDeleted(t *testing.T) {
	r, f := newFakeReceiver(t, "payments-dev", msg("payments-dev", "run-1"), msg("payments-dev", "run-2"))
	h, err := r.Hold(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := (Received{Workspace: "payments-dev", RunID: "run-1", Inserted: f.inserted, Deliveries: 1}); h.Received != want || h.Delete == nil {
		t.Fatalf("held %+v, want %+v", h.Received, want)
	}
	if len(f.dequeues) != 1 || f.dequeues[0] != "30" {
		t.Fatalf("dequeues %v, want one with a 30 s visibility timeout", f.dequeues)
	}
	if len(f.deletes) != 0 || f.left() != 2 {
		t.Fatalf("deletes %v, %d messages left: a held message must stay on the queue", f.deletes, f.left())
	}
	if err := h.Delete(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.deletes) != 1 || f.deletes[0] != "m1/pr-m1" || f.left() != 1 {
		t.Fatalf("deletes %v, %d left, want the held message deleted with its pop receipt", f.deletes, f.left())
	}
}

// A held message that is never deleted (its claim failed, or the instance
// stopped before claiming) comes back when its hold ends, and the job then
// takes it as usual: the run is not lost.
func TestAHeldMessageNotDeletedComesBackForTheJob(t *testing.T) {
	r, f := newFakeReceiver(t, "payments-dev", msg("payments-dev", "run-1"))
	if _, err := r.Hold(context.Background()); err != nil {
		t.Fatal(err)
	}
	// While held, nobody else receives it.
	if _, err := r.Receive(context.Background()); !errors.Is(err, ErrNoRun) {
		t.Fatalf("a held message was received: %v", err)
	}
	f.expire()
	got, err := r.Receive(context.Background()) // the job's ClaimRun
	if err != nil || got.RunID != "run-1" || got.Deliveries != 2 {
		t.Fatalf("the job got %+v, %v; want run-1 on its second delivery", got, err)
	}
	if f.left() != 0 {
		t.Fatalf("%d messages left after the job took it", f.left())
	}
}

// A message whose hold ended after its run was claimed, and that another
// receiver took meanwhile, can't be deleted with the old pop receipt: the
// delete reports an error, and the message is the other receiver's (which
// finds the run claimed). A message already gone counts as deleted.
func TestDeletingAHeldMessageAfterItsHoldEnded(t *testing.T) {
	r, f := newFakeReceiver(t, "payments-dev", msg("payments-dev", "run-1"))
	h, err := r.Hold(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.expire()
	again, err := r.Hold(context.Background())
	if err != nil || again.RunID != "run-1" {
		t.Fatalf("held again: %+v, %v", again, err)
	}
	if err := h.Delete(context.Background()); err == nil {
		t.Fatal("a delete with a stale pop receipt succeeded")
	}
	if f.left() != 1 {
		t.Fatalf("%d left, want the message still there for its new holder", f.left())
	}
	if err := again.Delete(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := again.Delete(context.Background()); err != nil {
		t.Fatalf("deleting a message already gone: %v", err)
	}
}

// A message no runner may use is deleted at once and refused, as Receive does.
func TestHoldRefusesAndDeletesUnusableMessages(t *testing.T) {
	for name, text := range map[string]string{
		"another workspace": msg("network-prod", "run-1"),
		"malformed run ID":  msg("payments-dev", "../../content"),
		"not JSON":          "run-1",
	} {
		t.Run(name, func(t *testing.T) {
			r, f := newFakeReceiver(t, "payments-dev", text)
			if _, err := r.Hold(context.Background()); !errors.Is(err, ErrMessageRefused) {
				t.Fatalf("err = %v, want ErrMessageRefused", err)
			}
			if len(f.deletes) != 1 || f.left() != 0 {
				t.Fatalf("deletes %v, %d left, want the refused message deleted", f.deletes, f.left())
			}
		})
	}
	r, _ := newFakeReceiver(t, "payments-dev")
	if _, err := r.Hold(context.Background()); !errors.Is(err, ErrNoRun) {
		t.Fatalf("empty queue: %v", err)
	}
}

// fakeReceive returns scripted results, one per call.
type fakeReceive struct {
	results []error
	got     Received
	calls   int
	sleeps  []time.Duration
}

func (f *fakeReceive) receive(context.Context) (Held, error) {
	i := f.calls
	f.calls++
	if i >= len(f.results) {
		return Held{}, ErrNoRun
	}
	if f.results[i] == nil {
		return Held{Received: f.got}, nil
	}
	return Held{}, f.results[i]
}

func (f *fakeReceive) sleep(_ context.Context, d time.Duration) error {
	f.sleeps = append(f.sleeps, d)
	return nil
}

func TestPollerWaitsAtTheIntervalWhileTheQueueIsEmpty(t *testing.T) {
	f := &fakeReceive{results: []error{ErrNoRun, ErrNoRun, ErrNoRun, nil}, got: Received{Workspace: "w", RunID: "r"}}
	p := QueuePoller{Receive: f.receive, Interval: 3 * time.Second, Sleep: f.sleep}
	got, err := p.Next(context.Background())
	if err != nil || got.RunID != "r" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if fmt.Sprint(f.sleeps) != "[3s 3s 3s]" {
		t.Fatalf("sleeps %v", f.sleeps)
	}
}

func TestPollerDropsRefusedMessagesAndKeepsWaiting(t *testing.T) {
	refused := fmt.Errorf("x: %w", ErrMessageRefused)
	f := &fakeReceive{results: []error{refused, refused, nil}, got: Received{RunID: "r"}}
	p := QueuePoller{Receive: f.receive, Interval: time.Second, Sleep: f.sleep}
	if got, err := p.Next(context.Background()); err != nil || got.RunID != "r" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(f.sleeps) != 0 {
		t.Fatalf("slept %v after a refused message; the next may be waiting", f.sleeps)
	}
}

func TestPollerRetriesFailuresWithBackoffThenGivesUp(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeReceive{results: []error{boom, boom, ErrNoRun, boom, boom, boom, boom, boom, boom}}
	p := QueuePoller{Receive: f.receive, Interval: 5 * time.Second, MaxFailures: 6, Sleep: f.sleep}
	_, err := p.Next(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom after 6 failures in a row", err)
	}
	// Two failures (5 s, 10 s), an empty queue resets (5 s), then six failures:
	// 5, 10, 20, 30, 30, and the sixth gives up.
	if want := "[5s 10s 5s 5s 10s 20s 30s 30s]"; fmt.Sprint(f.sleeps) != want {
		t.Fatalf("sleeps %v, want %s", f.sleeps, want)
	}
	if f.calls != 9 {
		t.Fatalf("%d receives, want 9", f.calls)
	}
}

func TestPollerStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	p := QueuePoller{Interval: time.Hour, Receive: func(context.Context) (Held, error) {
		calls++
		cancel()
		return Held{}, ErrNoRun
	}}
	if _, err := p.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Fatalf("%d receives", calls)
	}
	if _, err := (&QueuePoller{}).Next(context.Background()); err == nil {
		t.Fatal("an unconfigured poller ran")
	}
}
