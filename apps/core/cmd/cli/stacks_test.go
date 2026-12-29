package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab-ngx.com/core/internal/stacks"
)

// stackJSON is a stack as the daemon reports it, with the given operation.
func stackJSON(operation string) string {
	rev := `{"rev":"aaaaaaa1","url":"github:o/r/aaaaaaa1","at":"2026-11-15T21:00:00Z","grants":[],"manifest":{"version":"1.0","name":"immich","health":{"units":[]}}}`
	return fmt.Sprintf(`{"name":"immich","source":"github:o/r","created_at":"2026-11-15T21:00:00Z","fetched":%s,"approved":%s,"new_grants":[],
		"running":true,"want_running":true,"generation":1,"generations":[],"address":"10.99.0.2","operation":%s,
		"variables_ready":false,"restart_needed":false,
		"folders":[{"path":"/pool/music","mount":"/music","read_only":true,"updated_at":"2026-11-16T12:00:00Z"}],"variables":[
		{"name":"DB_PASSWORD","description":"Database password","declared":true,"kind":"secret","required":true,"source":"stored","secret":true,"set":true,"in_env":true,"updated_at":"2026-11-16T12:00:00Z"},
		{"name":"API_KEY","description":"","declared":true,"kind":"secret","required":true,"source":"unset","secret":true,"set":false,"in_env":false},
		{"name":"MEDIA_DIR","description":"Library","declared":true,"kind":"path","required":true,"default":"/pool/media","mount":"/media","read_only":false,"source":"stored","secret":false,"set":true,"value":"/pool/films","in_env":false,"updated_at":"2026-11-16T12:00:00Z"},
		{"name":"TZ","description":"","declared":true,"kind":"env","required":false,"default":"UTC","source":"default","secret":false,"set":false,"in_env":true},
		{"name":"GREETING","description":"","declared":false,"kind":"env","required":false,"source":"stored","secret":false,"set":true,"value":"two\nlines","in_env":false,"updated_at":"2026-11-16T12:00:00Z"}]}`, rev, rev, operation)
}

// serveStackOp answers the update with a running operation, then two reads:
// still running, then finished with errText.
func serveStackOp(t *testing.T, errText string) *atomic.Int32 {
	t.Helper()
	stackOpPoll = time.Millisecond
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/stacks/immich/update", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, stackJSON(`{"kind":"update","phase":"building aaaaaaa1","started_at":"2026-11-15T22:00:00Z"}`))
	})
	mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if reads.Add(1) == 1 {
			fmt.Fprint(w, stackJSON(`{"kind":"update","phase":"waiting for generation 2 to be healthy","started_at":"2026-11-15T22:00:00Z"}`))
			return
		}
		fmt.Fprint(w, stackJSON(fmt.Sprintf(`{"kind":"update","phase":"running generation 2 (aaaaaaa1)","started_at":"2026-11-15T22:00:00Z","finished_at":"2026-11-15T22:01:00Z","error":%q}`, errText)))
	})
	serve(t, mux)
	return &reads
}

func TestStackUpdateFollowsTheOperationToItsEnd(t *testing.T) {
	reads := serveStackOp(t, "")
	if err := runApp(t, "stacks", "update", "immich"); err != nil {
		t.Fatal(err)
	}
	if reads.Load() != 2 {
		t.Errorf("the stack was read %d times, want 2", reads.Load())
	}
}

func TestStackUpdateFailsWhenTheOperationDid(t *testing.T) {
	serveStackOp(t, "generation 2 was not healthy; rolled back to generation 1")
	err := runApp(t, "stacks", "update", "immich")
	if err == nil || !strings.Contains(err.Error(), "rolled back to generation 1") {
		t.Errorf("err = %v", err)
	}
}

// captureStdout returns what fn printed to stdout.
func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	ferr := fn()
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b), ferr
}

