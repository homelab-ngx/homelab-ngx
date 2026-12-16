package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/store/storetest"
)

// push is one notification the fake webhook received.
type push struct {
	title, message, key, url, severity string
}

// newHook is a fake webhook receiver answering status to every POST.
func newHook(t *testing.T, status int) (*httptest.Server, *[]push) {
	t.Helper()
	var mu sync.Mutex
	var got []push
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("unexpected call %s %s", r.Method, r.Header.Get("Authorization"))
		}
		var b Payload
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Errorf("body: %v", err)
		}
		if b.SentAt == 0 {
			t.Error("no sent_at")
		}
		mu.Lock()
		got = append(got, push{b.Title, b.Message, b.Key, b.URL, string(b.Severity)})
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

const testToken = "0123456789abcdef0123456789abcdef"

func testNotifier(t *testing.T, hookURL string, now *time.Time) *Notifier {
	t.Helper()
	return testNotifierStore(t, hookURL, now, nil)
}

// fixed is a fixed list of channels.
type fixed []Target

func (f fixed) Targets(context.Context) ([]Target, error) { return f, nil }

// testNotifierStore builds a notifier with one webhook channel "test" at
// hookURL; "" means no channel.
func testNotifierStore(t *testing.T, hookURL string, now *time.Time, st Store) *Notifier {
	t.Helper()
	cfg := Config{LinkBase: "https://homelab.example.com"}
	if hookURL != "" {
		cfg.Targets = fixed{{Name: "test", Sender: Webhook{URL: hookURL, Token: testToken}}}
	}
	return New(cfg, st, func() time.Time { return *now })
}

// eachStore runs fn against every Store implementation (nil = in-memory).
func eachStore(t *testing.T, fn func(t *testing.T, st Store)) {
	t.Run("memory", func(t *testing.T) { t.Parallel(); fn(t, nil) })
	t.Run("db", func(t *testing.T) {
		t.Parallel()
		s, _ := storetest.Open(t)
		fn(t, NewDBStore(s))
	})
}

func TestReconcileDedupReminderResolve(t *testing.T) {
	t.Parallel()
	eachStore(t, testReconcileDedupReminderResolve)
}

func testReconcileDedupReminderResolve(t *testing.T, st Store) {
	srv, got := newHook(t, 200)
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	n := testNotifierStore(t, srv.URL, &now, st)
	ctx := context.Background()
	disk := Problem{Key: "audit:disk", Title: "Disk almost full", Detail: "/pool 95%", Path: "/storage"}

	for i := 0; i < 3; i++ {
		if _, err := n.Reconcile(ctx, "audit:", []Problem{disk}); err != nil {
			t.Fatal(err)
		}
	}
	if len(*got) != 1 {
		t.Fatalf("repeated runs pushed %d times, want 1", len(*got))
	}
	p := (*got)[0]
	want := push{title: "Disk almost full", message: "Disk almost full · /pool 95%", key: "audit:disk",
		url: "https://homelab.example.com/storage", severity: "alert"}
	if p != want {
		t.Fatalf("push = %+v, want %+v", p, want)
	}

	now = now.Add(25 * time.Hour)
	if res, _ := n.Reconcile(ctx, "audit:", []Problem{disk}); len(res.Reminded) != 1 {
		t.Fatalf("no reminder after 25h: %+v", res)
	}
	if len(*got) != 2 {
		t.Fatalf("pushes = %d, want 2", len(*got))
	}

	res, _ := n.Reconcile(ctx, "audit:", nil)
	if len(res.Resolved) != 1 || len(*got) != 3 {
		t.Fatalf("resolve: res=%+v pushes=%d", res, len(*got))
	}
	// The resolved note carries the alert's key, so a channel can replace it,
	// and links where the alert did.
	if last := (*got)[2]; last != (push{title: "Resolved: Disk almost full", key: "audit:disk",
		url: "https://homelab.example.com/storage", severity: "info"}) {
		t.Fatalf("resolved push = %+v", last)
	}
	if _, _ = n.Reconcile(ctx, "audit:", nil); len(*got) != 3 {
		t.Fatal("resolved problem pushed again")
	}
}

