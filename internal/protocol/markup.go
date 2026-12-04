package protocol

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const (
	markupOpen     = "\ue200"
	markupClose    = "\ue201"
	markupFieldSep = "\ue202"
	markupItemSep  = "\ue203"
)

var (
	markupBlockPattern    = regexp.MustCompile("(?s)" + markupOpen + "(.*?)" + markupClose)
	markupLonePUAPattern  = regexp.MustCompile("[" + markupOpen + markupClose + markupFieldSep + markupItemSep + "]")
	markupQuotedPattern   = regexp.MustCompile(`"([^"]+)"`)
	markupTextTagPattern  = regexp.MustCompile(`(?i)</?Text(?:\s[^>]*)?>`)
	markupLineBreakTag    = regexp.MustCompile(`(?i)<(?:LineBreak|br)(?:\s[^>]*)?/?>`)
	markupWrapperTag      = regexp.MustCompile(`(?i)</?(?:Paragraph|List|OrderedList|UnorderedList|ListItem|Item)(?:\s[^>]*)?>`)
	markupTrailingPartial = regexp.MustCompile(`(?i)<(?:/?(?:[a-z]{0,16}))?$`)
	markupRichTextTags    = []struct {
		pattern     *regexp.Regexp
		replacement string
	}{
		{regexp.MustCompile(`(?is)<Bold(?:\s[^>]*)?>(.*?)</Bold>`), `**$1**`},
		{regexp.MustCompile(`(?is)<Strong(?:\s[^>]*)?>(.*?)</Strong>`), `**$1**`},
		{regexp.MustCompile(`(?is)<Italic(?:\s[^>]*)?>(.*?)</Italic>`), `*$1*`},
		{regexp.MustCompile(`(?is)<Emphasis(?:\s[^>]*)?>(.*?)</Emphasis>`), `*$1*`},
		{regexp.MustCompile(`(?is)<Code(?:\s[^>]*)?>(.*?)</Code>`), "`$1`"},
		{regexp.MustCompile(`(?is)<Strikethrough(?:\s[^>]*)?>(.*?)</Strikethrough>`), `~~$1~~`},
	}
)

type markupReference struct {
	URL   string
	Title string
	Items []struct {
		URL   string
		Title string
	}
}

// MarkupSanitizer strips/converts ChatGPT Web PUA markers (\ue200..\ue203)
// and XML rich-text wrappers safely across streaming SSE frames.
type MarkupSanitizer struct {
	references  map[string]markupReference
	citeNumbers map[string]int
	citeCounter int
}

func NewMarkupSanitizer() *MarkupSanitizer {
	return &MarkupSanitizer{
		references:  map[string]markupReference{},
		citeNumbers: map[string]int{},
	}
}

// CollectReferences recursively scans SSE JSON nodes for matched_text -> citation URL metadata.
func (s *MarkupSanitizer) CollectReferences(node any) {
	if s == nil || node == nil {
		return
	}
	switch value := node.(type) {
	case map[string]any:
		if matched, ok := value["matched_text"].(string); ok && strings.Contains(matched, markupOpen) {
			if _, exists := s.references[matched]; !exists {
				ref := markupReference{
					URL:   strings.TrimSpace(fmtString(value["url"])),
					Title: strings.TrimSpace(fmtString(value["title"])),
				}
				if rawItems, ok := value["items"].([]any); ok {
					for _, rawItem := range rawItems {
						itemMap, ok := rawItem.(map[string]any)
						if !ok {
							continue
						}
						link := strings.TrimSpace(fmtString(itemMap["url"]))
						title := strings.TrimSpace(fmtString(itemMap["title"]))
						if link != "" {
							ref.Items = append(ref.Items, struct {
								URL   string
								Title string
							}{URL: link, Title: title})
						}
					}
				}
				s.references[matched] = ref
			}
		}
		for _, child := range value {
			s.CollectReferences(child)
		}
	case []any:
		for _, child := range value {
			s.CollectReferences(child)
		}
	}
}

// SplitStable returns the closed, safe-to-emit prefix of text; any trailing
// unclosed PUA marker or partial rich-text tag is held back until the next frame.
func SplitStable(text string) string {
	lastOpen := strings.LastIndex(text, markupOpen)
	lastClose := strings.LastIndex(text, markupClose)
	if lastOpen > lastClose {
		text = text[:lastOpen]
	}
	if loc := markupTrailingPartial.FindStringIndex(text); loc != nil {
		tail := text[loc[0]:]
		if looksLikeRichTextPrefix(tail) {
			return text[:loc[0]]
		}
	}
	return text
}