func TestStackShowPrintsTheGrantedAPIScopes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/ha", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		apiGrants := `[{"key":"api:read","kind":"api","subject":"read","fields":[]},{"key":"api:control","kind":"api","subject":"control","fields":[]}]`
		s := strings.ReplaceAll(stackJSON("null"), `"grants":[]`, `"grants":`+apiGrants)
		fmt.Fprint(w, strings.ReplaceAll(s, `"name":"immich"`, `"name":"ha"`))
	})
	serve(t, mux)
	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "ha") })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "API:      read, control (on 10.99.0.1 port 7781)\n") {
		t.Errorf("output:\n%s", out)
	}
}

func TestStackShowSaysWhenARestartIsNeeded(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, strings.Replace(stackJSON("null"), `"restart_needed":false`, `"restart_needed":true`, 1))
	})
	serve(t, mux)
	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "immich") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Restart needed: the container runs with other paths than its values give now. Apply them with: homelab stacks restart immich\n",
		"Fill in the missing values with: homelab stacks var set immich <NAME> --value-stdin\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestStackRollbackSendsTheGenerationOnlyWhenGiven(t *testing.T) {
	stackOpPoll = time.Millisecond
	var bodies []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/stacks/immich/rollback", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, stackJSON(`{"kind":"rollback","phase":"done","started_at":"2026-11-15T22:00:00Z","finished_at":"2026-11-15T22:01:00Z"}`))
	})
	serve(t, mux)
	for _, args := range [][]string{{"stacks", "rollback", "immich"}, {"stacks", "rollback", "--generation", "3", "immich"}} {
		if _, err := captureStdout(t, func() error { return runApp(t, args...) }); err != nil {
			t.Fatal(err)
		}
	}
	if len(bodies) != 2 || bodies[0] != "" || bodies[1] != `{"generation":3}` {
		t.Errorf("bodies = %q", bodies)
	}
}

func TestStackSourceSendsOnlyTheSource(t *testing.T) {
	var body string
	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/stacks/immich", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, stackJSON("null"))
	})
	serve(t, mux)
	if _, err := captureStdout(t, func() error {
		return runApp(t, "stacks", "source", "immich", "github:example/stack-immich")
	}); err != nil {
		t.Fatal(err)
	}
	if body != `{"source":"github:example/stack-immich"}` {
		t.Errorf("body = %s", body)
	}
	if err := runApp(t, "stacks", "source", "immich"); err == nil {
		t.Error("a missing source was accepted")
	}
}

// TestStackVarSetReadsTheValueFromStdinOnly follows the --value-stdin
// convention: at most one trailing LF or CRLF is dropped, every other byte is
// kept, and no TTY is needed (stdin is a pipe here). qui would take a trailing
// newline as part of its session secret.
func TestStackVarSetReadsTheValueFromStdinOnly(t *testing.T) {
	before := []string{"stacks", "var", "set", "--secret", "--value-stdin", "immich", "API_KEY"}
	// The documented form: urfave/cli stops at the first argument, so the
	// command takes its flags from after the arguments itself.
	after := []string{"stacks", "var", "set", "immich", "API_KEY", "--secret", "--value-stdin"}
	for _, tc := range []struct {
		name, in, want string
		argv           []string
	}{
		{"flags after the arguments", "s3cret\n", "s3cret", after},
		{"one LF dropped", "s3cret value\n", "s3cret value", nil},
		{"one CRLF dropped", "s3cret\r\n", "s3cret", nil},
		{"no newline kept as is", "s3cret", "s3cret", nil},
		{"only one of two LFs dropped", "s3cret\n\n", "s3cret\n", nil},
		{"inner newline and spaces kept", " a\nb \t", " a\nb \t", nil},
		{"lone CR kept", "s3cret\r", "s3cret\r", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var method, path string
			var got stacks.StackVariableSet
			mux := http.NewServeMux()
			mux.HandleFunc("PUT /api/stacks/immich/variables/API_KEY", func(w http.ResponseWriter, r *http.Request) {
				method, path = r.Method, r.URL.Path
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, stackJSON("null"))
			})
			serve(t, mux)
			stdin, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			old := os.Stdin
			os.Stdin = stdin
			defer func() { os.Stdin = old }()
			_, _ = w.WriteString(tc.in)
			w.Close()
			if _, err := captureStdout(t, func() error {
				argv := tc.argv
				if argv == nil {
					argv = before
				}
				return runApp(t, argv...)
			}); err != nil {
				t.Fatal(err)
			}
			if method != http.MethodPut || path != "/api/stacks/immich/variables/API_KEY" || got.Secret == nil || !*got.Secret || got.Value != tc.want {
				t.Errorf("%s %s secret=%v value=%q, want %q", method, path, got.Secret, got.Value, tc.want)
			}
		})
	}
}

