package main

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	// maxDescription caps an asset's description, in characters.
	maxDescription = 300
	maxTags        = 50
	maxTagLength   = 100
	maxLinks       = 100
	// maxFrontmatterKeys caps the keys of one page's frontmatter, nested ones included, so one odd page cannot push a run past Marmot's metadata limit.
	maxFrontmatterKeys = 200
)

// page is one Markdown file split into what the catalog shows.
type page struct {
	frontmatter map[string]any
	// body is everything after the frontmatter.
	body        string
	description string
	tags        []string
	// links are the pages the body links to with [[wiki links]], as written, without any #heading or |alias.
	links []string
}

// pageName is the name SilverBullet shows for a file: its path without .md.
func pageName(p string) string {
	return strings.TrimSuffix(p, ".md")
}

// folderOf is the folder a page sits in, or "" at the top of the space.
func folderOf(p string) string {
	if dir := path.Dir(p); dir != "." {
		return dir
	}
	return ""
}

// internalPages are configuration pages: they hold Space Lua settings and often API keys for plugs, so they are never catalogued or written.
var internalPages = []string{"CONFIG.md", "SETTINGS.md", "PLUGS.md", "SECRETS.md"}

// pathProblem says why the plugin leaves a path alone, or "" for a page it catalogues and may write. Discovery and the tools share it, so a tool can never write a file discovery would skip.
func pathProblem(p string) string {
	switch {
	case p == "" || !utf8.ValidString(p):
		return "is empty or not UTF-8"
	case !strings.HasSuffix(p, ".md") || p == ".md":
		return "is not a Markdown page ending in .md"
	case strings.HasPrefix(p, "/") || strings.Contains(p, `\`):
		return "must be relative to the space, with forward slashes"
	case strings.ContainsFunc(p, unicode.IsControl):
		return "has control characters"
	}
	segments := strings.Split(p, "/")
	for _, s := range segments {
		if s == "" || s == "." || s == ".." {
			return "has an empty, . or .. part"
		}
		if strings.HasPrefix(s, ".") {
			return "is a hidden file or folder"
		}
	}
	switch segments[0] {
	case "_plug", "Library":
		return "is inside SilverBullet's " + segments[0] + " folder, which holds plugs and libraries rather than notes"
	}
	if slices.Contains(internalPages, p) {
		return "is a SilverBullet configuration page"
	}
	return ""
}

// parsePage splits a page into frontmatter and body and finds its description, tags and links. A frontmatter block that is not valid YAML is kept as body, as SilverBullet itself shows it.
func parsePage(content string) *page {
	content = strings.TrimPrefix(content, "\ufeff")
	content = strings.ReplaceAll(content, "\r\n", "\n")
	pg := &page{body: content}

	if rest, ok := strings.CutPrefix(content, "---\n"); ok {
		if end, after := frontmatterEnd(rest); end >= 0 {
			var fm map[string]any
			if err := yaml.Unmarshal([]byte(rest[:end]), &fm); err == nil {
				pg.frontmatter = fm
				pg.body = rest[after:]
			}
		}
	}
	if countKeys(pg.frontmatter, 0) > maxFrontmatterKeys {
		pg.frontmatter = map[string]any{"_note": fmt.Sprintf("left out: more than %d keys", maxFrontmatterKeys)}
	}

	prose := stripCode(pg.body)
	if d, ok := pg.frontmatter["description"].(string); ok && strings.TrimSpace(d) != "" {
		pg.description = capRunes(strings.Join(strings.Fields(d), " "), maxDescription)
	} else {
		pg.description = capRunes(firstParagraph(prose), maxDescription)
	}
	pg.tags = collectTags(pg.frontmatter["tags"], prose)
	pg.links = collectLinks(prose)
	return pg
}

// frontmatterEnd returns where the closing --- starts in s and where the body after it starts, or -1.
func frontmatterEnd(s string) (int, int) {
	pos := 0
	for {
		line, _, found := strings.Cut(s[pos:], "\n")
		if t := strings.TrimRight(line, " \t"); t == "---" || t == "..." {
			if !found {
				return pos, len(s)
			}
			return pos, pos + len(line) + 1
		}
		if !found {
			return -1, -1
		}
		pos += len(line) + 1
	}
}

func countKeys(v any, depth int) int {
	if depth > 16 {
		return maxFrontmatterKeys + 1
	}
	n := 0
	switch t := v.(type) {
	case map[string]any:
		for _, child := range t {
			n += 1 + countKeys(child, depth+1)
		}
	case []any:
		for _, child := range t {
			n += countKeys(child, depth+1)
		}
	}
	return n
}

var (
	fencedBlock = regexp.MustCompile("(?ms)^[ \t]*(```|~~~).*?^[ \t]*(```|~~~)[ \t]*$")
	inlineCode  = regexp.MustCompile("`[^`\n]*`")
	// hashtag follows SilverBullet's tag syntax: # then letters, digits, _, -, / or :, at the start of a line or after a space or bracket. Headings ("# Title") never match, since they need a space after the #.
	hashtag     = regexp.MustCompile(`(?:^|[\s(\[])#([\p{L}\p{N}_/:-]+)`)
	bracketTag  = regexp.MustCompile(`(?:^|[\s(\[])#\[\[([^\]\n]+)\]\]`)
	wikiLink    = regexp.MustCompile(`\[\[([^\]\n]+)\]\]`)
	heading     = regexp.MustCompile(`^#{1,6}\s`)
	markdownURL = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	emphasis    = regexp.MustCompile("(\\*\\*|__|\\*|`)")
)

// stripCode blanks fenced and inline code, where a # or [[ is not a tag or link.
func stripCode(s string) string {
	s = fencedBlock.ReplaceAllString(s, "")
	return inlineCode.ReplaceAllString(s, "")
}

// firstParagraph is the first run of prose lines, skipping headings, lists, quotes, tables and lines of nothing but tags.
func firstParagraph(body string) string {
	var para []string
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		if len(para) == 0 && (heading.MatchString(t) || strings.HasPrefix(t, "|") || strings.HasPrefix(t, ">") ||
			strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "<") || onlyTags(t)) {
			continue
		}
		para = append(para, t)
	}
	text := strings.Join(para, " ")
	text = markdownURL.ReplaceAllString(text, "$1")
	text = wikiLink.ReplaceAllStringFunc(text, func(m string) string {
		inner := m[2 : len(m)-2]
		if _, alias, ok := strings.Cut(inner, "|"); ok {
			return alias
		}
		return inner
	})
	text = emphasis.ReplaceAllString(text, "")
	return strings.Join(strings.Fields(text), " ")
}

func onlyTags(line string) bool {
	for _, f := range strings.Fields(line) {
		if !strings.HasPrefix(f, "#") || len(f) < 2 {
			return false
		}
	}
	return true
}

// collectTags merges the frontmatter tags, a list or a string separated by commas or spaces, with the #hashtags in the body, lower-cased and without duplicates.
func collectTags(fm any, prose string) []string {
	var raw []string
	switch t := fm.(type) {
	case string:
		raw = strings.FieldsFunc(t, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	case []any:
		for _, v := range t {
			if s, ok := v.(string); ok {
				raw = append(raw, s)
			}
		}
	}
	for _, m := range bracketTag.FindAllStringSubmatch(prose, -1) {
		raw = append(raw, m[1])
	}
	for _, m := range hashtag.FindAllStringSubmatch(prose, -1) {
		raw = append(raw, m[1])
	}

	var tags []string
	for _, tag := range raw {
		tag = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(tag), "#")))
		tag = strings.TrimRight(tag, ":/-")
		if tag == "" || utf8.RuneCountInString(tag) > maxTagLength || isNumber(tag) || slices.Contains(tags, tag) {
			continue
		}
		tags = append(tags, tag)
		if len(tags) == maxTags {
			break
		}
	}
	return tags
}

func isNumber(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return !unicode.IsDigit(r) }) < 0
}

// collectLinks returns the pages [[wiki links]] name, without a #heading, @position or |alias, in order and without duplicates.
func collectLinks(prose string) []string {
	var links []string
	for _, m := range wikiLink.FindAllStringSubmatchIndex(prose, -1) {
		// #[[tag]] is a tag, not a link.
		if m[0] > 0 && prose[m[0]-1] == '#' {
			continue
		}
		target := prose[m[2]:m[3]]
		target, _, _ = strings.Cut(target, "|")
		target, _, _ = strings.Cut(target, "#")
		target, _, _ = strings.Cut(target, "@")
		target = strings.TrimSpace(target)
		if target == "" || slices.Contains(links, target) {
			continue
		}
		links = append(links, target)
		if len(links) == maxLinks {
			break
		}
	}
	return links
}

// capRunes cuts s to n characters, ending in an ellipsis when it cuts.
func capRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// capBytes cuts s to at most n bytes on a character boundary.
func capBytes(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n], true
}
