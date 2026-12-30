package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner/cmdrunnertest"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/jobs"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store/storetest"
)

type stubStackSource struct {
	mu    sync.Mutex
	byURL map[string]stacks.Fetched
}

func (s *stubStackSource) Fetch(_ context.Context, src string) (stacks.Fetched, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.byURL[src]
	if !ok {
		return stacks.Fetched{}, fmt.Errorf("unknown source %s", src)
	}
	return f, nil
}

func (s *stubStackSource) set(src, rev, manifest string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byURL == nil {
		s.byURL = make(map[string]stacks.Fetched)
	}
	s.byURL[src] = stacks.Fetched{Rev: rev, URL: src + "/" + rev, Manifest: []byte(manifest)}
}

func stackManifestJSON(name string, scopes ...string) string {
	grants := `{}`
	if len(scopes) > 0 {
		b, _ := json.Marshal(scopes)
		grants = fmt.Sprintf(`{"api":%s}`, string(b))
	}
	return fmt.Sprintf(`{
  "version": "1.0",
  "name": %q,
  "nixpkgs": "nixos-unstable",
  "services": [{"unit": "app.service"}],
  "grants": %s
}`, name, grants)
}

func readStackToken(t *testing.T, stateDir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(stateDir, name, "homelab-api", "env"))
	if err != nil {
		t.Fatalf("read token for %s: %v", name, err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if tok, ok := strings.CutPrefix(line, "HOMELAB_API_TOKEN="); ok {
			return strings.TrimSpace(tok)
		}
	}
	t.Fatalf("no HOMELAB_API_TOKEN in %s", string(b))
	return ""
}

