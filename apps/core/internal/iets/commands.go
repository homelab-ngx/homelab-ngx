package iets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"homelab-ngx.com/core/internal/cmdrunner"
)

type Prefetched struct {
	Hash      string `json:"hash"`
	StorePath string `json:"storePath"`
	Locked    struct {
		Type         string `json:"type"`
		Owner        string `json:"owner"`
		Repo         string `json:"repo"`
		URL          string `json:"url"`
		Ref          string `json:"ref"`
		Rev          string `json:"rev"`
		Dir          string `json:"dir"`
		LastModified int64  `json:"lastModified"`
	} `json:"locked"`
}

type Fetch struct {
	Ref, AsUser string
	Refresh     bool
}

var ErrPrefetchOutput = errors.New("unreadable output")

// Prefetch uses classic mode so the path exists in the host's store.
func (c Client) Prefetch(ctx context.Context, f Fetch) (Prefetched, error) {
	flags := []string{"--json"}
	if f.Refresh {
		flags = append(flags, "--refresh")
	}
	res, err := c.classic(ctx, prefetch, flags, []string{"--", f.Ref}, f.AsUser, nil)
	if err != nil {
		return Prefetched{}, err
	}
	var out Prefetched
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		return Prefetched{}, fmt.Errorf("%w: %w", ErrPrefetchOutput, err)
	}
	return out, nil
}

type Archive struct {
	Path   string             `json:"path"`
	Inputs map[string]Archive `json:"inputs"`
}

func (c Client) Archive(ctx context.Context, ref string) (Archive, error) {
	res, err := c.classic(ctx, archive, []string{"--json"}, []string{"--", ref}, "", nil)
	if err != nil {
		return Archive{}, err
	}
	var root Archive
	err = json.Unmarshal([]byte(res.Stdout), &root)
	return root, err
}

func (c Client) Lock(ctx context.Context, dir string) error {
	_, err := c.classic(ctx, lock, nil, []string{"path:" + dir}, "", nil)
	return err
}

func (c Client) EvalVersions(ctx context.Context, ref, expr string) (map[string]*string, error) {
	flags := []string{"--json", "--option", "allow-import-from-derivation", "false", "--apply", expr}
	res, err := c.classic(ctx, eval, flags, []string{"--", ref}, "", nil)
	if err != nil {
		return nil, err
	}
	var out map[string]*string
	if json.Unmarshal([]byte(res.Stdout), &out) != nil {
		return nil, errors.New("unreadable nix output")
	}
	return out, nil
}

func (c Client) EvalLocked(ctx context.Context, ref string) (string, error) {
	res, err := c.classic(ctx, eval, []string{"--no-update-lock-file", "--raw"}, []string{ref}, "", nil)
	return res.Stdout, err
}

type Build struct {
	Target, OutLink, BuildDir string
	// OnLine streams the structured log instead of buffering stderr.
	OnLine func(stream, line string)
}

var ErrBuildPath = errors.New("building: nix did not print one store path")

func (c Client) Build(ctx context.Context, b Build) (string, error) {
	flags := []string{"--no-link", "--print-out-paths"}
	if b.OutLink != "" {
		flags = []string{"--out-link", b.OutLink, "--print-out-paths"}
	}
	if b.OnLine != nil {
		flags = append(flags, "--print-build-logs", "--log-format", "internal-json")
	}
	if b.BuildDir != "" {
		flags = append(flags, "--option", "build-dir", b.BuildDir)
	}
	res, err := c.classic(ctx, build, flags, []string{"--", b.Target}, "", b.OnLine)
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(res.Stdout)
	if !strings.HasPrefix(path, "/nix/store/") || strings.ContainsAny(path, " \n") {
		return "", ErrBuildPath
	}
	return path, nil
}

func (c Client) Deriver(ctx context.Context, system string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	res, err := c.native(ctx, "store", "query", "--deriver", system)
	return strings.TrimSpace(res.Stdout), err
}

func (c Client) Requisites(ctx context.Context, drv string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	res, err := c.native(ctx, "store", "query", "--requisites", "--include-outputs", drv)
	if err != nil {
		return nil, err
	}
	return strings.Split(res.Stdout, "\n"), nil
}

type Package struct {
	Name string   `json:"name"`
	A    []string `json:"a"`
	B    []string `json:"b"`
}

func ParseClosureDiff(out string) ([]Package, error) {
	var diff struct {
		Packages []Package `json:"packages"`
	}
	if err := json.Unmarshal([]byte(out), &diff); err != nil {
		return nil, fmt.Errorf("reading the closure diff: %w", err)
	}
	if diff.Packages == nil {
		return nil, errors.New("reading the closure diff: it has no packages list")
	}
	return diff.Packages, nil
}

func (c Client) Diff(ctx context.Context, from, to string) ([]Package, error) {
	args := []string{"diff", "--closure", "--json", from, to}
	LogCommand(ctx, Name, args)
	res, err := c.Runner.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: Name, Args: args, ExpectExit: []int{1}})
	// Exit 1 means different closures only if iets wrote a diff. The scope
	// can also exit 1 before the command starts.
	if err != nil && res.ExitCode != 1 {
		return nil, err
	}
	packages, parseErr := ParseClosureDiff(res.Stdout)
	if parseErr != nil && err != nil {
		return nil, err
	}
	return packages, parseErr
}

type Diagnostic struct {
	Code    string `json:"code"`
	Message string `json:"raw_msg"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
}

// Parse checks stdin without evaluating it. A diagnostic describes the file.
// A runner error with no diagnostic means the check itself failed.
func (c Client) Parse(ctx context.Context, text string, memoryMax uint64) (Diagnostic, error) {
	res, err := c.Runner.Run(ctx, cmdrunner.Cmd{Module: "drafts", Name: Name,
		Args:  []string{"parse", "--check", "--log-format", "internal-json", "/dev/stdin"},
		Stdin: strings.NewReader(text), ExpectExit: []int{1}, MemoryMax: memoryMax})
	if res.ExitCode == 1 {
		for line := range strings.SplitSeq(res.Stderr, "\n") {
			var rec Diagnostic
			if raw, ok := strings.CutPrefix(line, "@nix "); ok && json.Unmarshal([]byte(raw), &rec) == nil && rec.Code != "" && rec.Message != "" {
				return rec, err
			}
		}
	}
	if err == nil && res.ExitCode != 0 {
		err = errors.New("no parse diagnostic")
	}
	return Diagnostic{}, err
}