func TestStackVarListNeverShowsASecret(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, stackJSON("null"))
	})
	serve(t, mux)
	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "var", "list", "immich") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"NAME         KIND    REQUIRED  VALUE          NOTES\n",
		"DB_PASSWORD  secret  yes       (set)          Database password\n",
		"API_KEY      secret  yes       (not set)      \n",
		"MEDIA_DIR    path    yes       /pool/films    at /media, read-write; Library\n",
		"TZ           env     no        UTC (default)  \n",
		`GREETING     env     -         "two\nlines"   not declared; file only` + "\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestStackFolderAddKeepsTheOthers(t *testing.T) {
	var got stacks.StackFoldersSet
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, stackJSON("null"))
	})
	mux.HandleFunc("PUT /api/stacks/immich/folders", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, stackJSON("null"))
	})
	serve(t, mux)
	if _, err := captureStdout(t, func() error {
		return runApp(t, "stacks", "folder", "add", "immich", "/pool/share", "/share", "--read-write")
	}); err != nil {
		t.Fatal(err)
	}
	want := []stacks.StackFolderIn{{Path: "/pool/music", Mount: "/music", ReadOnly: true}, {Path: "/pool/share", Mount: "/share"}}
	if fmt.Sprint(got.Folders) != fmt.Sprint(want) {
		t.Errorf("folders = %+v, want %+v", got.Folders, want)
	}
	if _, err := captureStdout(t, func() error { return runApp(t, "stacks", "folder", "rm", "immich", "/music") }); err != nil {
		t.Fatal(err)
	}
	if len(got.Folders) != 0 {
		t.Errorf("after rm: %+v", got.Folders)
	}
}

func TestStackFolderAddByName(t *testing.T) {
	var got stacks.StackFoldersSet
	hinted := strings.Replace(stackJSON("null"), `"health":{"units":[]}}`,
		`"health":{"units":[]},"added_folders":{"under":"/shares","label":"Shares","read_only":false}}`, -1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, hinted)
	})
	mux.HandleFunc("PUT /api/stacks/immich/folders", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, hinted)
	})
	serve(t, mux)
	if _, err := captureStdout(t, func() error {
		return runApp(t, "stacks", "folder", "add", "immich", "/pool/photos", "Photos", "--read-write")
	}); err != nil {
		t.Fatal(err)
	}
	if n := len(got.Folders); n != 2 || got.Folders[1].Mount != "/shares/Photos" {
		t.Errorf("folders = %+v", got.Folders)
	}
	if _, err := captureStdout(t, func() error {
		return runApp(t, "stacks", "folder", "add", "immich", "/pool/photos", "a/b")
	}); err == nil || !strings.Contains(err.Error(), "not a name for shares") {
		t.Errorf("a name with '/': %v", err)
	}
}

func TestStackFolderAddNameNeedsHint(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, stackJSON("null"))
	})
	serve(t, mux)
	_, err := captureStdout(t, func() error { return runApp(t, "stacks", "folder", "add", "immich", "/pool/photos", "Photos") })
	if err == nil || !strings.Contains(err.Error(), "is not a mount") {
		t.Errorf("err = %v", err)
	}
}

func TestStackVarSetReadOnlyKeepsTheFolder(t *testing.T) {
	var got stacks.StackVariableSet
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, stackJSON("null"))
	})
	mux.HandleFunc("PUT /api/stacks/immich/variables/MEDIA_DIR", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, stackJSON("null"))
	})
	serve(t, mux)
	if _, err := captureStdout(t, func() error {
		return runApp(t, "stacks", "var", "set", "immich", "MEDIA_DIR", "--read-only")
	}); err != nil {
		t.Fatal(err)
	}
	if got.Value != "/pool/films" || got.ReadOnly == nil || !*got.ReadOnly {
		t.Errorf("sent %+v", got)
	}
}