func TestScopeIsolation(t *testing.T) {
	t.Parallel()
	srv, got := newHook(t, 200)
	now := time.Now()
	n := testNotifier(t, srv.URL, &now)
	ctx := context.Background()
	_, _ = n.Report(ctx, Problem{Key: "unit:a", Title: "a failing"})
	// An audit reconcile with no problems must not resolve an unrelated unit.
	_, _ = n.Reconcile(ctx, "audit:", nil)
	if len(*got) != 1 {
		t.Fatalf("pushes = %d, want 1", len(*got))
	}
	res, _ := n.Resolve(ctx, "unit:a")
	if len(res.Resolved) != 1 {
		t.Fatalf("resolve = %+v", res)
	}
}

func TestDeliveryFailureIsRecorded(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, st Store) {
		srv, _ := newHook(t, 503)
		now := time.Now()
		n := testNotifierStore(t, srv.URL, &now, st)
		ch, err := n.Send(context.Background(), Message{Severity: Alert, Title: "boom", Body: "x"})
		if err == nil || ch != "" {
			t.Fatalf("channel=%q err=%v", ch, err)
		}
		snap, _ := n.Snapshot(context.Background())
		if f, ok := snap.FailingChannels["test"]; !ok || !strings.Contains(f.Error, "503") {
			t.Fatalf("the channel is not reported failing: %+v", snap.FailingChannels)
		}
	})
}

// A plain send carries its severity, key and dashboard link; a message
// without a body has an empty message.
func TestSendMapping(t *testing.T) {
	t.Parallel()
	srv, got := newHook(t, 200)
	now := time.Now()
	n := testNotifier(t, srv.URL, &now)
	ctx := context.Background()
	if ch, err := n.Send(ctx, Message{Severity: Info, Title: "Backup finished", Body: "b2-backup ran", Path: "/backups"}); err != nil || ch != "test" {
		t.Fatalf("ch=%q err=%v", ch, err)
	}
	if _, err := n.Apply(ctx, NotifyRequest{Action: "send", Severity: Alert, Key: "update:build", Title: "Build failed"}); err != nil {
		t.Fatal(err)
	}
	want := []push{
		{title: "Backup finished", message: "b2-backup ran", url: "https://homelab.example.com/backups", severity: "info"},
		{title: "Build failed", key: "update:build", url: "https://homelab.example.com/", severity: "alert"},
	}
	if len(*got) != 2 || (*got)[0] != want[0] || (*got)[1] != want[1] {
		t.Fatalf("pushes = %+v, want %+v", *got, want)
	}
}

// Several problems in one message carry no tag: none of them may replace
// the others' notifications.
func TestGroupedMessageHasNoTag(t *testing.T) {
	t.Parallel()
	srv, got := newHook(t, 200)
	now := time.Now()
	n := testNotifier(t, srv.URL, &now)
	_, _ = n.Reconcile(context.Background(), "audit:", []Problem{{Key: "audit:a", Title: "a"}, {Key: "audit:b", Title: "b"}})
	if len(*got) != 1 || (*got)[0].key != "" || (*got)[0].title != "2 problems" {
		t.Fatalf("pushes = %+v", *got)
	}
}

