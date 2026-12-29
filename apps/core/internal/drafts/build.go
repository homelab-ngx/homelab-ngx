package drafts

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"homelab-ngx.com/core/internal/cmdrunner"
	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/stacks"
	"homelab-ngx.com/core/internal/store"
)

// Check reads the saved files with changes on top, or the saved files alone
// when changes is nil, the way an install would under the draft's name, and
// stores the result on the draft. It parses flake.nix and each changed Nix
// file; a check of the saved files parses every Nix file.
func (s *Service) Check(ctx context.Context, name string, changes *[]DraftChange) (DraftCheck, error) {
	if _, err := s.row(ctx, name); err != nil {
		return DraftCheck{}, err
	}
	c := DraftCheck{CheckedAt: s.now().UTC()}
	saved, err := s.read(name)
	if err != nil {
		return DraftCheck{}, err
	}
	files := saved
	var parse []string
	if changes == nil {
		rev, _, err := s.head(ctx, name)
		if err != nil {
			return DraftCheck{}, err
		}
		c.Saved, c.Rev = true, rev
		for p := range saved {
			parse = append(parse, p)
		}
	} else {
		if files, err = saved.apply(*changes); err != nil {
			return DraftCheck{}, err
		}
		parse = append(saved.changed(files), stacks.FlakeFile)
	}
	c.Problems = checkFiles(files.text(stacks.ManifestFile), files.text(stacks.FlakeFile), s.manifestHost(name))
	// A draft can hold 500 files, so the whole pass has a limit too.
	parseCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var unread error // the first file iets could not check
	slices.Sort(parse)
	for _, p := range slices.Compact(parse) {
		f, ok := files[p]
		if !ok || f.Binary || !strings.HasSuffix(p, ".nix") {
			continue
		}
		msg, err := s.parseNix(parseCtx, p, f.Content)
		if ctx.Err() != nil {
			return DraftCheck{}, ctx.Err() // the client left
		}
		if msg != "" {
			c.Problems = append(c.Problems, DraftProblem{File: p, Message: msg})
		}
		if parseCtx.Err() != nil {
			unread = httpx.Unavailable(checkFailed, "The check timed out before it read every file.")
			break
		}
		if err != nil && unread == nil {
			unread = err
		}
	}
	// With no problem found, a draft not read in full has no result. With
	// one, it has failed whatever the other files hold.
	if unread != nil && len(c.Problems) == 0 {
		return DraftCheck{}, unread
	}
	c.OK = len(c.Problems) == 0
	b, _ := json.Marshal(c)
	if err := s.st.Queries().SetDraftCheck(ctx, store.SetDraftCheckParams{Name: name, CheckResult: string(b)}); err != nil {
		return DraftCheck{}, err
	}
	return c, nil
}

// The limits of a check. A small file can take a parser seconds and a
// gigabyte.
const (
	checkTimeout = time.Minute
	parseTimeout = 2 * time.Second
	parseMemory  = 256 << 20
)

// parseNix parses the Nix file at path with iets, without evaluating it, and
// returns what is wrong with it: a syntax error or an undefined variable,
// with its line, or "". An error means iets could not say (it ran out of time
// or memory, or did not start); nix still reads the file at Build, or at an
// installed stack's first build. The memory limit is the scope's, not an rlimit,
// because iets reserves 4 GiB of address space for its stack.
func (s *Service) parseNix(ctx context.Context, path, text string) (string, error) {
	if strings.TrimSpace(text) == "" {
		return "", nil // empty flake.nix: checkFiles says so; elsewhere, nix says nothing useful
	}
	ctx, cancel := context.WithTimeout(ctx, parseTimeout)
	defer cancel()
	res, err := s.r.Run(ctx, cmdrunner.Cmd{
		Module: "drafts", Name: "iets",
		// Not "-": iets reads that as a list of files to parse.
		Args:  []string{"parse", "--check", "--log-format", "internal-json", "/dev/stdin"},
		Stdin: strings.NewReader(text), ExpectExit: []int{1}, MemoryMax: parseMemory,
	})
	if err == nil && res.ExitCode == 0 {
		return "", nil
	}
	// systemd-run exits 1 as well when it cannot start the scope; only
	// iets's own record is about the file.
	code, msg := "", ""
	if res.ExitCode == 1 {
		code, msg = parseError(res.Stderr, text)
	}
	switch {
	case code == "parse" || code == "undefined-var":
		return msg, nil
	case ctx.Err() == context.Canceled:
		return "", ctx.Err()
	}
	s.log.Warn("Nix file not parsed", "file", path, "error", err)
	switch {
	case code == "io":
		return "", httpx.Unavailable(checkFailed, "Could not check %s: %s.", path, msg)
	case ctx.Err() != nil:
		return "", httpx.Unavailable(checkFailed, "Could not check %s: the check timed out.", path)
	}
	return "", httpx.Unavailable(checkFailed, "Could not check %s. See the daemon log for details.", path)
}