func TestStackStopForce(t *testing.T) {
	stackOpPoll = time.Millisecond
	for _, tc := range []struct {
		args      []string
		wantForce bool
	}{
		{[]string{"stacks", "stop", "immich"}, false},
		{[]string{"stacks", "stop", "immich", "--force"}, true},
		{[]string{"stacks", "stop", "--force", "immich"}, true},
	} {
		var body []byte
		var reads atomic.Int32
		mux := http.NewServeMux()
		mux.HandleFunc("POST /api/stacks/immich/stop", func(w http.ResponseWriter, r *http.Request) {
			var err error
			body, err = io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, stackJSON(`{"kind":"stop","phase":"stopping the container","started_at":"2026-11-15T22:00:00Z"}`))
		})
		mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if reads.Add(1) == 1 {
				fmt.Fprint(w, stackJSON(`{"kind":"stop","phase":"stopping the container","started_at":"2026-11-15T22:00:00Z"}`))
				return
			}
			fmt.Fprint(w, stackJSON(`{"kind":"stop","phase":"stopped","started_at":"2026-11-15T22:00:00Z","finished_at":"2026-11-15T22:00:05Z"}`))
		})
		serve(t, mux)
		out, err := captureStdout(t, func() error { return runApp(t, tc.args...) })
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if !strings.Contains(out, "stopped") {
			t.Errorf("%v: stdout = %q", tc.args, out)
		}
		var req stacks.StackStop
		if len(body) > 0 {
			if err := json.Unmarshal(body, &req); err != nil {
				t.Fatalf("%v: unmarshal body %q: %v", tc.args, body, err)
			}
		}
		if req.Force != tc.wantForce {
			t.Errorf("%v: force = %v, want %v (body=%q)", tc.args, req.Force, tc.wantForce, body)
		}
	}
}

func TestStackRestartCommand(t *testing.T) {
	stackOpPoll = time.Millisecond
	var posted bool
	var reads atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/stacks/immich/restart", func(w http.ResponseWriter, _ *http.Request) {
		posted = true
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, stackJSON(`{"kind":"restart","phase":"stopping the container","started_at":"2026-11-15T22:00:00Z"}`))
	})
	mux.HandleFunc("GET /api/stacks/immich", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if reads.Add(1) == 1 {
			fmt.Fprint(w, stackJSON(`{"kind":"restart","phase":"waiting for it to be healthy","started_at":"2026-11-15T22:00:00Z"}`))
			return
		}
		fmt.Fprint(w, stackJSON(`{"kind":"restart","phase":"running generation 1 (abcdef1)","started_at":"2026-11-15T22:00:00Z","finished_at":"2026-11-15T22:00:05Z"}`))
	})
	serve(t, mux)
	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "restart", "immich") })
	if err != nil {
		t.Fatal(err)
	}
	if !posted || !strings.Contains(out, "running generation 1") {
		t.Errorf("posted=%v stdout=%q", posted, out)
	}
}

