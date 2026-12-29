package nixbuild

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The product uses iets for each Nix command that iets can do
// (CONTRIBUTING.md, "Where iets is used"). These tests read the product's own
// source, the Go code and image/, and find a direct call of Nix that was added
// by accident. A direct call on purpose goes in one of the two lists below
// with its reason. An entry that no longer matches anything fails too, so the
// lists stay true. Users' scripts, development and CI can call Nix.

const (
	nixCommand = `nix-(?:build|channel|collect-garbage|copy-closure|env|hash|instantiate|prefetch-url|shell|store)`
	nixProgram = `(?:nix|` + nixCommand + `)`
	scriptPath = "[^\\s;&|(\"'`=]*/bin/"
)

// directCall is a Nix command that may be called without iets, and why.
type directCall struct {
	file string // from the root of the repo
	in   string // Go: the declaration it is in. Elsewhere: part of its line.
	text string // Go: the value of the string literal. Elsewhere: unused.
	why  string
}

var goDirectCalls = []directCall{
	{"apps/core/internal/nixbuild/nixbuild.go", "clientCommands", "nix", "names the clients to limit, and runs none"},
	{"apps/core/internal/nixbuild/nixbuild.go", "clientCommands", "nix-build", "names the clients to limit, and runs none"},
	{"apps/core/internal/nixbuild/nixbuild.go", "clientCommands", "nix-instantiate", "names the clients to limit, and runs none"},
	{"apps/core/internal/nixbuild/nixbuild.go", "clientCommands", "nix-store", "names the clients to limit, and runs none"},
	{"apps/core/internal/stacks/iets.go", "ietsNix", "nix", "the first argument of iets"},
	{"apps/core/internal/stacks/iets.go", "ietsNixName", "nix", "the word nix in a fallback note, not a command to run"},
	{"apps/core/internal/stacks/container.go", "setProfile", "nix-env", "profiles: iets has no nix-env"},
	{"apps/core/internal/stacks/container.go", "setProfile", "nix-env", "profiles: iets has no nix-env"},
	{"apps/core/internal/stacks/container.go", "switchProfile", "nix-env", "profiles: iets has no nix-env"},
	{"apps/core/internal/stacks/nixstore.go", "prune", "nix-env", "profiles: iets has no nix-env"},
	{"apps/core/internal/stacks/nixstore.go", "collect", "nix-collect-garbage", "iets has no garbage collector"},
}

var scriptDirectCalls = []directCall{
	{"image/core-extension.sh", "iets=$(nix ", "", "builds iets itself, on a host that has none yet"},
	{"image/base/mkosi.extra/usr/lib/systemd/system/homelab-nix-optimise.service", "nix-store --optimise", "", "store upkeep, in the OS Image: iets has none"},
}

// call is one direct call found.
type call struct {
	file, in, text string
	line           int
}

// sourceTree finds the Go source in a checkout (apps/core) or in the Nix
// package's source tree (core at the root, without the apps/ prefix).
func sourceTree(t *testing.T) (root string, dirs []string, prefix string) {
	t.Helper()
	for _, c := range []struct{ root, core, backup, prefix string }{
		{filepath.Join("..", "..", "..", ".."), "apps/core", "apps/backup-runner", ""},
		{filepath.Join("..", "..", ".."), "core", "backup-runner", "apps/"},
	} {
		if st, err := os.Stat(filepath.Join(c.root, c.core)); err == nil && st.IsDir() {
			return c.root, []string{c.core, c.backup}, c.prefix
		}
	}
	t.Skip("not in a homelab-ngx checkout or Nix source tree")
	return "", nil, ""
}

func TestGoCallsOnlyIets(t *testing.T) {
	t.Parallel()
	root, dirs, prefix := sourceTree(t)
	var calls []call
	files := 0
	for _, dir := range dirs {
		walk(t, root, dir, func(file string, src []byte) {
			file = prefix + file
			// The image check's helpers run on the machine that tests the image.
			if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") ||
				strings.HasPrefix(file, "apps/core/internal/imagecheck/") {
				return
			}
			files++
			found, err := goCalls(file, src)
			if err != nil {
				t.Fatal(err)
			}
			calls = append(calls, found...)
		})
	}
	if files < 100 {
		t.Fatalf("read %d Go files: the walk missed the source", files)
	}
	check(t, calls, goDirectCalls, func(c call, d directCall) bool { return c.in == d.in && c.text == d.text })
}