// External delivery captures for webhook and ntfy across failure, reminder,
// grouped problems, and recovery.
func TestExternalDeliveryCaptures(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var ntfyBodies []map[string]any
	ntfySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("ntfy decode: %v", err)
		}
		mu.Lock()
		ntfyBodies = append(ntfyBodies, body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ntfySrv.Close)

	hookSrv, hookPushes := newHook(t, http.StatusOK)
	now := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	n := New(Config{
		LinkBase: "https://homelab.example.com",
		Targets: fixed{
			{Name: "hook", Sender: Webhook{URL: hookSrv.URL, Token: testToken}},
			{Name: "phone", Sender: Ntfy{Server: ntfySrv.URL, Topic: "homelab-test"}},
		},
	}, nil, func() time.Time { return now })

	ctx := context.Background()
	p1 := Problem{Key: "audit:disk", Title: "Disk check failed", Detail: "/pool is 95% full", Path: "/storage", Event: "doctor.check", Code: CodeCheckFailed, Fields: Fields{"check": "disk", "detail": "/pool is 95% full"}}
	if _, err := n.Reconcile(ctx, "audit:", []Problem{p1}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	if _, err := n.Reconcile(ctx, "audit:", []Problem{p1}); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Reconcile(ctx, "audit:", nil); err != nil {
		t.Fatal(err)
	}

	if len(*hookPushes) != 3 {
		t.Fatalf("webhook pushes = %d, want 3: %+v", len(*hookPushes), *hookPushes)
	}
	if (*hookPushes)[0].title != "Disk check failed" || (*hookPushes)[0].severity != "alert" {
		t.Fatalf("open webhook = %+v", (*hookPushes)[0])
	}
	if (*hookPushes)[1].title != "Reminder: Disk check failed" || (*hookPushes)[1].severity != "alert" {
		t.Fatalf("reminder webhook = %+v", (*hookPushes)[1])
	}
	if (*hookPushes)[2].title != "Resolved: Disk check failed" || (*hookPushes)[2].severity != "info" {
		t.Fatalf("resolved webhook = %+v", (*hookPushes)[2])
	}

	mu.Lock()
	defer mu.Unlock()
	if len(ntfyBodies) != 3 {
		t.Fatalf("ntfy pushes = %d, want 3", len(ntfyBodies))
	}
	if ntfyBodies[0]["title"] != "Disk check failed" || ntfyBodies[0]["priority"] != float64(4) {
		t.Fatalf("open ntfy = %+v", ntfyBodies[0])
	}
	if ntfyBodies[1]["title"] != "Reminder: Disk check failed" || ntfyBodies[1]["priority"] != float64(4) {
		t.Fatalf("reminder ntfy = %+v", ntfyBodies[1])
	}
	// Resolved has empty body so ntfy promotes title to message at default priority 3.
	if ntfyBodies[2]["message"] != "Resolved: Disk check failed" || ntfyBodies[2]["priority"] != float64(3) {
		t.Fatalf("resolved ntfy = %+v", ntfyBodies[2])
	}
}

func TestDisabledWithoutChannels(t *testing.T) {
	t.Parallel()
	now := time.Now()
	n := testNotifier(t, "", &now)
	if n.Enabled() {
		t.Fatal("enabled without a channel")
	}
	if _, err := n.Send(context.Background(), Message{Title: "x"}); err == nil {
		t.Fatal("send without a channel succeeded")
	}
}

func TestFailedDeliveryKeepsProblemRetryable(t *testing.T) {
	t.Parallel()
	srv, got := newHook(t, 500)
	now := time.Now()
	n := testNotifier(t, srv.URL, &now)
	p := Problem{Key: "audit:x", Title: "x"}
	_, _ = n.Reconcile(context.Background(), "audit:", []Problem{p})
	_, _ = n.Reconcile(context.Background(), "audit:", []Problem{p})
	if len(*got) != 2 {
		t.Fatalf("attempts = %d, want a retry each run", len(*got))
	}
	snap, _ := n.Snapshot(context.Background())
	if len(snap.Open) != 0 {
		t.Fatalf("undelivered problem recorded as open: %+v", snap.Open)
	}
}

func TestSnapshotDerivesFailingChannelsAndRecovers(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, st Store) {
		var status atomic.Int32
		status.Store(500)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(int(status.Load())) }))
		defer srv.Close()
		now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
		n := testNotifierStore(t, srv.URL, &now, st)
		ctx := context.Background()

		_, _ = n.Send(ctx, Message{Severity: Info, Title: "one"})
		first := now
		now = now.Add(time.Minute)
		_, _ = n.Send(ctx, Message{Severity: Info, Title: "two"})
		snap, err := n.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		f, ok := snap.FailingChannels["test"]
		if !ok || !f.Since.Equal(first) || f.Error == "" {
			t.Fatalf("failing = %+v", snap.FailingChannels)
		}
		if len(snap.History) != 2 || snap.History[0].Title != "one" || snap.History[1].Title != "two" {
			t.Fatalf("history (oldest first) = %+v", snap.History)
		}

		status.Store(200)
		now = now.Add(time.Minute)
		if ch, err := n.Send(ctx, Message{Severity: Info, Title: "three"}); err != nil || ch != "test" {
			t.Fatalf("ch=%q err=%v", ch, err)
		}
		snap, _ = n.Snapshot(ctx)
		if len(snap.FailingChannels) != 0 {
			t.Fatalf("channel should have recovered: %+v", snap.FailingChannels)
		}
		if snap.Open == nil || snap.History == nil {
			t.Fatal("snapshot maps must be non-nil")
		}
	})
}

