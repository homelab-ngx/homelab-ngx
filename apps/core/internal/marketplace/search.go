package marketplace

import (
	"cmp"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/stacks"
)

// MaxSearchQuery bounds the search query parameter in bytes.
const MaxSearchQuery = 100

// NormalizeSource canonicalizes a stack source for deduplication across
// marketplaces and matching against installed stacks:
//   - github:owner/repo[/ref] -> github:owner/repo (lowercased)
//   - git+https://github.com/owner/repo[.git][?ref=...] -> github:owner/repo (lowercased)
//   - other git+ URLs -> query stripped, trailing "/" and ".git" trimmed, host lowercased
func NormalizeSource(source string) string {
	source = strings.TrimSpace(source)
	if rest, ok := strings.CutPrefix(source, "github:"); ok {
		parts := strings.Split(rest, "/")
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return "github:" + strings.ToLower(parts[0]) + "/" + strings.ToLower(parts[1])
		}
		return "github:" + strings.ToLower(rest)
	}
	if raw, ok := strings.CutPrefix(source, "git+"); ok {
		if u, err := url.Parse(raw); err == nil && u.Scheme != "" {
			u.RawQuery = ""
			u.Fragment = ""
			p := strings.TrimSuffix(u.Path, "/")
			if strings.HasSuffix(strings.ToLower(p), ".git") {
				p = p[:len(p)-4]
			}
			if strings.EqualFold(u.Scheme, "https") && strings.EqualFold(u.Hostname(), "github.com") && (u.Port() == "" || u.Port() == "443") {
				parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
				if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
					return "github:" + strings.ToLower(parts[0]) + "/" + strings.ToLower(parts[1])
				}
			}
			u.Scheme = strings.ToLower(u.Scheme)
			u.Host = strings.ToLower(u.Host)
			u.Path = p
			return "git+" + u.String()
		}
	}
	return source
}

// readableManifestVersion reports whether this daemon can read a stack
// manifest with the given "major.minor" version string. Within major 1 the
// daemon reads every field it knows and ignores unknown fields; another major
// is refused.
func readableManifestVersion(version string) bool {
	maj, _, ok := ParseMajorMinor(version)
	return ok && maj == stacks.ManifestMajor
}

// searchIndexes runs search over already-parsed indexes in marketplace order,
// deduplicating stacks by normalized source and annotating installed stacks.
func searchIndexes(indexes []Index, installed map[string]MarketplaceInstalledStack, query string) ([]MarketplaceSearchStack, error) {
	if len(query) > MaxSearchQuery {
		return nil, httpx.BadRequest("invalid_query", "query is longer than %d bytes", MaxSearchQuery)
	}
	tokens, empty := queryTokens(query)
	if !empty && len(tokens) == 0 {
		return []MarketplaceSearchStack{}, nil
	}

	type hit struct {
		score int
		stack MarketplaceSearchStack
	}

	seen := make(map[string]struct{})
	hits := make([]hit, 0)

	for _, idx := range indexes {
		for _, st := range idx.Stacks {
			norm := NormalizeSource(st.Source)
			if _, dup := seen[norm]; dup {
				continue
			}
			seen[norm] = struct{}{}

			score := 0
			var svcMatched []bool
			if !empty {
				var ok bool
				score, svcMatched, ok = scoreStack(st, tokens)
				if !ok {
					continue
				}
			}

			services := make([]MarketplaceSearchService, len(st.Services))
			for i, svc := range st.Services {
				services[i] = MarketplaceSearchService{
					Unit:        svc.Unit,
					Label:       svc.Label,
					Description: svc.Description,
					Upstream:    svc.Upstream,
					Icon:        svc.Icon,
					Matched:     len(svcMatched) > i && svcMatched[i],
				}
			}

			res := MarketplaceSearchStack{
				Source:      st.Source,
				Owner:       SourceOwner(st.Source),
				Name:        st.Name,
				Description: st.Description,
				Icon:        st.Icon,
				Version:     st.Version,
				Readable:    readableManifestVersion(st.Version),
				Services:    services,
			}
			if inst, ok := installed[norm]; ok {
				instCopy := inst
				res.Installed = &instCopy
			}
			hits = append(hits, hit{score: score, stack: res})
		}
	}

	slices.SortFunc(hits, func(a, b hit) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := cmp.Compare(a.stack.Name, b.stack.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.stack.Source, b.stack.Source)
	})

	out := make([]MarketplaceSearchStack, len(hits))
	for i, h := range hits {
		out[i] = h.stack
	}
	return out, nil
}

