package client

import (
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/util"
)

var (
	htmlPreCode   = regexp.MustCompile(`(?s)^<pre><code(?: class="language-([\w-]+)")?>(.*)</code></pre>$`)
	htmlCode      = regexp.MustCompile(`(?s)^<code>(.*)</code>$`)
	htmlLink      = regexp.MustCompile(`^<a href="([^"<>\s]+)">([^<>]*)</a>`)
	htmlTagName   = regexp.MustCompile(`^</?([A-Za-z][A-Za-z0-9-]*)`)
	htmlBlankLine = regexp.MustCompile(`\n[ \t\r]*\n`)
	markdownFence = regexp.MustCompile("(?s)^```+([^\n`]*)\n(.*?)\n?[ \t]*```+$")
)

type htmlList struct {
	ordered   bool
	items     int
	itemStart int // where the open item's content starts; -1 when none is open
}

func (l htmlList) marker() string {
	if l.ordered {
		return strconv.Itoa(l.items) + ". "
	}
	return "- "
}

// htmlItemWriter writes one HTML list item as the Markdown CodeRabbit's other
// findings use. It records what the HTML says alongside, and the caller checks
// that the Markdown reads the same, so it need not foresee every way in which
// joined text could turn into Markdown syntax.
type htmlItemWriter struct {
	out       strings.Builder
	says      meaningBuilder
	lists     []htmlList
	converted bool // some HTML became Markdown syntax
	kept      bool // an unknown tag stays as it is, so Markdown inside it may not be read
	innerDone bool // nothing was written since an inner list ended
	trimNext  bool // whitespace after a list tag is layout
}

func (w *htmlItemWriter) write(text string) {
	if text != "" {
		w.innerDone = false
		w.out.WriteString(text)
	}
}

// indent is the content column of the open item.
func (w *htmlItemWriter) indent() string {
	width := 0
	for _, list := range w.lists {
		width += len(list.marker())
	}
	return strings.Repeat(" ", width)
}

func (w *htmlItemWriter) openItem() *htmlList {
	if len(w.lists) == 0 || w.lists[len(w.lists)-1].itemStart < 0 {
		return nil
	}
	return &w.lists[len(w.lists)-1]
}

func (w *htmlItemWriter) paragraph() {
	w.write("\n\n")
	w.says.paragraph()
}

// unwrapHTMLItem returns the Markdown and what the HTML says. It reports false
// for a shape it does not support.
func (o *detailOutline) unwrapHTMLItem() (string, []part, bool) {
	w := &htmlItemWriter{}
	from := 0
	for _, span := range o.spans {
		if span.start < from {
			continue // part of a link already written
		}
		source := string(o.source[span.start:span.stop])
		name := ""
		if span.kind == spanTag {
			if match := htmlTagName.FindStringSubmatch(source); match != nil {
				name = strings.ToLower(match[1])
			}
		}
		list := name == "ol" || name == "ul" || name == "li"
		if !w.prose(string(o.source[from:span.start]), list) {
			return "", nil, false
		}
		w.trimNext = list
		from = span.stop
		ok := true
		switch {
		case span.kind == spanCode:
			w.markdownCode(source)
		case span.kind == spanLiteral:
			ok = w.htmlCode(source)
		case name == "a":
			if match := htmlLink.FindStringSubmatch(string(o.source[span.start:])); match != nil {
				w.link(match[1], match[2])
				from = span.start + len(match[0])
			} else {
				w.keep(source)
			}
		default:
			ok = w.tag(name, source)
		}
		if !ok || w.out.Len() > 4*maxCompactDetail {
			return "", nil, false
		}
	}
	if !w.prose(string(o.source[from:]), false) || w.kept && w.converted {
		return "", nil, false
	}
	w.says.trimText()
	return w.out.String(), w.says.parts, true
}

