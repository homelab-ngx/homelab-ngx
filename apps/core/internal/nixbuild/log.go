package nixbuild

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// maxBuildLog caps the log kept per build or attempt. A failed nix build prints
// its last lines; the cap keeps the head, which names the step, and the tail,
// which has the error.
const maxBuildLog = 256 << 10

// BuildLog is a capped build or attempt log: every phase and build output line.
// It keeps the first half of maxBuildLog and the most recent rest.
type BuildLog struct {
	mu         sync.Mutex
	head, tail strings.Builder
	dropped    int
}

// Line appends one line to the log, dropping middle lines on a line boundary
// once the log exceeds maxBuildLog.
func (l *BuildLog) Line(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s += "\n"
	if l.head.Len()+len(s) <= maxBuildLog/2 {
		l.head.WriteString(s)
		return
	}
	l.tail.WriteString(s)
	if over := l.tail.Len() - maxBuildLog/2; over > 0 {
		rest := l.tail.String()[over:]
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			rest = rest[i+1:]
		}
		l.dropped += l.tail.Len() - len(rest)
		l.tail.Reset()
		l.tail.WriteString(rest)
	}
}

func (l *BuildLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dropped == 0 {
		return l.head.String() + l.tail.String()
	}
	return fmt.Sprintf("%s[… %d bytes left out …]\n%s", l.head.String(), l.dropped, l.tail.String())
}

// Logf adds a timestamp to a message from the daemon.
func (l *BuildLog) Logf(format string, args ...any) {
	l.Line(time.Now().Format("15:04:05 ") + fmt.Sprintf(format, args...))
}