func looksLikeRichTextPrefix(tail string) bool {
	lower := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(tail, "<"), "/"))
	if lower == "" {
		return true
	}
	for _, tag := range []string{"text", "bold", "strong", "italic", "emphasis", "code", "strikethrough", "linebreak", "br", "paragraph", "list", "orderedlist", "unorderedlist", "listitem", "item"} {
		if strings.HasPrefix(tag, lower) {
			return true
		}
	}
	return false
}

// Sanitize transforms the stable prefix of text for streaming emission.
// Set flush=true at end of stream so any remaining text is cleaned and emitted.
func (s *MarkupSanitizer) Sanitize(text string, flush bool) string {
	if text == "" {
		return ""
	}
	stable := text
	if !flush {
		stable = SplitStable(text)
	}
	if stable == "" {
		return ""
	}
	if !strings.Contains(stable, markupOpen) {
		return renderRichTextTags(markupLonePUAPattern.ReplaceAllString(stable, ""))
	}
	replaced := markupBlockPattern.ReplaceAllStringFunc(stable, func(block string) string {
		inner := strings.TrimSuffix(strings.TrimPrefix(block, markupOpen), markupClose)
		switch {
		case strings.HasPrefix(inner, "entity"):
			return renderEntity(inner)
		case strings.HasPrefix(inner, "cite"+markupFieldSep):
			return s.renderCite(block)
		case strings.HasPrefix(inner, "url"+markupFieldSep):
			return renderURLBlock(inner)
		default:
			return ""
		}
	})
	if flush {
		replaced = unfinishedSearchAnnotationPattern.ReplaceAllString(replaced, "")
	}
	return renderRichTextTags(markupLonePUAPattern.ReplaceAllString(replaced, ""))
}

func renderURLBlock(inner string) string {
	parts := strings.Split(inner, markupFieldSep)
	if len(parts) < 2 {
		return ""
	}
	label := strings.TrimSpace(parts[1])
	link := ""
	if len(parts) > 2 {
		link = strings.TrimSpace(parts[2])
	}
	if label != "" && (strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://")) {
		return label + " (" + link + ")"
	}
	if label != "" {
		return label
	}
	return link
}

func renderEntity(inner string) string {
	body := strings.TrimPrefix(inner, "entity")
	var parsed any
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		matches := markupQuotedPattern.FindAllStringSubmatch(body, -1)
		values := make([]string, 0, len(matches))
		for _, m := range matches {
			if len(m) > 1 {
				values = append(values, m[1])
			}
		}
		if len(values) > 1 {
			return firstReadable(append(values[1:], values[0]))
		}
		return firstReadable(values)
	}
	switch value := parsed.(type) {
	case []any:
		values := make([]string, 0, len(value))
		for _, item := range value {
			values = append(values, fmtString(item))
		}
		if len(values) > 1 {
			return firstReadable(append(values[1:], values[0]))
		}
		return firstReadable(values)
	case map[string]any:
		return firstReadable([]string{
			fmtString(value["name"]),
			fmtString(value["title"]),
			fmtString(value["text"]),
			fmtString(value["label"]),
		})
	}
	return ""
}

func (s *MarkupSanitizer) renderCite(block string) string {
	if s == nil {
		return ""
	}
	info, ok := s.references[block]
	if !ok {
		return ""
	}
	link := ""
	for _, item := range info.Items {
		if item.URL != "" {
			link = item.URL
			break
		}
	}
	if link == "" {
		link = info.URL
	}
	if link == "" {
		return ""
	}
	num, exists := s.citeNumbers[block]
	if !exists {
		s.citeCounter++
		num = s.citeCounter
		s.citeNumbers[block] = num
	}
	return fmt.Sprintf("[[%d]](%s)", num, link)
}

func renderRichTextTags(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	out := text
	for _, rule := range markupRichTextTags {
		out = rule.pattern.ReplaceAllString(out, rule.replacement)
	}
	out = markupLineBreakTag.ReplaceAllString(out, "\n")
	out = markupTextTagPattern.ReplaceAllString(out, "")
	return markupWrapperTag.ReplaceAllString(out, "")
}

func firstReadable(values []string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func fmtString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