// prose writes HTML text. Entities for Markdown punctuation stay entities, and
// a literal pair of backslashes is escaped.
func (w *htmlItemWriter) prose(text string, beforeList bool) bool {
	if w.trimNext {
		text = strings.TrimLeft(text, " \t\r\n")
	}
	if beforeList {
		text = strings.TrimRight(text, " \t\r\n")
	}
	if text == "" {
		return true
	}
	if len(w.lists) > 0 && strings.Contains(strings.TrimSpace(text), "\n") {
		return false // the lines after the first would leave the list item
	}
	for i, paragraph := range htmlBlankLine.Split(text, -1) {
		if i > 0 {
			w.says.paragraph()
		}
		w.says.text(html.UnescapeString(paragraph))
	}
	text = strings.ReplaceAll(text, `\\`, `\\\\`)
	w.write(htmlEntity.ReplaceAllStringFunc(text, func(entity string) string {
		if decoded := html.UnescapeString(entity); !strings.ContainsAny(decoded, "\\`*_{}[]<>()#+-.!|&:~=\" \r\n\t") {
			return decoded
		}
		return entity
	}))
	return true
}

func (w *htmlItemWriter) markdownCode(source string) {
	if fence := markdownFence.FindStringSubmatch(source); fence != nil {
		w.says.structure("block", fence[1]+"\n"+fence[2])
	} else {
		w.says.inline("code", codeText(source))
	}
	w.write(source)
}

func (w *htmlItemWriter) htmlCode(source string) bool {
	if match := htmlPreCode.FindStringSubmatch(source); match != nil {
		w.converted = true
		body, indent := strings.TrimSuffix(html.UnescapeString(match[2]), "\n"), ""
		if strings.Contains(body, "\r") {
			return false
		}
		item := w.openItem()
		if item != nil {
			indent = w.indent()
		}
		if strings.Count(body, "\n")*len(indent) > maxCompactDetail {
			return false
		}
		if item == nil || item.itemStart != w.out.Len() {
			w.write("\n\n" + indent)
		}
		fence := codeDelimiter(body, 3)
		w.write(fence + match[1] + "\n" + indent + strings.ReplaceAll(body, "\n", "\n"+indent) + "\n" + indent + fence + "\n\n")
		w.says.structure("block", match[1]+"\n"+body)
		return true
	}
	match := htmlCode.FindStringSubmatch(source)
	if match == nil {
		return false
	}
	w.converted = true
	body := html.UnescapeString(match[1])
	if body == "" {
		return true
	}
	w.says.inline("code", body)
	fence := codeDelimiter(body, 1)
	if strings.HasPrefix(body, "`") || strings.HasSuffix(body, "`") ||
		strings.HasPrefix(body, " ") && strings.HasSuffix(body, " ") && strings.Trim(body, " ") != "" {
		body = " " + body + " "
	}
	w.write(fence + body + fence)
	return true
}

func (w *htmlItemWriter) link(href, label string) {
	w.converted = true
	label = strings.Join(strings.Fields(html.UnescapeString(label)), " ")
	href = html.UnescapeString(href)
	u, err := url.Parse(href)
	// Do not create active links from malformed or unsupported schemes.
	if err != nil || u.Scheme != "" && u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "mailto" {
		label += " (" + strings.Join(strings.Fields(href), " ") + ")"
		w.says.text(label)
		w.write(linkTextEscaper.Replace(label))
		return
	}
	target := strings.ReplaceAll(u.String(), " ", "%20")
	w.says.inline("link", linkValue(target, ""))
	w.says.text(label)
	w.says.inline("/link", linkValue(target, ""))
	w.write("[" + linkTextEscaper.Replace(label) + "](" + linkDestEscaper.Replace(target) + ")")
}

func (w *htmlItemWriter) keep(source string) {
	w.kept = true
	w.says.inline("tag", source)
	w.write(source)
}