// checkFailed is the problem code of a check that could not read a file.
// The dashboard's Install goes on past it.
const checkFailed = "draft_check_failed"

// parseError is the error iets reported: its code (parse, undefined-var or
// io) and its message. A syntax error or undefined variable is shown with its
// line and column, the offending source line and a caret under the column:
//
//	line 2, column 7: syntax error, unexpected ';'
//	    x = ;
//	        ^
//
// Both are "" when stderr has no such record.
func parseError(stderr, text string) (code, msg string) {
	for l := range strings.SplitSeq(stderr, "\n") {
		var rec struct {
			Code   string `json:"code"`
			Msg    string `json:"raw_msg"`
			Line   int    `json:"line"`
			Column int    `json:"column"`
		}
		b, ok := strings.CutPrefix(l, "@nix ")
		if !ok || json.Unmarshal([]byte(b), &rec) != nil || rec.Code == "" || rec.Msg == "" {
			continue
		}
		msg, _, _ = strings.Cut(strings.TrimSpace(ansiRE.ReplaceAllString(rec.Msg, "")), "\n")
		if rec.Line > 0 {
			msg = fmt.Sprintf("line %d, column %d: %s", rec.Line, rec.Column, msg)
			if src, caret, ok := sourceContext(text, rec.Line, rec.Column); ok {
				msg += "\n" + src + "\n" + caret
			}
		}
		return rec.Code, msg
	}
	return "", ""
}

const (
	sourceIndent   = "  "
	sourceTabWidth = 4
	maxSourceWidth = 120
)

// sourceContext renders line (1-based) of text and a caret under the byte
// column (1-based). Tabs expand to spaces on 4-column stops, and a long line
// is cut to at most maxSourceWidth columns around the column with an ellipsis
// on the side that was cut.
func sourceContext(text string, line, column int) (src, caret string, ok bool) {
	if line < 1 {
		return "", "", false
	}
	lines := strings.Split(text, "\n")
	if line > len(lines) {
		return "", "", false
	}
	raw := strings.TrimSuffix(lines[line-1], "\r")
	targetByte := column - 1
	if targetByte < 0 {
		targetByte = 0
	}
	var expanded strings.Builder
	vis, targetVis := 0, -1
	for off := 0; off < len(raw); {
		if targetVis < 0 && off >= targetByte {
			targetVis = vis
		}
		r, size := utf8.DecodeRuneInString(raw[off:])
		if r == '\t' {
			n := sourceTabWidth - vis%sourceTabWidth
			expanded.WriteString(strings.Repeat(" ", n))
			vis += n
		} else {
			expanded.WriteRune(r)
			vis++
		}
		off += size
	}
	if targetVis < 0 {
		targetVis = vis // at or past the end of the line
	}
	display := []rune(expanded.String())
	start, end := 0, len(display)
	left, right := false, false
	if len(display) > maxSourceWidth {
		width := maxSourceWidth - 2 // room for an ellipsis on each side
		start = targetVis - width/2
		if start < 0 {
			start = 0
		}
		end = start + width
		if end > len(display) {
			end = len(display)
			start = end - width
			if start < 0 {
				start = 0
			}
		}
		left, right = start > 0, end < len(display)
	}
	offset := targetVis - start
	if offset < 0 {
		offset = 0
	}
	if offset > end-start {
		offset = end - start
	}
	var s strings.Builder
	s.WriteString(sourceIndent)
	if left {
		s.WriteRune('…')
	}
	s.WriteString(string(display[start:end]))
	if right {
		s.WriteRune('…')
	}
	var c strings.Builder
	c.WriteString(sourceIndent)
	if left {
		c.WriteByte(' ')
	}
	c.WriteString(strings.Repeat(" ", offset))
	c.WriteByte('^')
	return s.String(), c.String(), true
}

// CheckFiles is what a check finds in a manifest and flake.nix installed as
// name: the manifest's errors as an install would report them, and a
// flake.nix that cannot be the stack's.
func CheckFiles(name, manifest, flake string) []DraftProblem {
	return checkFiles(manifest, flake, stacks.ManifestHost{Name: name})
}

func checkFiles(manifest, flake string, host stacks.ManifestHost) []DraftProblem {
	out := []DraftProblem{}
	if strings.TrimSpace(manifest) == "" {
		out = append(out, DraftProblem{File: stacks.ManifestFile, Message: "homelab-stack.json is empty."})
	} else {
		vm, err := stacks.ValidateManifest([]byte(manifest), host)
		if err != nil {
			out = append(out, DraftProblem{File: stacks.ManifestFile, Message: err.Error()})
		}
		if len(vm.Unknown) > 0 {
			out = append(out, DraftProblem{
				File:    stacks.ManifestFile,
				Message: (&stacks.UnknownFieldsError{Fields: vm.Unknown}).Error(),
			})
		}
	}
	switch {
	case strings.TrimSpace(flake) == "":
		out = append(out, DraftProblem{File: stacks.FlakeFile, Message: "flake.nix is empty."})
	case !strings.Contains(flake, "nixosModules"):
		out = append(out, DraftProblem{File: stacks.FlakeFile,
			Message: "flake.nix has to export the stack's module as nixosModules.default."})
	}
	return out
}