func TestLogKindsKeysAndPagination(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, st Store) {
		srv, _ := newHook(t, 200)
		now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
		n := testNotifierStore(t, srv.URL, &now, st)
		ctx := context.Background()
		_, _ = n.Send(ctx, Message{Severity: Info, Title: "plain"})
		_, _ = n.Report(ctx, Problem{Key: "unit:a", Title: "a failing"})
		now = now.Add(25 * time.Hour)
		_, _ = n.Report(ctx, Problem{Key: "unit:a", Title: "a failing"})
		_, _ = n.Resolve(ctx, "unit:a")

		all, err := n.Log(ctx, 0, 10)
		if err != nil || len(all) != 4 {
			t.Fatalf("log = %d entries, err %v", len(all), err)
		}
		kinds := []string{all[0].Kind, all[1].Kind, all[2].Kind, all[3].Kind}
		if strings.Join(kinds, ",") != "resolved,reminded,opened,sent" {
			t.Fatalf("kinds (newest first) = %v", kinds)
		}
		if all[3].Key != "" || all[2].Key != "unit:a" || len(all[2].Deliveries) != 1 || all[2].Deliveries[0].Channel != "test" {
			t.Fatalf("entries = %+v", all)
		}
		page, _ := n.Log(ctx, all[1].ID, 10)
		if len(page) != 2 || page[0].Kind != "opened" {
			t.Fatalf("page before %d = %+v", all[1].ID, page)
		}
		if one, _ := n.Log(ctx, 0, 1); len(one) != 1 || one[0].Kind != "resolved" {
			t.Fatalf("limit not applied: %+v", one)
		}
	})
}