func TestJobsStackAuthorizationAndResponseRedactionThroughRealListener(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storetest.Open(t)
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")

	src := &stubStackSource{}
	jobsSvc := jobs.New(st, nil)
	stacksSvc := stacks.New(st, jobsSvc, src, stacks.Host{
		Runner:       cmdrunnertest.NewFake(),
		Domain:       "example.com",
		StateDir:     stateDir,
		ProfilesDir:  filepath.Join(dir, "profiles"),
		RoutesDir:    filepath.Join(dir, "routes"),
		VarsDir:      filepath.Join(dir, "vars"),
		AgeKeyFile:   filepath.Join(dir, "host.age"),
		BuildsDir:    filepath.Join(dir, "builds"),
		UnitsDir:     filepath.Join(dir, "units"),
		CollectDelay: time.Millisecond,
	}, nil, nil)

	installStack := func(name, url, rev string, scopes ...string) (string, string) {
		t.Helper()
		src.set(url, rev, stackManifestJSON(name, scopes...))
		added, err := stacksSvc.Add(ctx, url, "")
		if err != nil {
			t.Fatalf("add %s: %v", name, err)
		}
		if _, err := stacksSvc.Approve(ctx, added.Name, rev); err != nil {
			t.Fatalf("approve %s: %v", name, err)
		}
		row, err := st.Queries().GetStack(ctx, name)
		if err != nil {
			t.Fatalf("get stack %s: %v", name, err)
		}
		// Subnet is 10.99.<n>.0/24; container address is 10.99.<n>.2.
		addr := strings.TrimSuffix(row.Subnet, ".0/24") + ".2"
		return readStackToken(t, stateDir, name), addr
	}

	ctlToken, ctlAddr := installStack("ctl", "github:test/ctl", "rev11111", stacks.APIRead, stacks.APIControl)
	otherToken, otherAddr := installStack("other", "github:test/other", "rev22222", stacks.APIRead, stacks.APIControl)
	revokableURL := "github:test/revokable"
	revToken, revAddr := installStack("revokable", revokableURL, "rev33333", stacks.APIRead, stacks.APIControl)

	jobsSvc.SetStackScopeChecker(stacksSvc.HasAPIScope)

	var revokableRuns atomic.Int32
	blockerStarted := make(chan struct{})
	releaseBlocker := make(chan struct{})

	jobsSvc.RegisterAction("stack.start", jobs.ActionHandler{
		Feature:       "stacks",
		RequiredScope: httpx.ScopeControl,
		Retryable:     true,
		Locks: func(_ context.Context, req jobs.EnqueueRequest) ([]jobs.Lock, error) {
			return []jobs.Lock{{Key: "stack:" + req.Target.ID, WaitCode: "stack_busy"}}, nil
		},
		Authorize: func(actx context.Context, req jobs.AuthRequest) error {
			if caller, ok := httpx.CallerStack(actx); ok && caller != req.Target.ID {
				return httpx.Forbidden("forbidden", "stack %q cannot access %s", caller, req.Action)
			}
			return nil
		},
		Run: func(_ context.Context, rc *jobs.RunContext) jobs.RunResult {
			if rc.Job.Target.ID == "revokable" && rc.Payload["slot"] == "blocker" {
				close(blockerStarted)
				<-releaseBlocker
				return jobs.RunResult{State: jobs.StateCompleted}
			}
			if rc.Job.Target.ID == "revokable" {
				revokableRuns.Add(1)
			}
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	// Action whose live scope was tightened to Operator (no Authorize hook!).
	jobsSvc.RegisterAction("stack.tightened", jobs.ActionHandler{
		Feature:       "stacks",
		RequiredScope: httpx.ScopeOperator,
		Retryable:     true,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	// Operator-only secret action.
	jobsSvc.RegisterAction("restore.secret_action", jobs.ActionHandler{
		Feature:       "restore",
		RequiredScope: httpx.ScopeOperator,
		Retryable:     true,
		Run: func(_ context.Context, _ *jobs.RunContext) jobs.RunResult {
			return jobs.RunResult{State: jobs.StateCompleted}
		},
	})

	// Build real Operator and Stack HTTP handlers wired through stacks.APIAuth.
	opMux, stackMux := http.NewServeMux(), http.NewServeMux()
	apis := httpx.APIs{
		Operator: httpx.NewAPI(opMux, "homelab-daemon", "1"),
		Stack:    httpx.NewAPI(stackMux, "homelab-daemon for stacks", "1"),
	}
	apis.Stack.UseMiddleware(stacks.APIAuth(apis.Stack, stacksSvc))
	jobs.NewHTTP(jobsSvc).Register(apis)

	callStack := func(method, path, token, addr string) (int, string) {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = addr + ":44000"
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		stackMux.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}

	// 1. Live grant revocation before dispatch prevents queued stack job from running.
	qCtx, qCancel := context.WithCancel(ctx)
	qDone := make(chan error, 1)
	go func() { qDone <- jobsSvc.Run(qCtx) }()
	defer func() {
		qCancel()
		<-qDone
	}()

	if _, err := jobsSvc.Enqueue(ctx, jobs.EnqueueRequest{
		Action:  "stack.start",
		Target:  jobs.JobTarget{Kind: "stack", ID: "revokable"},
		Payload: map[string]any{"slot": "blocker"},
	}); err != nil {
		t.Fatal(err)
	}
	<-blockerStarted

	// Queue a job as stack "revokable" while it still has live control scope.
	revStackCtx := httpx.WithCallerStack(ctx, "revokable")
	jRevQueued, err := jobsSvc.Enqueue(revStackCtx, jobs.EnqueueRequest{
		Action: "stack.start",
		Target: jobs.JobTarget{Kind: "stack", ID: "revokable"},
	})
	if err != nil {
		t.Fatalf("enqueue while grant active: %v", err)
	}

	// Revoke revokable's API grant before jRevQueued dispatches (dropping grants auto-approves).
	src.set(revokableURL, "rev33334", stackManifestJSON("revokable"))
	if _, err := stacksSvc.Fetch(ctx, "revokable"); err != nil {
		t.Fatalf("revoke grant via fetch: %v", err)
	}
	if ok, err := stacksSvc.HasAPIScope(ctx, "revokable", stacks.APIControl); err != nil || ok {
		t.Fatalf("HasAPIScope after revocation = %v, %v; want false, nil", ok, err)
	}

	// Release blocker: jRevQueued must fail authorization at dispatch without calling Run.
	close(releaseBlocker)
	deadline := time.Now().Add(5 * time.Second)
	var revFinal jobs.Job
	for time.Now().Before(deadline) {
		revFinal, err = jobsSvc.Get(ctx, jRevQueued.ID)
		if err == nil && revFinal.State.IsTerminal() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if revFinal.State != jobs.StateFailed || revFinal.Error == nil || revFinal.Error.Code != "forbidden" {
		t.Fatalf("revoked stack job = %+v, want failed/forbidden", revFinal)
	}
	if revokableRuns.Load() != 0 {
		t.Fatalf("revoked stack job ran %d times, want 0", revokableRuns.Load())
	}

	// Revoked token is also rejected by the real stack listener on retry.
	code, _ := callStack(http.MethodPost, fmt.Sprintf("/api/jobs/%d/retry", jRevQueued.ID), revToken, revAddr)
	if code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("revoked stack HTTP retry = %d, want 401/403", code)
	}

	// 2. Scope tightened from control to operator: stored required_scope="control"
	//    must NOT let ctl retry or cancel, and 403 must NOT leak the action name.
	jTightened, err := jobsSvc.Create(ctx, jobs.CreateRequest{
		Feature:       "stacks",
		Action:        "stack.tightened",
		Target:        jobs.JobTarget{Kind: "stack", ID: "ctl"},
		Initiator:     jobs.JobInitiator{Kind: jobs.InitiatorStack, Name: "ctl"},
		RequiredScope: httpx.ScopeControl, // stale stored scope
		State:         jobs.StateFailed,
		Retryable:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, body := callStack(http.MethodPost, fmt.Sprintf("/api/jobs/%d/retry", jTightened.ID), ctlToken, ctlAddr)
	if code != http.StatusForbidden {
		t.Fatalf("tightened action retry = %d (%s), want 403", code, body)
	}
	if strings.Contains(body, "stack.tightened") {
		t.Fatalf("403 response leaked action name: %s", body)
	}

	// 3. Retry on an ACTIVE operator job returns 403 (NOT 409) and hides action name.
	jActiveOp, err := jobsSvc.Create(ctx, jobs.CreateRequest{
		Feature:       "restore",
		Action:        "restore.secret_action",
		Target:        jobs.JobTarget{Kind: "stacks", ID: "immich"},
		Initiator:     jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		RequiredScope: httpx.ScopeOperator,
		State:         jobs.StateRunning,
		Retryable:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	code, body = callStack(http.MethodPost, fmt.Sprintf("/api/jobs/%d/retry", jActiveOp.ID), ctlToken, ctlAddr)
	if code != http.StatusForbidden {
		t.Fatalf("unauthorized retry of active job = %d (%s), want 403 before 409", code, body)
	}
	if strings.Contains(body, "restore.secret_action") {
		t.Fatalf("403 response leaked action name: %s", body)
	}

	// 4. Another stack ("other") cannot cancel or retry ctl's job (403, no action leak).
	jCtlFailed, err := jobsSvc.Create(ctx, jobs.CreateRequest{
		Feature:       "stacks",
		Action:        "stack.start",
		Target:        jobs.JobTarget{Kind: "stack", ID: "ctl", Label: "Private Operator Label"},
		Initiator:     jobs.JobInitiator{Kind: jobs.InitiatorStack, Name: "ctl"},
		RequiredScope: httpx.ScopeControl,
		State:         jobs.StateFailed,
		Step:          "internal_step",
		Steps:         []string{"prepare", "internal_step"},
		Error:         &jobs.JobError{Code: "start_failed", Message: "private host error detail"},
		Links: jobs.JobLinks{
			FeatureRecordKind: "stack_update",
			FeatureRecordID:   "rec-999",
			FeaturePath:       "/stacks/ctl",
			LogUnit:           "homelab-stack-ctl.service",
			LogPath:           "/settings/logs?unit=homelab-stack-ctl.service",
		},
		ProblemKey: "stack:ctl:start",
		Retryable:  true,
		Items: []jobs.ItemSpec{
			{Key: "secret-item", Label: "Secret Item", State: jobs.ItemFailed, Error: &jobs.JobError{Code: "io", Message: "item error"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	code, body = callStack(http.MethodPost, fmt.Sprintf("/api/jobs/%d/retry", jCtlFailed.ID), otherToken, otherAddr)
	if code != http.StatusForbidden {
		t.Fatalf("other stack retry = %d (%s), want 403", code, body)
	}
	if strings.Contains(body, "stack.start") {
		t.Fatalf("other stack 403 leaked action name: %s", body)
	}

	// 5. Authorized stack ("ctl") retry & cancel responses strip private operator fields.
	// Hold a lock so the retried job stays queued long enough to cancel too.
	code, body = callStack(http.MethodPost, fmt.Sprintf("/api/jobs/%d/retry", jCtlFailed.ID), ctlToken, ctlAddr)
	if code != http.StatusCreated {
		t.Fatalf("ctl retry = %d (%s), want 201", code, body)
	}
	for _, secret := range []string{
		"Private Operator Label", "rec-999", "/stacks/ctl", "homelab-stack-ctl.service",
		"/settings/logs", "stack:ctl:start", "secret-item", "Secret Item", "item error", "internal_step",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("stack retry response disclosed private field %q: %s", secret, body)
		}
	}

	// Seed a running blocker holding "ctl:hold" so jCtlQueued stays queued
	// until ctl cancels it.
	if _, err := jobsSvc.Create(ctx, jobs.CreateRequest{
		Feature:       "stacks",
		Action:        "stack.tightened",
		Target:        jobs.JobTarget{Kind: "stack", ID: "ctl"},
		Initiator:     jobs.JobInitiator{Kind: jobs.InitiatorOperator},
		RequiredScope: httpx.ScopeOperator,
		State:         jobs.StateRunning,
		Locks:         []jobs.Lock{{Key: "ctl:hold"}},
	}); err != nil {
		t.Fatal(err)
	}
	blockID := jActiveOp.ID
	jCtlQueued, err := jobsSvc.Create(ctx, jobs.CreateRequest{
		Feature:       "stacks",
		Action:        "stack.start",
		Target:        jobs.JobTarget{Kind: "stack", ID: "ctl", Label: "Secret Queued Label"},
		Initiator:     jobs.JobInitiator{Kind: jobs.InitiatorStack, Name: "ctl"},
		RequiredScope: httpx.ScopeControl,
		State:         jobs.StateQueued,
		Wait:          &jobs.JobWait{Code: "stack_busy", Detail: "Waiting for private blocker", BlockingJobID: &blockID},
		Links: jobs.JobLinks{
			FeaturePath: "/stacks/ctl",
			LogUnit:     "homelab-stack-ctl.service",
			LogPath:     "/settings/logs?unit=homelab-stack-ctl.service",
		},
		ProblemKey: "stack:ctl:queued",
		Locks:      []jobs.Lock{{Key: "ctl:hold"}},
		Items:      []jobs.ItemSpec{{Key: "item-1", Label: "Private Item"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	code, body = callStack(http.MethodPost, fmt.Sprintf("/api/jobs/%d/cancel", jCtlQueued.ID), ctlToken, ctlAddr)
	if code != http.StatusOK {
		t.Fatalf("ctl cancel = %d (%s), want 200", code, body)
	}
	for _, secret := range []string{
		"Secret Queued Label", "Waiting for private blocker", "/stacks/ctl",
		"homelab-stack-ctl.service", "/settings/logs", "stack:ctl:queued", "Private Item", "Canceled before start.",
	} {
		if strings.Contains(body, secret) {
			t.Fatalf("stack cancel response disclosed private field %q: %s", secret, body)
		}
	}

	// Operator API still sees the full Job record with all links and items intact.
	opReq := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/jobs/%d", jCtlFailed.ID), nil)
	opRec := httptest.NewRecorder()
	opMux.ServeHTTP(opRec, opReq)
	if opRec.Code != http.StatusOK {
		t.Fatalf("operator GET /api/jobs/%d = %d", jCtlFailed.ID, opRec.Code)
	}
	opBody := opRec.Body.String()
	for _, want := range []string{"Private Operator Label", "rec-999", "homelab-stack-ctl.service", "secret-item", "stack:ctl:start"} {
		if !strings.Contains(opBody, want) {
			t.Fatalf("operator response missing expected field %q: %s", want, opBody)
		}
	}
}