// manifestHost is this host, for manifest validation of a draft installed
// as name.
func (s *Service) manifestHost(name string) stacks.ManifestHost {
	return stacks.ManifestHost{Domain: s.stacksDomain(), NeedDomain: s.stacks != nil, Name: name}
}

func (s *Service) stacksDomain() string {
	if s.stacks == nil {
		return ""
	}
	return s.stacks.Domain()
}

func (s *Service) stacksGate() *stacks.StoreGate {
	if s.stacks == nil {
		return nil
	}
	return s.stacks.StoreGate()
}

// Build builds the saved commit the way an install would, in the
// background. Get shows it while it runs and keeps the result.
func (s *Service) Build(ctx context.Context, name string) (Draft, error) {
	if s.jobsService() != nil {
		return s.enqueueBuildJob(ctx, name)
	}
	if _, err := s.row(ctx, name); err != nil {
		return Draft{}, err
	}
	rev, _, err := s.head(ctx, name)
	if err != nil {
		return Draft{}, err
	}
	s.mu.Lock()
	if s.builds[name] != nil {
		s.mu.Unlock()
		return Draft{}, httpx.Conflict("build_running", "a build of %q is already running", name)
	}
	b := &running{view: DraftBuild{Rev: rev, StartedAt: s.now().UTC(), Result: BuildRunning}}
	s.builds[name] = b
	s.mu.Unlock()
	s.storeBuild(ctx, name, b.view)
	go s.runBuild(name, rev, b)
	return s.Get(ctx, name)
}

func (s *Service) runBuild(name, rev string, b *running) {
	// The build outlives the request that started it.
	ctx := context.Background()
	line := func(l string) {
		s.mu.Lock()
		b.log.Line(l)
		s.mu.Unlock()
	}
	line(fmt.Sprintf("%s Building commit %s of %s", time.Now().Format("15:04:05"), short(rev), name))
	system, err := s.build(ctx, stacks.FileBuild{
		Runner: s.r, Name: name, GPU: s.gpu, TimeZone: stacks.HostTimeZone(),
		Domain: s.stacksDomain(), Gate: s.stacksGate(),
		Ref:    s.source(name) + "?ref=" + branch + "&rev=" + rev,
		OnLine: line,
		OnStart: func(_, spec, nixpkgs string) {
			line(fmt.Sprintf("%s With nixpkgs %s (%s)", time.Now().Format("15:04:05"), spec, short(nixpkgs)))
		},
	})
	s.mu.Lock()
	v := b.view
	now := s.now().UTC()
	v.FinishedAt = &now
	if err != nil {
		v.Result, v.Error = BuildFailed, nixError(b.log.String(), err)
		b.log.Line(fmt.Sprintf("%s Failed: %v", time.Now().Format("15:04:05"), err))
	} else {
		v.Result, v.System = BuildBuilt, system
		b.log.Line(fmt.Sprintf("%s Built %s", time.Now().Format("15:04:05"), system))
	}
	v.Log = b.log.String()
	s.mu.Unlock()
	s.storeBuild(ctx, name, v)
	s.mu.Lock()
	delete(s.builds, name)
	s.mu.Unlock()
	s.log.Info("draft built", "draft", name, "rev", rev, "result", v.Result)
}

func (s *Service) storeBuild(ctx context.Context, name string, v DraftBuild) {
	b, _ := json.Marshal(v)
	if err := s.st.Queries().SetDraftBuild(ctx, store.SetDraftBuildParams{Name: name, BuildResult: string(b)}); err != nil {
		s.log.Warn("draft build not stored", "draft", name, "error", err)
	}
}

func short(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// maxError caps the error a build keeps: enough for every error block of a
// failed evaluation, small enough to hand to the assistant.
const maxError = 16 << 10

// nixError is why a build failed, from its log: nix's error blocks (each
// starts with "error:" and runs to the next line that is not part of it),
// without colours. When nix printed none, it is err.
func nixError(log string, err error) string {
	var b strings.Builder
	in := false
	for l := range strings.SplitSeq(ansiRE.ReplaceAllString(log, ""), "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "error:"):
			in = true
		case in && (t == "" || strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") || strings.HasPrefix(t, "…") || strings.HasPrefix(t, "at ") || strings.HasPrefix(t, "|")):
		default:
			in = false
		}
		if in {
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return err.Error()
	}
	if len(out) > maxError {
		out = out[:maxError] + "\n[… cut …]"
	}
	return out
}
