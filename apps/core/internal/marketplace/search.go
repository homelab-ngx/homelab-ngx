package marketplace

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"homelab-ngx.com/core/internal/httpx"
	"homelab-ngx.com/core/internal/source"
	"homelab-ngx.com/core/internal/stacks"
)

// MaxSearchQuery bounds the search query parameter in bytes.
const MaxSearchQuery = 100

// readableManifestVersion reports whether this daemon can read a stack
// manifest with the given "major.minor" version string. Within major 1 the
// daemon reads every field it knows and ignores unknown fields; another major
// is refused.
func readableManifestVersion(version string) bool {
	maj, _, ok := ParseMajorMinor(version)
	return ok && maj == stacks.ManifestMajor
}

// searchIndexes runs search over already-parsed indexes in marketplace order,
// deduplicating stacks that name one repo, listing every service with a
// description as its own app entry, and counting the stacks installed from
// each repo.
func searchIndexes(indexes []Index, installed source.Counts, query string) ([]MarketplaceSearchApp, error) {
	if len(query) > MaxSearchQuery {
		return nil, httpx.BadRequest("invalid_query", "query is longer than %d bytes", MaxSearchQuery)
	}
	tokens, empty := queryTokens(query)
	if !empty && len(tokens) == 0 {
		return []MarketplaceSearchApp{}, nil
	}

	type hit struct {
		score int
		lower string
		app   MarketplaceSearchApp
	}

	seen := make(map[string]struct{})
	hits := make([]hit, 0)

	for _, idx := range indexes {
		for _, st := range idx.Stacks {
			src, err := source.Parse(st.Source)
			if err != nil {
				continue
			}
			if _, dup := seen[src.Key()]; dup {
				continue
			}
			seen[src.Key()] = struct{}{}

			apps := make([]IndexService, 0, len(st.Services))
			for _, svc := range st.Services {
				if strings.TrimSpace(svc.Description) != "" {
					apps = append(apps, svc)
				}
			}
			if len(apps) == 0 {
				continue
			}

			parts := src.Parts()
			readable := readableManifestVersion(st.Version)
			count := installed.Of(src)

			var stackNameWords, stackDescWords []string
			if !empty {
				stackNameWords = tokenize(st.Name)
				if len(apps) == 1 {
					stackDescWords = tokenize(st.Description)
				}
			}

			for _, svc := range apps {
				label := svc.Label
				if label == "" {
					label = strings.TrimSuffix(svc.Unit, ".service")
				}

				score := 0
				if !empty {
					var ok bool
					score, ok = scoreApp(label, svc.Unit, svc.Description, stackNameWords, stackDescWords, tokens)
					if !ok {
						continue
					}
				}

				res := MarketplaceSearchApp{
					Unit:        svc.Unit,
					Label:       label,
					Description: svc.Description,
					Upstream:    svc.Upstream,
					Icon:        svc.Icon,
					Source:      st.Source,
					SourceParts: parts,
					Stack:       st.Name,
					StackApps:   len(apps),
					Version:     st.Version,
					Readable:    readable,
					Installed:   count,
				}
				hits = append(hits, hit{
					score: score,
					lower: strings.ToLower(label),
					app:   res,
				})
			}
		}
	}

	slices.SortFunc(hits, func(a, b hit) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := cmp.Compare(a.lower, b.lower); c != 0 {
			return c
		}
		if c := cmp.Compare(a.app.Label, b.app.Label); c != 0 {
			return c
		}
		if c := cmp.Compare(a.app.Stack, b.app.Stack); c != 0 {
			return c
		}
		if c := cmp.Compare(a.app.Source, b.app.Source); c != 0 {
			return c
		}
		return cmp.Compare(a.app.Unit, b.app.Unit)
	})

	out := make([]MarketplaceSearchApp, len(hits))
	for i, h := range hits {
		out[i] = h.app
	}
	return out, nil
}

// scoreApp evaluates all query tokens against one app using AND semantics
// across four tiers:
//   - 4: app label
//   - 3: app unit (without ".service")
//   - 2: stack name
//   - 1: app description (and stack description for single-app stacks)
func scoreApp(label, unit, desc string, stackNameWords, stackDescWords, tokens []string) (int, bool) {
	labelWords := tokenize(label)
	unitWords := tokenize(strings.TrimSuffix(unit, ".service"))
	descWords := tokenize(desc)

	total := 0
	for _, tok := range tokens {
		best := 0
		switch {
		case matchWords(tok, labelWords):
			best = 4
		case matchWords(tok, unitWords):
			best = 3
		case matchWords(tok, stackNameWords):
			best = 2
		case matchWords(tok, descWords) || matchWords(tok, stackDescWords):
			best = 1
		}
		if best == 0 {
			return 0, false
		}
		total += best
	}
	return total, true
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
