package stacks

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"homelab-ngx.com/core/internal/jobs"
)

type commandLogKey struct{}

// withCommandLog returns a context under which each Nix command is written
// to line before it runs, as "run: " and its command line.
func withCommandLog(ctx context.Context, line func(string)) context.Context {
	return context.WithValue(ctx, commandLogKey{}, line)
}

// logCommandsTo is withCommandLog for the operation's log.
func (s *Service) logCommandsTo(ctx context.Context, o *operation) context.Context {
	return withCommandLog(ctx, func(l string) { s.logf(o, "%s", l) })
}

// logCommand writes the command line of name with args to the context's
// command log, if it has one. The environment is never part of it: it may
// hold the host's GitHub token.
func logCommand(ctx context.Context, name string, args []string) {
	if line, ok := ctx.Value(commandLogKey{}).(func(string)); ok {
		line("run: " + commandLine(name, args))
	}
}

const redacted = "[redacted]"

// secretWord is a part of a name whose value is a secret.
const secretWord = `(?:token|passwd|password|passphrase|secret|credential|cookie|authorization|signature|(?:api|access|private|auth)[-_]?key)`

var (
	// secretNameRE matches an argument that names a secret, whose value is
	// the next argument: --token, or access-tokens after --option.
	secretNameRE = regexp.MustCompile(`(?i)^[\w.-]*` + secretWord + `[\w.-]*$`)
	// secretValueRE matches a secret given as name=value, to the end of the
	// argument.
	secretValueRE = regexp.MustCompile(`(?is)((?:[\w.-]*` + secretWord + `[\w.-]*|[?&](?:key|auth|sig))\s*=).+`)
	urlUserRE     = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*)://([^/\s?#]*)@`)
	shellSafeRE   = regexp.MustCompile(`^[\w@%+=:,./#-]+$`)
)

// commandLine is name with args as they would be typed in a shell, on one
// line, with secrets redacted.
func commandLine(name string, args []string) string {
	words := []string{quoteWord(name)}
	prev := ""
	for _, a := range args {
		shown := redactArg(a)
		if secretNameRE.MatchString(prev) {
			shown = redacted
		}
		words = append(words, quoteWord(shown))
		prev = a
	}
	return strings.Join(words, " ")
}

func redactArg(a string) string {
	a = urlUserRE.ReplaceAllStringFunc(a, func(u string) string {
		m := urlUserRE.FindStringSubmatch(u)
		// Over HTTP a user name alone may be a token. Over SSH it is a
		// login name, such as git.
		if !strings.Contains(m[2], ":") && !strings.Contains(strings.ToLower(m[1]), "http") {
			return u
		}
		return m[1] + "://" + redacted + "@"
	})
	a = secretValueRE.ReplaceAllString(a, "${1}"+redacted)
	return jobs.RedactText(a)
}

// quoteWord quotes s for a shell where it needs it. A line break or another
// control character is escaped, so the command stays on one line.
func quoteWord(s string) string {
	switch {
	case shellSafeRE.MatchString(s) || s == redacted:
		return s
	case strings.ContainsFunc(s, unicode.IsControl):
		q := strconv.Quote(s)
		return "$'" + strings.ReplaceAll(q[1:len(q)-1], "'", `\'`) + "'"
	}
	return shellQuote(s)
}