// scoreStack evaluates all query tokens against st using AND semantics across
// three tiers:
//   - 3: service label or stack name
//   - 2: service unit (without ".service")
//   - 1: service description or stack description
func scoreStack(st IndexStack, tokens []string) (int, []bool, bool) {
	nameWords := tokenize(st.Name)
	descWords := tokenize(st.Description)

	n := len(st.Services)
	labelWords := make([][]string, n)
	unitWords := make([][]string, n)
	svcDescWords := make([][]string, n)
	for i, svc := range st.Services {
		labelWords[i] = tokenize(svc.Label)
		unitWords[i] = tokenize(strings.TrimSuffix(svc.Unit, ".service"))
		svcDescWords[i] = tokenize(svc.Description)
	}

	svcMatched := make([]bool, n)
	total := 0

	for _, tok := range tokens {
		best := 0
		if matchWords(tok, nameWords) {
			best = 3
		} else if matchWords(tok, descWords) {
			best = 1
		}
		for i := range st.Services {
			m := false
			if matchWords(tok, labelWords[i]) {
				if best < 3 {
					best = 3
				}
				m = true
			}
			if matchWords(tok, unitWords[i]) {
				if best < 2 {
					best = 2
				}
				m = true
			}
			if matchWords(tok, svcDescWords[i]) {
				if best < 1 {
					best = 1
				}
				m = true
			}
			if m {
				svcMatched[i] = true
			}
		}
		if best == 0 {
			return 0, nil, false
		}
		total += best
	}

	return total, svcMatched, true
}

func matchWords(token string, words []string) bool {
	for _, w := range words {
		if strings.HasPrefix(w, token) {
			return true
		}
	}
	return false
}

func queryTokens(q string) ([]string, bool) {
	if strings.TrimSpace(q) == "" {
		return nil, true
	}
	raw := tokenize(q)
	if len(raw) <= 1 {
		return raw, false
	}
	out := make([]string, 0, len(raw))
	for _, tok := range raw {
		if !slices.Contains(out, tok) {
			out = append(out, tok)
		}
	}
	return out, false
}

// tokenize lowercases, ASCII-folds, and splits s on spaces and punctuation.
// Any resulting word of four or more characters loses a single trailing "s".
func tokenize(s string) []string {
	if s == "" {
		return nil
	}
	var words []string
	var cur strings.Builder

	flush := func() {
		if cur.Len() == 0 {
			return
		}
		w := cur.String()
		cur.Reset()
		if utf8.RuneCountInString(w) >= 4 && strings.HasSuffix(w, "s") {
			w = w[:len(w)-1]
		}
		words = append(words, w)
	}

	for _, r := range s {
		if unicode.Is(unicode.Mn, r) {
			// Skip combining diacritical marks so NFD text folds like NFC.
			continue
		}
		if folded, ok := foldLatin(unicode.ToLower(r)); ok {
			cur.WriteString(folded)
			continue
		}
		lr := unicode.ToLower(r)
		if (lr >= 'a' && lr <= 'z') || (lr >= '0' && lr <= '9') || unicode.IsLetter(lr) || unicode.IsDigit(lr) {
			cur.WriteRune(lr)
			continue
		}
		flush()
	}
	flush()
	return words
}

// foldLatin maps lowercase Latin-1 Supplement and Latin Extended-A letters
// with diacritics or ligatures to plain ASCII.
func foldLatin(r rune) (string, bool) {
	switch r {
	case 'à', 'á', 'â', 'ã', 'ä', 'å', 'ā', 'ă', 'ą':
		return "a", true
	case 'æ':
		return "ae", true
	case 'ç', 'ć', 'ĉ', 'ċ', 'č':
		return "c", true
	case 'ď', 'đ', 'ð':
		return "d", true
	case 'è', 'é', 'ê', 'ë', 'ē', 'ĕ', 'ė', 'ę', 'ě':
		return "e", true
	case 'ĝ', 'ğ', 'ġ', 'ģ':
		return "g", true
	case 'ĥ', 'ħ':
		return "h", true
	case 'ì', 'í', 'î', 'ï', 'ĩ', 'ī', 'ĭ', 'į', 'ı':
		return "i", true
	case 'ĳ':
		return "ij", true
	case 'ĵ':
		return "j", true
	case 'ķ':
		return "k", true
	case 'ĺ', 'ļ', 'ľ', 'ŀ', 'ł':
		return "l", true
	case 'ñ', 'ń', 'ņ', 'ň', 'ŉ':
		return "n", true
	case 'ò', 'ó', 'ô', 'õ', 'ö', 'ø', 'ō', 'ŏ', 'ő':
		return "o", true
	case 'œ':
		return "oe", true
	case 'ŕ', 'ŗ', 'ř':
		return "r", true
	case 'ś', 'ŝ', 'ş', 'š':
		return "s", true
	case 'ß':
		return "ss", true
	case 'ţ', 'ť', 'ŧ':
		return "t", true
	case 'þ':
		return "th", true
	case 'ù', 'ú', 'û', 'ü', 'ũ', 'ū', 'ŭ', 'ů', 'ű', 'ų':
		return "u", true
	case 'ŵ':
		return "w", true
	case 'ý', 'ÿ', 'ŷ':
		return "y", true
	case 'ź', 'ż', 'ž':
		return "z", true
	default:
		return "", false
	}
}