func (w *htmlItemWriter) tag(name, source string) bool {
	closing := strings.HasPrefix(source, "</")
	plain := source == "<"+name+">" || source == "</"+name+">"
	switch name {
	case "pre":
		// An unfinished block: its tag stays, and the text after it is kept.
		w.says.inline("tag", source)
		w.write(source)
		return !closing
	case "code":
		if closing {
			return false
		}
		if !plain {
			w.says.inline("tag", source)
			w.write(source)
			return true
		}
		// A finding cut short inside inline code.
		w.converted = true
		w.says.text("`")
		w.write("`")
		return true
	case "ol", "ul", "li", "div", "details", "summary", "hr", "strong", "em":
		if !plain {
			return false
		}
	default:
		w.keep(source)
		return true
	}
	switch name {
	case "ol", "ul":
		w.converted = true
		return w.list(name == "ol", closing)
	case "li":
		return w.item(closing)
	case "strong", "em":
		w.converted = true
		kind, delimiter := name, "**"
		if name == "em" {
			delimiter = "_"
		}
		if closing {
			kind = "/" + name
		}
		w.says.inline(kind, "")
		w.write(delimiter)
	case "div":
		if item := w.openItem(); item != nil && !closing {
			w.says.paragraph()
			// The first paragraph starts at the marker; later ones continue
			// under the item's content.
			if w.out.Len() != item.itemStart {
				w.write("\n\n" + w.indent())
			}
			return true
		}
		w.paragraph()
	case "hr":
		w.converted = true
		w.paragraph()
	default:
		w.paragraph()
	}
	return true
}

func (w *htmlItemWriter) list(ordered, closing bool) bool {
	const maxDepth = 64
	if !closing {
		if len(w.lists) == maxDepth {
			return false
		}
		w.lists = append(w.lists, htmlList{ordered: ordered, itemStart: -1})
		w.says.structure("list", listValue(ordered, 1))
		if len(w.lists) > 1 {
			w.write("\n")
		} else {
			w.write("\n\n")
		}
		return true
	}
	if len(w.lists) == 0 {
		return false
	}
	w.lists = w.lists[:len(w.lists)-1]
	w.says.structure("/list", listValue(ordered, 1))
	if len(w.lists) == 0 {
		w.write("\n\n")
	} else {
		w.innerDone = true
	}
	return true
}

func (w *htmlItemWriter) item(closing bool) bool {
	if len(w.lists) == 0 { // the wrapper around the whole finding
		w.paragraph()
		return true
	}
	list := &w.lists[len(w.lists)-1]
	if closing {
		w.says.structure("/item", "")
		list.itemStart = -1
		if !w.innerDone {
			w.write("\n")
		}
		return true
	}
	w.says.structure("item", "")
	for _, outer := range w.lists[:len(w.lists)-1] {
		w.write(strings.Repeat(" ", len(outer.marker())))
	}
	list.items++
	w.write(list.marker())
	list.itemStart = w.out.Len()
	return true
}

// Escape the literal text and destination independently, after HTML decoding.
// Escaped ampersands prevent Markdown from decoding a second entity.
var linkTextEscaper = strings.NewReplacer(
	"\\", "\\\\", "[", "\\[", "]", "\\]", "`", "\\`",
	"*", "\\*", "_", "\\_", "<", "\\<", ">", "\\>", "&", "\\&", "!", "\\!",
)
var linkDestEscaper = strings.NewReplacer(
	"\\", "\\\\", "(", "\\(", ")", "\\)", "<", "\\<", ">", "\\>", "&", "\\&",
)

func linkValue(destination, title string) string {
	return strconv.Quote(string(util.URLEscape([]byte(destination), false))) + " " + strconv.Quote(title)
}

// codeText is the value of a complete Markdown code span.
func codeText(source string) string {
	o := outlineDetail(source, false)
	value := source
	_ = ast.Walk(o.doc, func(node ast.Node, _ bool) (ast.WalkStatus, error) {
		if span, ok := node.(*ast.CodeSpan); ok {
			value = codeSpanText(span, o.source)
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return value
}

// codeDelimiter chooses a fence longer than any run in body, in one scan.
func codeDelimiter(body string, minimum int) string {
	longest, run := 0, 0
	for i := 0; i < len(body); i++ {
		if body[i] == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return strings.Repeat("`", max(minimum, longest+1))
}