// The Nix package's own tests have only apps/, so there this one skips.
func TestScriptsCallOnlyIets(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "..", "..")
	if _, err := os.Stat(filepath.Join(root, "image")); err != nil {
		t.Skip("not in a checkout")
	}
	var calls []call
	walk(t, root, "image", func(file string, src []byte) {
		if !strings.HasSuffix(file, ".md") {
			calls = append(calls, scriptCalls(file, string(src))...)
		}
	})
	check(t, calls, scriptDirectCalls, func(c call, d directCall) bool { return strings.Contains(c.text, d.in) })
}

func check(t *testing.T, calls []call, allowed []directCall, matches func(call, directCall) bool) {
	t.Helper()
	used := make([]bool, len(allowed))
	for _, c := range calls {
		i := -1
		for j, d := range allowed {
			if !used[j] && d.file == c.file && matches(c, d) {
				i = j
				break
			}
		}
		if i < 0 {
			t.Errorf("%s:%d calls Nix directly: %s\nUse iets if it can do this. If the call is on purpose, add it to the list with the reason.", c.file, c.line, c.text)
			continue
		}
		used[i] = true
	}
	for i, d := range allowed {
		if !used[i] {
			t.Errorf("%s no longer has a direct call in %q; remove it from the list", d.file, d.in)
		}
	}
}

func walk(t *testing.T, root, dir string, fn func(file string, src []byte)) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(root, dir), func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		file, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if e.IsDir() && (e.Name() == "testdata" || file == "image/out") {
			return filepath.SkipDir
		}
		if !e.Type().IsRegular() {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fn(filepath.ToSlash(file), src)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

var (
	// goName is a string that is a Nix command, by name or by path.
	goName = regexp.MustCompile(`^(?:\S*/bin/)?` + nixProgram + `$`)
	// goPath is one by path inside a longer string.
	goPath = regexp.MustCompile(`/bin/` + nixProgram + `(?:[^\w-]|$)`)
	// scriptCall is one in a line of a script or a unit: nix with an
	// argument, or one of the others. The first group is what precedes it.
	// Only a command given by its path may end in a quote: "nix" also ends
	// a sentence.
	scriptCall = regexp.MustCompile("(^|.*?[\\s;&|(\"'`=@!])(" + scriptPath + `nix["']\s+[^\s;&|)]|(?:` + scriptPath + ")?(?:" +
		`nix\s+[^\s;&|)]|` + nixCommand + "(?:[\\s;&|)\"'`]|$)))")
)

// ietsBefore matches the text before `nix` in `iets nix`, with iets also by
// path, in a variable or as a unit's command.
var ietsBefore = regexp.MustCompile("(?:^|[\\s;&|(`]|Exec\\w*=[-@:+!|]*)" + `["']?(?:[^\s="']*/)?\$?\{?iets\}?["']?\s*$`)

// developer matches the commands that scriptCalls leaves out.
var developer = regexp.MustCompile(`^nix\s+(?:develop|fmt|flake\s+check)(?:\s|$)`)

// goCalls finds the strings of a Go file that name a Nix command: the
// program of a cmdrunner.Cmd or an exec.Command is always one. A command
// inside a shell script is found after a "-c" argument.
func goCalls(file string, src []byte) ([]call, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return nil, err
	}
	var out []call
	for _, decl := range f.Decls {
		if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.IMPORT {
			continue
		}
		scripts := map[ast.Node]bool{}
		ast.Inspect(decl, func(n ast.Node) bool {
			var args []ast.Expr
			switch n := n.(type) {
			case *ast.CallExpr:
				args = n.Args
			case *ast.CompositeLit:
				args = n.Elts
			case *ast.BasicLit:
				if n.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(n.Value)
				if err != nil {
					return true
				}
				if goName.MatchString(s) || goPath.MatchString(s) || scripts[n] && len(scriptCalls(file, s)) > 0 {
					out = append(out, call{file: file, in: declName(decl, n.Pos()), text: s, line: fset.Position(n.Pos()).Line})
				}
			}
			for i := 1; i < len(args); i++ {
				flag, ok := args[i-1].(*ast.BasicLit)
				if !ok || flag.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(flag.Value)
				if err != nil || !strings.HasPrefix(v, "-") || !strings.HasSuffix(v, "c") || strings.ContainsAny(v, " \t") {
					continue
				}
				ast.Inspect(args[i], func(n ast.Node) bool {
					if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						scripts[lit] = true
					}
					return true
				})
			}
			return true
		})
	}
	return out, nil
}