func TestStackListAndShowWaitingReasons(t *testing.T) {
	revA := `{"rev":"aaaaaaa1","url":"github:o/r/aaaaaaa1","at":"2026-11-15T21:00:00Z","manifest":{"version":"8","name":"app","nixpkgs":"nixos-unstable","routes":[],"storage":[],"gpu":false,"egress":[],"health":{"units":[]}}}`
	revB := `{"rev":"bbbbbbb2","url":"github:o/r/bbbbbbb2","at":"2026-11-16T21:00:00Z","manifest":{"version":"8","name":"app","nixpkgs":"nixos-unstable","routes":[],"storage":[],"gpu":false,"egress":[],"health":{"units":[]}}}`
	makeStack := func(name string, gen int, approved, fetched string, state stacks.StackUpdateState, reasons []stacks.StackUpdateReason, grants int) stacks.Stack {
		var s stacks.Stack
		base := fmt.Sprintf(`{"name":%q,"source":"github:o/%s","created_at":"2026-11-15T21:00:00Z","fetched":%s,"running":true,"want_running":true,"generation":%d,"generations":[{"id":1,"rev":"aaaaaaa1","built_at":"2026-11-15T21:00:00Z","failed":false}],"new_grants":[],"variables_ready":true,"restart_needed":false,"idle_grants":[],"folders":[],"variables":[],"update_state":%q,"update_reasons":[]}`,
			name, name, fetched, gen, state)
		if err := json.Unmarshal([]byte(base), &s); err != nil {
			t.Fatal(err)
		}
		if approved != "" {
			var a stacks.StackRevision
			if err := json.Unmarshal([]byte(approved), &a); err != nil {
				t.Fatal(err)
			}
			s.Approved = &a
		}
		s.UpdateReasons = reasons
		for i := range grants {
			s.NewGrants = append(s.NewGrants, stacks.StackGrant{
				Key:     fmt.Sprintf("port:%d/tcp", 8000+i),
				Kind:    stacks.StackGrantKindPort,
				Subject: fmt.Sprintf("%d/tcp", 8000+i),
				Fields:  []stacks.StackGrantField{{Name: "from", Value: "lan"}, {Name: "stack_port", Value: fmt.Sprintf("%d", 8000+i)}},
			})
		}
		return s
	}

	items := []stacks.Stack{
		makeStack("up", 1, revA, revA, stacks.UpToDate, []stacks.StackUpdateReason{}, 0),
		makeStack("fresh", 0, "", revA, stacks.UpToDate, []stacks.StackUpdateReason{}, 0),
		makeStack("def", 1, revB, revB, stacks.CommitsAvailable, []stacks.StackUpdateReason{stacks.UpdateReasonDefinition}, 0),
		makeStack("pkg", 1, revA, revA, stacks.CommitsAvailable, []stacks.StackUpdateReason{stacks.UpdateReasonPackages}, 0),
		makeStack("both", 1, revB, revB, stacks.CommitsAvailable, []stacks.StackUpdateReason{stacks.UpdateReasonDefinition, stacks.UpdateReasonPackages}, 0),
		makeStack("own", 1, revA, revA, stacks.CommitsAvailable, []stacks.StackUpdateReason{stacks.UpdateReasonOwners}, 0),
		makeStack("grant", 1, revA, revB, stacks.NeedsApproval, []stacks.StackUpdateReason{stacks.UpdateReasonDefinition}, 2),
		makeStack("grantpkg", 1, revA, revB, stacks.NeedsApproval, []stacks.StackUpdateReason{stacks.UpdateReasonDefinition, stacks.UpdateReasonPackages}, 1),
	}
	byName := map[string]stacks.Stack{}
	for _, item := range items {
		byName[item.Name] = item
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(items)
	})
	mux.HandleFunc("GET /api/stacks/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(byName[r.PathValue("name")])
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "list") })
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	rowFor := func(name string) string {
		for _, line := range lines[1:] {
			if strings.HasPrefix(line, name+" ") {
				return line
			}
		}
		t.Fatalf("missing row for %s in:\n%s", name, out)
		return ""
	}
	for name, want := range map[string]string{
		"up":       "  -  ",
		"fresh":    "first approval",
		"def":      "stack definition update",
		"pkg":      "package update",
		"both":     "stack definition + package update",
		"own":      "rebuild needed",
		"grant":    "2 new grant(s)",
		"grantpkg": "1 new grant(s), package update",
	} {
		if row := rowFor(name); !strings.Contains(row, want) {
			t.Errorf("%s row %q lacks %q", name, row, want)
		}
	}

	for name, want := range map[string]string{
		"both":     "Update:   stack definition + package update (homelab stacks update both)\n",
		"own":      "Update:   rebuild needed (homelab stacks update own)\n",
		"grantpkg": "Update:   1 new grant(s), package update (homelab stacks approve grantpkg bbbbbbb2)\n",
	} {
		showOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", name) })
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(showOut, want) {
			t.Errorf("show %s output lacks %q:\n%s", name, want, showOut)
		}
	}
	upOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "up") })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(upOut, "Update:") {
		t.Errorf("show up unexpectedly printed Update:\n%s", upOut)
	}
}