func TestDBLogAttachesDeliveriesPerEntry(t *testing.T) {
	t.Parallel()
	s, _ := storetest.Open(t)
	st, ctx := NewDBStore(s), context.Background()
	at := time.UnixMilli(1_760_000_000_000)
	dl := func(ch string, ok bool, errMsg string) Delivery {
		return Delivery{At: at, Channel: ch, OK: ok, Error: errMsg}
	}
	entry := func(title string, dls ...Delivery) Entry {
		return Entry{At: at, Kind: KindSent, Severity: Info, Title: title, Deliveries: dls}
	}
	if _, err := st.Commit(ctx, Change{Entries: []Entry{
		entry("old", dl("email", true, "")),
		entry("two", dl("ntfy", false, "503"), dl("email", true, "")),
		entry("none"),
		entry("one", dl("ntfy", true, "")),
	}}); err != nil {
		t.Fatal(err)
	}
	summary := func(es []Entry) string {
		var parts []string
		for _, e := range es {
			var chs []string
			for _, d := range e.Deliveries {
				chs = append(chs, fmt.Sprintf("%s:%t:%s@%d", d.Channel, d.OK, d.Error, d.At.UnixMilli()))
			}
			parts = append(parts, e.Title+"["+strings.Join(chs, ",")+"]")
		}
		return strings.Join(parts, " ")
	}

	page, err := st.Log(ctx, 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := "one[ntfy:true:@1760000000000] none[] two[ntfy:false:503@1760000000000,email:true:@1760000000000]"
	if got := summary(page); got != want {
		t.Fatalf("page 1 = %s, want %s", got, want)
	}
	if page[1].Deliveries == nil || page[0].ID <= page[1].ID || page[1].ID <= page[2].ID {
		t.Fatalf("want newest-first ids and non-nil empty deliveries: %+v", page)
	}

	older, err := st.Log(ctx, page[2].ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	if got := summary(older); got != "old[email:true:@1760000000000]" {
		t.Fatalf("page before %d = %s", page[2].ID, got)
	}

	empty, err := st.Log(ctx, older[0].ID, 3)
	if err != nil || len(empty) != 0 {
		t.Fatalf("page before oldest = %+v, err %v", empty, err)
	}
}

func TestNilStoreIsInMemory(t *testing.T) {
	t.Parallel()
	srv, got := newHook(t, 200)
	now := time.Now()
	n := testNotifier(t, srv.URL, &now)
	p := Problem{Key: "k", Title: "t"}
	_, _ = n.Report(context.Background(), p)
	_, _ = n.Report(context.Background(), p)
	if len(*got) != 1 {
		t.Fatalf("in-memory dedup pushed %d times", len(*got))
	}
}

func TestApplyInvalid(t *testing.T) {
	t.Parallel()
	now := time.Now()
	n := testNotifier(t, "", &now)
	for _, r := range []NotifyRequest{{Action: "report"}, {Action: "resolve"}, {Action: "send"}, {Action: "bogus"}} {
		if _, err := n.Apply(context.Background(), r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: err = %v, want ErrInvalid", r, err)
		}
	}
}

func TestSendPreservesKeyInLog(t *testing.T) {
	t.Parallel()
	srv, _ := newHook(t, 200)
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	n := testNotifier(t, srv.URL, &now)
	ctx := context.Background()
	if _, err := n.Send(ctx, Message{Severity: Alert, Key: "stack:media", Event: "stack.start", Path: "/stacks/media", Title: "Stack media did not start"}); err != nil {
		t.Fatal(err)
	}
	entries, err := n.Log(ctx, 0, 10)
	if err != nil || len(entries) != 1 || entries[0].Key != "stack:media" || entries[0].Event != "stack.start" || entries[0].Path != "/stacks/media" {
		t.Fatalf("entries = %+v, err %v", entries, err)
	}
}

func TestReadUpToAndUnreadCounting(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, st Store) {
		srv, _ := newHook(t, 200)
		now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
		n := testNotifierStore(t, srv.URL, &now, st)
		ctx := context.Background()

		snap, err := n.Snapshot(ctx)
		if err != nil || snap.Unread != 0 || snap.ReadUpTo != 0 || snap.LatestID != 0 {
			t.Fatalf("initial snap = %+v, err=%v", snap, err)
		}
		if _, err := n.Send(ctx, Message{Severity: Info, Event: "core.update", Title: "Updated"}); err != nil {
			t.Fatal(err)
		}
		// Open problem counts in Open, not Unread (no double count).
		if _, err := n.Report(ctx, Problem{Key: "unit:a", Title: "a failing"}); err != nil {
			t.Fatal(err)
		}
		snap, err = n.Snapshot(ctx)
		if err != nil || snap.Unread != 1 || len(snap.Open) != 1 || snap.LatestID != 2 {
			t.Fatalf("after send+report = %+v, err=%v", snap, err)
		}
		// Mark read through entry 1 leaves unread = 0; open problem still open.
		res, err := n.MarkRead(ctx, 1)
		if err != nil || res.ReadUpTo != 1 || res.Unread != 0 {
			t.Fatalf("mark read(1) = %+v, err=%v", res, err)
		}
		// Marking read up_to=0 advances to latest_id (2); smaller up_to never rewinds.
		res, err = n.MarkRead(ctx, 0)
		if err != nil || res.ReadUpTo != 2 || res.Unread != 0 {
			t.Fatalf("mark read(0) = %+v, err=%v", res, err)
		}
		res, err = n.MarkRead(ctx, 1)
		if err != nil || res.ReadUpTo != 2 {
			t.Fatalf("monotonic = %+v, err=%v", res, err)
		}
		// Resolving the problem logs a resolved note that is unread until acknowledged.
		if _, err := n.Resolve(ctx, "unit:a"); err != nil {
			t.Fatal(err)
		}
		snap, err = n.Snapshot(ctx)
		if err != nil || snap.Unread != 1 || len(snap.Open) != 0 {
			t.Fatalf("after resolve = %+v, err=%v", snap, err)
		}
		res, err = n.MarkRead(ctx, 999)
		if err != nil || res.ReadUpTo != 3 || res.Unread != 0 {
			t.Fatalf("clamped mark read = %+v, err=%v", res, err)
		}
	})
}