// declName is the function, or the variable or constant, that holds pos.
func declName(decl ast.Decl, pos token.Pos) string {
	switch d := decl.(type) {
	case *ast.FuncDecl:
		return d.Name.Name
	case *ast.GenDecl:
		for _, s := range d.Specs {
			if v, ok := s.(*ast.ValueSpec); ok && v.Pos() <= pos && pos < v.End() {
				return v.Names[0].Name
			}
		}
	}
	return ""
}

// scriptCalls finds the direct calls in a script or a unit. It leaves out
// comments, `iets nix`, and the commands that only a developer runs: nix
// develop, nix fmt and nix flake check.
func scriptCalls(file, src string) []call {
	var out []call
	sc := bufio.NewScanner(strings.NewReader(src))
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		text := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(text, "#") {
			continue
		}
		for rest := text; ; {
			m := scriptCall.FindStringSubmatchIndex(rest)
			if m == nil {
				break
			}
			before, found := rest[:m[4]], rest[m[4]:]
			rest = rest[m[5]:]
			if developer.MatchString(found) || ietsBefore.MatchString(before) {
				continue
			}
			out = append(out, call{file: file, text: text, line: n})
		}
	}
	return out
}

func TestDirectCallsAreFound(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]int{
		`r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: "nix", Args: a})`:      1,
		`r.Run(ctx, cmdrunner.Cmd{Module: "stacks", Name: "nix-store"})`:         1,
		`exec.Command("nix-instantiate", "--parse", "-")`:                        1,
		`exec.Command("/usr/bin/nix", "build")`:                                  1,
		`exec.Command("systemd-run", "--pipe", "nix", "eval")`:                   1,
		`exec.Command("sh", "-c", "cd /x && nix build .#y")`:                     1,
		`exec.Command("bash", "-lc", "nix build .#y")`:                           1,
		`exec.Command("sh", "-ec", "nix eval --raw .#y")`:                        1,
		`exec.Command("sh", "-c", "out=$(nix-build "+f+")")`:                     1,
		`unit := "[Service]\nExecStart=/usr/bin/nix-store --optimise\n"`:         1,
		`exec.Command("iets", "store", "query", p)`:                              0,
		`exec.Command("sh", "-c", "iets nix build .#y")`:                         0,
		`fmt.Errorf("nix build failed (exit %d)", n)`:                            0,
		`x := []string{"/nix", "/nix/store", "nix-daemon.service", "nix.slice"}`: 0,
	} {
		got, err := goCalls("x.go", []byte("package x\nfunc f() {\n"+src+"\n}\n"))
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if len(got) != want {
			t.Errorf("%s: found %v, want %d", src, got, want)
		}
	}
	for src, want := range map[string]int{
		`nix build .#core-extension`: 1,
		`ext=$(nix --extra-experimental-features 'nix-command flakes' build "$x")`: 1,
		"\t@nix eval --raw .#x":                                     1,
		`ExecStart=/usr/bin/nix-store --optimise`:                   1,
		`if ! nix-instantiate --parse "$f"; then`:                   1,
		`nix develop -c make x && nix build .#y`:                    1,
		`iets nix build .#x && nix store gc`:                        1,
		`nix build .#x && nix store gc`:                             2,
		`nix-collect-garbage`:                                       1,
		`"/usr/bin/nix" build .#x`:                                  1,
		`"$nix/bin/nix" build .#x`:                                  1,
		`"$iets" nix build .#x`:                                     0,
		`${iets} nix build .#x`:                                     0,
		`/usr/bin/iets nix build .#x`:                               0,
		`IETS="$iets" nix build .#x`:                                1,
		`ExecStart=/usr/bin/iets nix build .#x`:                     0,
		"out=`iets nix build .#x`":                                  0,
		`IETS=$iets nix build .#x`:                                  1,
		`run: "nix flake prefetch x"`:                               1,
		`nix develop .#image -c image/build.sh`:                     0,
		`nix fmt -- --fail-on-change`:                               0,
		`nix flake check --no-build`:                                0,
		`# nix build .#x`:                                           0,
		`iets build .#x; iets nix flake prefetch x`:                 0,
		`uses: cachix/install-nix-action@v32`:                       0,
		`key: nix-verify-${{ x }}`:                                  0,
		`What=/var/nix`:                                             0,
		`mountpoint -q /nix || exit 1`:                              0,
		`echo "building it with nix" >&2`:                           0,
		`verify: daemon-test nix-check sh-check`:                    0,
		`ConditionPathExists=!/var/lib/homelab/nix-store-optimised`: 0,
	} {
		if got := scriptCalls("x", src); len(got) != want {
			t.Errorf("%s: found %v, want %d", src, got, want)
		}
	}
}