func TestStackShowNamesAppUpdatesByAppName(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/arr", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(stacks.Stack{
			Name: "arr", Generation: 1, UpdateState: stacks.CommitsAvailable,
			UpdateReasons: []stacks.StackUpdateReason{stacks.UpdateReasonApp},
			AppUpdates: []stacks.StackAppUpdate{
				{Package: "config.services.prowlarr.package", From: "2.0.5", To: "2.1.0"},
				{Package: "maintainerr", From: "2.18.0", To: "2.19.0"},
			},
		})
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "arr") })
	if err != nil {
		t.Fatal(err)
	}
	if want := "\n          prowlarr 2.0.5 → 2.1.0\n          maintainerr 2.18.0 → 2.19.0\n"; !strings.Contains(out, want) {
		t.Errorf("show lacks %q:\n%s", want, out)
	}
	jsonOut, err := captureStdout(t, func() error { return runApp(t, "--json", "stacks", "show", "arr") })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jsonOut, `"package": "config.services.prowlarr.package"`) {
		t.Errorf("--json lost the attribute:\n%s", jsonOut)
	}
}

func TestStackLinkCommandsAndShowNetwork(t *testing.T) {
	var added []stacks.StackLinkAdd
	var removed []string
	current := stacks.Stack{
		Name:    "arr",
		Source:  "github:o/arr",
		Running: true,
		Address: "10.99.0.2",
		Links: []stacks.StackLink{
			{Target: "ha", Direction: stacks.StackLinkInbound, Address: "10.99.2.2", Running: true},
			{Target: "media", Direction: stacks.StackLinkOutbound, Address: "10.99.1.2", Running: true},
			{Target: "players", Direction: stacks.StackLinkTwoWay, Address: "10.99.3.2", Running: true},
		},
		Network: stacks.StackNetwork{
			Address: "10.99.0.2",
			Gateway: "10.99.0.1",
			Nodes: []stacks.StackNetworkNode{
				{
					Kind:     stacks.NetworkInternet,
					ID:       "internet",
					Label:    "Internet",
					Active:   true,
					Outbound: []stacks.StackNetworkPath{{Protocol: "all", Source: stacks.NetworkSourceBuiltin}},
				},
				{
					Kind:     stacks.NetworkStack,
					ID:       "stack:media",
					Label:    "Media",
					Stack:    "media",
					Active:   true,
					Outbound: []stacks.StackNetworkPath{{Protocol: "all", Source: stacks.NetworkSourceAdded}},
				},
				{
					Kind:   stacks.NetworkOtherStacks,
					ID:     "other_stacks",
					Label:  "2 other stacks",
					Active: true,
				},
			},
			ReachableFrom: []stacks.StackLinkPeer{{Stack: "ha", Address: "10.99.2.2", Running: true}},
			OtherStacks:   2,
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/arr", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(current)
	})
	mux.HandleFunc("POST /api/stacks/arr/links", func(w http.ResponseWriter, r *http.Request) {
		var body stacks.StackLinkAdd
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		added = append(added, body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(current)
	})
	mux.HandleFunc("DELETE /api/stacks/arr/links/{target}", func(w http.ResponseWriter, r *http.Request) {
		removed = append(removed, r.PathValue("target"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(current)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "link", "list", "arr") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"DIRECTION", "ha", "←", "media", "→", "players", "↔"} {
		if !strings.Contains(out, want) {
			t.Errorf("link list output lacks %q:\n%s", want, out)
		}
	}

	out, err = captureStdout(t, func() error { return runApp(t, "stacks", "link", "add", "arr", "notes") })
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 1 || added[0].Target != "notes" || added[0].TwoWay || !strings.Contains(out, "arr can reach notes") {
		t.Errorf("link add one-way: added=%+v out=%q", added, out)
	}

	out, err = captureStdout(t, func() error { return runApp(t, "stacks", "link", "add", "--two-way", "arr", "players") })
	if err != nil {
		t.Fatal(err)
	}
	if len(added) != 2 || added[1].Target != "players" || !added[1].TwoWay || !strings.Contains(out, "arr and players can reach each other") {
		t.Errorf("link add two-way: added=%+v out=%q", added, out)
	}

	out, err = captureStdout(t, func() error { return runApp(t, "stacks", "link", "rm", "arr", "media") })
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != "media" || !strings.Contains(out, "no longer linked to media") {
		t.Errorf("link rm: removed=%v out=%q", removed, out)
	}

	showOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "arr") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Network:", "Internet", "Media (media)", "all ports (added)", "2 other stacks", "blocked"} {
		if !strings.Contains(showOut, want) {
			t.Errorf("show output lacks %q:\n%s", want, showOut)
		}
	}
}

func TestStackEgressCommands(t *testing.T) {
	var saved []stacks.StackEgressIn
	current := stacks.Stack{
		Name:    "arr",
		Source:  "github:o/arr",
		Running: true,
		Address: "10.99.0.2",
		AddedEgress: []stacks.StackEgress{
			{To: "host", Port: 25, Proto: "tcp", Addresses: []string{"10.99.0.1"}},
			{To: "lan", Port: 8000, PortEnd: 8100, Proto: "udp", Addresses: []string{"192.168.1.0/24"}},
		},
		Network: stacks.StackNetwork{
			Address: "10.99.0.2",
			Gateway: "10.99.0.1",
			Nodes: []stacks.StackNetworkNode{
				{
					Kind:     stacks.NetworkHost,
					ID:       "host",
					Label:    "Host",
					Active:   true,
					Outbound: []stacks.StackNetworkPath{{Protocol: "tcp", Port: 25, Source: stacks.NetworkSourceAdded}},
				},
			},
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/arr", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(current)
	})
	mux.HandleFunc("PUT /api/stacks/arr/egress", func(w http.ResponseWriter, r *http.Request) {
		var body stacks.StackEgressSet
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		saved = body.Egress
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(current)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "egress", "list", "arr") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"host", "25/tcp", "lan", "8000-8100/udp"} {
		if !strings.Contains(out, want) {
			t.Errorf("egress list output lacks %q:\n%s", want, out)
		}
	}

	out, err = captureStdout(t, func() error { return runApp(t, "stacks", "egress", "add", "arr", "192.168.1.20", "445") })
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 3 || saved[2].To != "192.168.1.20" || saved[2].Port != 445 || saved[2].Proto != "tcp" {
		t.Errorf("egress add: saved=%+v out=%q", saved, out)
	}

	out, err = captureStdout(t, func() error { return runApp(t, "stacks", "egress", "rm", "arr", "lan", "8000-8100/udp") })
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 1 || saved[0].To != "host" || !strings.Contains(out, "Removed outbound access") {
		t.Errorf("egress rm: saved=%+v out=%q", saved, out)
	}

	showOut, err := captureStdout(t, func() error { return runApp(t, "stacks", "show", "arr") })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(showOut, "25/tcp (added)") {
		t.Errorf("show output lacks added egress:\n%s", showOut)
	}
}

func TestStacksFolderListAndJSON(t *testing.T) {
	current := stacks.Stack{
		Name: "media",
		Folders: []stacks.StackFolder{
			{Path: "/pool/media", Mount: "/data/media", ReadOnly: true},
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/stacks/media", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(current)
	})
	serve(t, mux)

	out, err := captureStdout(t, func() error { return runApp(t, "stacks", "folder", "list", "media") })
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/pool/media", "/data/media", "read-only"} {
		if !strings.Contains(out, want) {
			t.Errorf("folder list output lacks %q:\n%s", want, out)
		}
	}

	jsonOut, err := captureStdout(t, func() error { return runApp(t, "--json", "stacks", "folder", "list", "media") })
	if err != nil {
		t.Fatal(err)
	}
	var got []stacks.StackFolder
	if err := json.Unmarshal([]byte(jsonOut), &got); err != nil || len(got) != 1 || got[0].Path != "/pool/media" || !got[0].ReadOnly {
		t.Fatalf("folder list --json = %q (err=%v)", jsonOut, err)
	}

	if err := runApp(t, "stacks", "folder", "list"); err == nil || !strings.Contains(err.Error(), "homelab stacks folder list <stack>") {
		t.Fatalf("folder list missing arg err = %v", err)
	}
}