func TestChannelFiltersAndLocalRecording(t *testing.T) {
	t.Parallel()
	eachStore(t, func(t *testing.T, st Store) {
		allHook, gotAll := newHook(t, 200)
		alertsOnlyHook, gotAlertsOnly := newHook(t, 200)
		noStacksHook, gotNoStacks := newHook(t, 200)
		targets := fixed{
			{Name: "all", Sender: Webhook{URL: allHook.URL, Token: testToken}, Filter: ChannelFilter{MinSeverity: MinSeverityAll}},
			{Name: "alerts", Sender: Webhook{URL: alertsOnlyHook.URL, Token: testToken}, Filter: ChannelFilter{MinSeverity: MinSeverityAlert}},
			{Name: "nostacks", Sender: Webhook{URL: noStacksHook.URL, Token: testToken}, Filter: ChannelFilter{MinSeverity: MinSeverityAll, Muted: []EventCategory{CategoryStacks}}},
		}
		now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
		n := New(Config{Targets: targets}, st, func() time.Time { return now })
		ctx := context.Background()

		// Info stack update: hits "all", filtered on "alerts" and "nostacks".
		via, err := n.Send(ctx, Message{Severity: Info, Event: "stack.update", Title: "Stack immich updated", Path: "/stacks/immich"})
		if err != nil || via != "all" {
			t.Fatalf("via=%q err=%v", via, err)
		}
		// Alert in muted category (stack.start) via one-shot Send: filtered on "nostacks", hits "all" and "alerts".
		via, err = n.Send(ctx, Message{Severity: Alert, Event: "stack.start", Key: "stack:immich", Title: "Stack immich did not start"})
		if err != nil || via != "all, alerts" {
			t.Fatalf("stack alert via=%q err=%v", via, err)
		}
		// Open problem in muted category: ALWAYS hits every channel including "nostacks".
		if _, err := n.Report(ctx, Problem{Key: "stack:media", Event: "stack.start", Title: "Stack media failing"}); err != nil {
			t.Fatal(err)
		}
		if len(*gotAll) != 3 || len(*gotAlertsOnly) != 2 || len(*gotNoStacks) != 1 {
			t.Fatalf("counts all=%d alerts=%d nostacks=%d", len(*gotAll), len(*gotAlertsOnly), len(*gotNoStacks))
		}
		// Filtered deliveries are stored in Log but never fail a channel in Snapshot.
		snap, err := n.Snapshot(ctx)
		if err != nil || len(snap.FailingChannels) != 0 {
			t.Fatalf("snapshot failing = %+v, err=%v", snap.FailingChannels, err)
		}
		log, err := n.Log(ctx, 0, 10)
		if err != nil || len(log) != 3 {
			t.Fatalf("log = %+v", log)
		}
		if d := log[2].Deliveries; len(d) != 3 || !d[0].OK || d[0].Filtered || !d[1].Filtered || !d[2].Filtered {
			t.Fatalf("filtered deliveries = %+v", d)
		}
	})

	// When every enabled channel filters a message out, Send still commits it cleanly and returns nil.
	srv, got := newHook(t, 200)
	now := time.Now()
	n := New(Config{Targets: fixed{{Name: "alerts", Sender: Webhook{URL: srv.URL, Token: testToken}, Filter: ChannelFilter{MinSeverity: MinSeverityAlert}}}}, nil, func() time.Time { return now })
	via, err := n.Send(context.Background(), Message{Severity: Info, Event: "core.update", Title: "Updated"})
	if err != nil || via != "" || len(*got) != 0 {
		t.Fatalf("all filtered: via=%q err=%v pushes=%d", via, err, len(*got))
	}
	entries, _ := n.Log(context.Background(), 0, 10)
	if len(entries) != 1 || len(entries[0].Deliveries) != 1 || !entries[0].Deliveries[0].Filtered {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestRecordsTrayAndProblemsWithoutChannels(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	n := testNotifier(t, "", &now)
	ctx := context.Background()

	n.Emit(ctx, Message{Severity: Info, Event: "host.power", Title: "Host rebooting", Path: "/settings/system"})
	res, err := n.Reconcile(ctx, "audit:", []Problem{{Key: "audit:disk", Title: "Disk full", Path: "/storage"}})
	if err != nil || len(res.Opened) != 1 {
		t.Fatalf("reconcile without channels: %+v, err=%v", res, err)
	}
	res, err = n.Reconcile(ctx, "audit:", nil)
	if err != nil || len(res.Resolved) != 1 {
		t.Fatalf("resolve without channels: %+v, err=%v", res, err)
	}
	snap, err := n.Snapshot(ctx)
	if err != nil || snap.Unread != 3 {
		t.Fatalf("snap without channels = %+v, err=%v", snap, err)
	}
}

func TestRepeatReportsBatchCountsAndKeepAlertsAndRecoveriesImmediate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	now := time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)
	n := New(Config{ReminderAfter: 24 * time.Hour}, NewDBStore(st), func() time.Time { return now })

	prob := Problem{
		Key:    "stack:immich",
		Title:  "Stack immich is unhealthy",
		Detail: "connection refused",
		Path:   "/stacks/immich",
		Event:  "stack.unhealthy",
		Code:   CodeStackUnhealthy,
		Fields: Fields{"stack": "immich", "label": "Immich", "error": "connection refused"},
	}

	// 1. New alert commits immediately.
	beforeOpen := st.WriteCommits()
	res, err := n.Report(ctx, prob)
	if err != nil || len(res.Opened) != 1 {
		t.Fatalf("initial report: res=%+v err=%v", res, err)
	}
	if got := st.WriteCommits() - beforeOpen; got != 1 {
		t.Fatalf("new alert performed %d commits, want 1", got)
	}

	// 2. 20 identical repeats (1 per minute) batch repeat counts instead of 20 commits.
	beforeRepeats := st.WriteCommits()
	for range 20 {
		now = now.Add(time.Minute)
		if _, err := n.Report(ctx, prob); err != nil {
			t.Fatalf("repeat report: %v", err)
		}
	}
	repeatCommits := st.WriteCommits() - beforeRepeats
	if repeatCommits > 1 {
		t.Fatalf("20 identical repeats performed %d commits, want <= 1", repeatCommits)
	}
	t.Logf("20 identical repeats (1/min): %d write commits", repeatCommits)

	snap, err := n.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if got := snap.Open["stack:immich"].Count; got != 21 {
		t.Fatalf("snapshot open count = %d, want 21", got)
	}
	open, err := n.OpenProblems(ctx)
	if err != nil || len(open) != 1 || open[0].Count != 21 {
		t.Fatalf("open problems = %+v (err=%v), want count=21", open, err)
	}

	// 3. A changed error field commits immediately and flushes the accumulated count.
	beforeChange := st.WriteCommits()
	changedProb := prob
	changedProb.Detail = "502 bad gateway"
	changedProb.Fields = Fields{"stack": "immich", "label": "Immich", "error": "502 bad gateway"}
	now = now.Add(time.Minute)
	if _, err := n.Report(ctx, changedProb); err != nil {
		t.Fatalf("changed report: %v", err)
	}
	if got := st.WriteCommits() - beforeChange; got != 1 {
		t.Fatalf("changed problem report performed %d commits, want 1", got)
	}
	dbRows, err := NewDBStore(st).Problems(ctx)
	if err != nil || len(dbRows) != 1 || dbRows[0].Count != 22 || dbRows[0].Fields["error"] != "502 bad gateway" {
		t.Fatalf("persisted problem after change = %+v (err=%v)", dbRows, err)
	}

	// 4. Recovery commits immediately.
	beforeResolve := st.WriteCommits()
	now = now.Add(time.Minute)
	res, err = n.Resolve(ctx, prob.Key)
	if err != nil || len(res.Resolved) != 1 {
		t.Fatalf("resolve: res=%+v err=%v", res, err)
	}
	if got := st.WriteCommits() - beforeResolve; got != 1 {
		t.Fatalf("recovery performed %d commits, want 1", got)
	}
}
