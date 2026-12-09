package quantum

import "strings"

// urlRestoreBounded is URLRestore with the decompression-amplification bound. Each token
// (e.g. "§gh-api-user§") expands to its URL prefix ("https://api.github.com/users/"); the
// resulting length is computed BEFORE each ReplaceAll allocation (occurrences x the per-token
// delta) and the whole decode is refused the moment it would exceed budget, so a frame packed
// with the highest-ratio token cannot drive an unbounded allocation one pass at a time.
func urlRestoreBounded(input []byte, budget uint64) ([]byte, error) {
	cur := input
	// Same reverse order as URLRestore: common patterns first, then GitHub patterns.
	ordered := make([]urlPattern, 0, len(commonPatterns)+len(githubPatterns))
	for i := len(commonPatterns) - 1; i >= 0; i-- {
		ordered = append(ordered, commonPatterns[i])
	}
	for i := len(githubPatterns) - 1; i >= 0; i-- {
		ordered = append(ordered, githubPatterns[i])
	}
	for _, p := range ordered {
		delta := len(p.prefix) - len(p.template)
		if delta > 0 {
			n := strings.Count(string(cur), p.template)
			produced := uint64(len(cur)) + uint64(n)*uint64(delta)
			if produced > budget {
				return nil, transformAmplificationErr("URL restore", produced, budget)
			}
		}
		cur = []byte(strings.ReplaceAll(string(cur), p.template, p.prefix))
	}
	return cur, nil
}

// urlPattern maps a template token to the URL prefix it replaces.
type urlPattern struct {
	template string
	prefix   string
}

// GitHub-specific URL deduplication patterns (applied in order during deduplication).
var githubPatterns = []urlPattern{
	{"\u00A7gh-api-user\u00A7", "https://api.github.com/users/"},
	{"\u00A7gh-api-repo\u00A7", "https://api.github.com/repos/"},
	{"\u00A7gh-api-org\u00A7", "https://api.github.com/orgs/"},
	{"\u00A7gh-avatar\u00A7", "https://avatars.githubusercontent.com/"},
	{"\u00A7gh-raw\u00A7", "https://raw.githubusercontent.com/"},
	{"\u00A7gh-gist\u00A7", "https://gist.github.com/"},
	{"\u00A7gh-api\u00A7", "https://api.github.com/"},
	{"\u00A7gh-repo\u00A7", "https://github.com/"},
	{"\u00A7gh-codeload\u00A7", "https://codeload.github.com/"},
	{"\u00A7gh-pages\u00A7", ".github.io/"},
	{"\u00A7gh-objects\u00A7", "https://github.githubassets.com/"},
	{"\u00A7gh-cloud\u00A7", "https://cloud.githubusercontent.com/"},
	{"\u00A7gh-uploads\u00A7", "https://uploads.github.com/"},
	{"\u00A7gh-education\u00A7", "https://education.github.com/"},
	{"\u00A7gh-docs\u00A7", "https://docs.github.com/"},
	{"\u00A7gh-community\u00A7", "https://github.community/"},
	{"\u00A7gh-marketplace\u00A7", "https://github.com/marketplace/"},
}

// Common URL deduplication patterns.
var commonPatterns = []urlPattern{
	{"\u00A7https\u00A7", "https://"},
	{"\u00A7http\u00A7", "http://"},
	{"\u00A7www\u00A7", "www."},
	{"\u00A7mailto\u00A7", "mailto:"},
}

// URLDeduplicate replaces URL prefixes with short template tokens.
func URLDeduplicate(text string) string {
	result := text

	for _, p := range githubPatterns {
		result = strings.ReplaceAll(result, p.prefix, p.template)
	}

	for _, p := range commonPatterns {
		result = strings.ReplaceAll(result, p.prefix, p.template)
	}

	return result
}

// URLRestore restores template tokens back to URL prefixes.
// Patterns are restored in REVERSE order to ensure correct reconstruction.
func URLRestore(text string) string {
	result := text

	// Restore common patterns in reverse order
	for i := len(commonPatterns) - 1; i >= 0; i-- {
		p := commonPatterns[i]
		result = strings.ReplaceAll(result, p.template, p.prefix)
	}

	// Restore GitHub patterns in reverse order
	for i := len(githubPatterns) - 1; i >= 0; i-- {
		p := githubPatterns[i]
		result = strings.ReplaceAll(result, p.template, p.prefix)
	}

	return result
}
