package client

import (
	"bytes"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// maxCompactDetail bounds parsing work. GitHub caps a comment at 65,536
// characters, so a longer detail is unusual; it is shown in full instead.
const maxCompactDetail = 128 << 10

// maxCompactLinks bounds the one input goldmark reads in quadratic time: a run
// of unfinished "[text](" link openings.
const maxCompactLinks = 1024

// CompactFindingDetail drops only provider presentation that repeats or
// decorates the finding: CodeRabbit's agent-prompt block (a restatement of the
// same finding), HTML comments, icon markup and the HTML around a list-item
// finding. The finding prose is kept.
//
// A CommonMark parser decides what is a real comment or tag and what is
// literal code. Every result is parsed again and must still say the same as
// the original without its decoration; otherwise the original is returned.
func CompactFindingDetail(detail string) string {
	if len(detail) > maxCompactDetail || strings.Count(detail, "](") > maxCompactLinks {
		return detail
	}
	if strings.Count(detail, "\r") != strings.Count(detail, "\r\n") {
		return detail // the parser does not read a bare CR as a line end
	}
	item := htmlItemStart.MatchString(detail)
	original := outlineDetail(detail, item)
	removed, ok := original.decoration()
	if !ok {
		return detail
	}
	out, clean := detail, original
	if len(removed) > 0 {
		out = cutSpans(detail, original.inDetail(removed))
		clean = outlineDetail(out, item)
		if !slices.Equal(original.meaning(removed), clean.meaning(nil)) {
			return detail
		}
	}
	want := clean.meaning(nil)
	if item {
		if out, want, ok = clean.unwrapHTMLItem(); !ok {
			return detail
		}
	}
	out = tidyBlankLines(out)
	if out != detail && !slices.Equal(want, outlineDetail(out, false).meaning(nil)) {
		return detail
	}
	return out
}

const (
	promptStart = "<!-- ai-agent-prompt:start -->"
	promptEnd   = "<!-- ai-agent-prompt:end -->"
)

// htmlItemStart matches a finding CodeRabbit wrote as one HTML list item with a
// <div> per paragraph (FireController #236, 24 Dec 2026), after any leading
// decoration. Four columns of indentation would make it a code example.
var htmlItemStart = regexp.MustCompile(`(?s)^(?:(?:\s*\n)? {0,3}(?:` + promptStart + `.*?` + promptEnd +
	`|<!--.*?-->|<picture>.*?</picture>))*(?:\s*\n)? {0,3}<li><div>`)

// malformedTag is an opened tag with a quoted attribute that the parser did not
// accept as a tag, so what its quotes were meant to hold is unknown.
var malformedTag = regexp.MustCompile(`<[A-Za-z][A-Za-z0-9-]*[ \t][^<>\n]*=[ \t]*["']`)

type spanKind uint8

const (
	spanTag     spanKind = iota // one HTML tag or comment
	spanCode                    // a Markdown code span
	spanLiteral                 // an HTML element whose content is literal, through its closing tag
)

type sourceSpan struct {
	start, stop int
	kind        spanKind
}

// detailOutline is a parsed finding detail. spans holds the inline code and HTML
// in source order; text in Markdown code blocks and links never appears there.
type detailOutline struct {
	source   []byte
	offsets  []int  // where each source byte is in the detail; nil when they match
	lower    []byte // source with ASCII letters lowered, for closing tags
	doc      ast.Node
	spans    []sourceSpan
	unclosed bool // a literal element or a quoted attribute without its end
	missing  map[string]int
}

var outlineKey = parser.NewContextKey()

func outlineDetail(detail string, item bool) *detailOutline {
	o := &detailOutline{source: []byte(detail), missing: map[string]int{}}
	if !item && strings.Contains(detail, "\t") {
		o.source, o.offsets = expandPrefixTabs(detail)
	}
	o.lower = slices.Clone(o.source)
	for i, c := range o.lower {
		if c >= 'A' && c <= 'Z' {
			o.lower[i] = c + 'a' - 'A'
		}
	}
	pc := parser.NewContext()
	pc.Set(outlineKey, o)
	p := markdownDetailParser
	if item {
		p = htmlItemParser
	}
	o.doc = p.Parse(text.NewReader(o.source), parser.WithContext(pc))
	slices.SortFunc(o.spans, func(a, b sourceSpan) int { return a.start - b.start })
	return o
}

// linePrefix is the indentation and the quote and list markers of a line.
var linePrefix = regexp.MustCompile(`^(?:[ \t>]|(?:[-+*]|[0-9]{1,9}[.)])[ \t])*`)

// expandPrefixTabs writes the tabs in line prefixes as spaces. goldmark counts
// a tab after a list marker from the start of the marker's own container, not
// of the line, and can then miss code in a quoted list.
func expandPrefixTabs(detail string) ([]byte, []int) {
	out := make([]byte, 0, len(detail)+64)
	offsets := make([]int, 0, len(detail)+65)
	at := 0
	for line := range strings.SplitAfterSeq(detail, "\n") {
		column, prefix := 0, len(linePrefix.FindString(line))
		for i := range len(line) {
			width := 1
			if i < prefix && line[i] == '\t' {
				width = 4 - column%4
			}
			for range width {
				if i < prefix && line[i] == '\t' {
					out = append(out, ' ')
				} else {
					out = append(out, line[i])
				}
				offsets = append(offsets, at+i)
			}
			column += width
		}
		at += len(line)
	}
	return out, append(offsets, at)
}

// inDetail turns ranges of the parsed source into ranges of the detail.
func (o *detailOutline) inDetail(spans []sourceSpan) []sourceSpan {
	if o.offsets == nil {
		return spans
	}
	mapped := make([]sourceSpan, len(spans))
	for i, span := range spans {
		mapped[i] = sourceSpan{start: o.offsets[span.start], stop: o.offsets[span.stop]}
	}
	return mapped
}

// markdownDetailParser is CommonMark, except that the text of an HTML block is
// also read for inline tags, comments and code. A comment or <details> before
// Markdown would otherwise hide the code in the rest of its block.
var markdownDetailParser = parser.NewParser(
	parser.WithBlockParsers(append(slices.DeleteFunc(parser.DefaultBlockParsers(), func(v util.PrioritizedValue) bool {
		return v.Value == parser.NewHTMLBlockParser()
	}), util.Prioritized(readableHTMLParser{parser.NewHTMLBlockParser()}, 900))...),
	parser.WithInlineParsers(
		util.Prioritized(spanRecorder{parser.NewCodeSpanParser(), spanCode}, 100),
		util.Prioritized(parser.NewLinkParser(), 200),
		util.Prioritized(parser.NewAutoLinkParser(), 300),
		util.Prioritized(spanRecorder{literalElementParser{}, spanLiteral}, 350),
		util.Prioritized(spanRecorder{parser.NewRawHTMLParser(), spanTag}, 400),
		util.Prioritized(parser.NewEmphasisParser(), 500),
	),
	parser.WithParagraphTransformers(parser.DefaultParagraphTransformers()...),
)

// htmlItemParser reads an HTML item as one block, where indentation and blank
// lines are only layout and the sole Markdown is quoted code.
var htmlItemParser = parser.NewParser(
	parser.WithBlockParsers(util.Prioritized(wholeTextParser{}, 100)),
	parser.WithInlineParsers(
		util.Prioritized(spanRecorder{parser.NewCodeSpanParser(), spanCode}, 100),
		util.Prioritized(spanRecorder{literalElementParser{}, spanLiteral}, 350),
		util.Prioritized(spanRecorder{parser.NewRawHTMLParser(), spanTag}, 400),
	),
)

type readableHTMLBlock struct{ *ast.HTMLBlock }

func (readableHTMLBlock) IsRaw() bool { return false }

type readableHTMLParser struct{ parser.BlockParser }

func (p readableHTMLParser) Open(parent ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	node, state := p.BlockParser.Open(parent, reader, pc)
	if block, ok := node.(*ast.HTMLBlock); ok && block != nil {
		return readableHTMLBlock{block}, state
	}
	return nil, state
}

func (p readableHTMLParser) Continue(node ast.Node, reader text.Reader, pc parser.Context) parser.State {
	block := node.(readableHTMLBlock).HTMLBlock
	state := p.BlockParser.Continue(block, reader, pc)
	if state&parser.Continue == 0 && block.HasClosure() {
		block.Lines().Append(block.ClosureLine)
	}
	return state
}

type wholeTextParser struct{}

func (wholeTextParser) Trigger() []byte { return nil }
func (p wholeTextParser) Open(_ ast.Node, reader text.Reader, pc parser.Context) (ast.Node, parser.State) {
	node := ast.NewTextBlock()
	return node, p.Continue(node, reader, pc) &^ parser.Continue
}
func (wholeTextParser) Continue(node ast.Node, reader text.Reader, _ parser.Context) parser.State {
	_, segment := reader.PeekLine()
	node.Lines().Append(segment)
	reader.AdvanceToEOL()
	return parser.Continue | parser.NoChildren
}
func (wholeTextParser) Close(ast.Node, text.Reader, parser.Context) {}
func (wholeTextParser) CanInterruptParagraph() bool                 { return false }
func (wholeTextParser) CanAcceptIndentedLine() bool                 { return true }

// spanRecorder notes the complete source range of what an inline parser read;
// the parser's own nodes leave out delimiters.
type spanRecorder struct {
	parser.InlineParser
	kind spanKind
}

func (r spanRecorder) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	_, before := block.Position()
	node := r.InlineParser.Parse(parent, block, pc)
	if node == nil || node.Kind() == ast.KindText {
		return node
	}
	_, after := block.Position()
	o := pc.Get(outlineKey).(*detailOutline)
	o.spans = append(o.spans, sourceSpan{before.Start, after.Start, r.kind})
	return node
}

var literalElement = regexp.MustCompile(`^(?i:<(pre|code|textarea|script|style)(?:\s[^<>]*)?>)`)

// literalElementParser reads an HTML element that quotes its content as one
// piece of raw HTML, so tags and comments inside it are never decoration.
type literalElementParser struct{}

func (literalElementParser) Trigger() []byte { return []byte{'<'} }
func (literalElementParser) Parse(parent ast.Node, block text.Reader, pc parser.Context) ast.Node {
	o := pc.Get(outlineKey).(*detailOutline)
	_, at := block.Position()
	line, _ := block.PeekLine()
	name := literalElement.FindSubmatch(line)
	if name == nil {
		return nil
	}
	closer := "</" + strings.ToLower(string(name[1])) + ">"
	limit := parent.Lines().At(parent.Lines().Len() - 1).Stop
	// Remember a failed search, so repeated openers do not scan the rest again.
	if o.missing[closer] != limit {
		if found := bytes.Index(o.lower[at.Start:limit], []byte(closer)); found >= 0 {
			stop := at.Start + found + len(closer)
			node := ast.NewRawHTML()
			for {
				_, segment := block.PeekLine()
				if segment.Stop >= stop {
					node.Segments.Append(segment.WithStop(stop))
					block.Advance(stop - segment.Start)
					return node
				}
				node.Segments.Append(segment)
				block.AdvanceLine()
			}
		}
		o.missing[closer] = limit
	}
	o.unclosed = true
	return nil
}

// decoration finds the source ranges to remove, sorted and disjoint. It
// reports false if an incomplete element leaves unclear what is literal.
func (o *detailOutline) decoration() ([]sourceSpan, bool) {
	var removed []sourceSpan
	from := 0
	for i := 0; i < len(o.spans); i++ {
		span := o.spans[i]
		o.unclosed = o.unclosed || malformedTag.Match(o.source[from:span.start])
		from = span.stop
		if span.kind != spanTag {
			continue
		}
		closer := ""
		switch tag := string(o.source[span.start:span.stop]); {
		case tag == promptStart:
			closer = promptEnd
		case tag == "<picture>":
			closer = "</picture>"
		}
		end := -1
		if closer != "" {
			end = o.closingTag(i+1, closer)
		}
		if end >= 0 {
			i, span.stop, from = end, o.spans[end].stop, o.spans[end].stop
		}
		if end >= 0 || bytes.HasPrefix(o.source[span.start:], []byte("<!--")) {
			removed = append(removed, span)
		}
	}
	o.unclosed = o.unclosed || malformedTag.Match(o.source[from:])
	if o.unclosed && (len(removed) > 0 || bytes.Contains(o.source, []byte("\n\n\n"))) {
		return nil, false
	}
	return o.closePictureGaps(removed), true
}

func (o *detailOutline) closingTag(from int, tag string) int {
	if limit, ok := o.missing[tag]; ok && from >= limit {
		return -1
	}
	for i := from; i < len(o.spans); i++ {
		if span := o.spans[i]; span.kind == spanTag && string(o.source[span.start:span.stop]) == tag {
			return i
		}
	}
	o.missing[tag] = from
	return -1
}

// closePictureGaps also removes the one space after an icon that follows a
// space or opening bold, where the icon was the only thing between them.
func (o *detailOutline) closePictureGaps(removed []sourceSpan) []sourceSpan {
	for first := 0; first < len(removed); {
		last, picture := first, false
		for ; ; last++ {
			picture = picture || bytes.HasPrefix(o.source[removed[last].start:], []byte("<picture>"))
			if last+1 == len(removed) || removed[last+1].start != removed[last].stop {
				break
			}
		}
		before, after := o.source[:removed[first].start], o.source[removed[last].stop:]
		if picture && len(after) > 0 && (after[0] == ' ' || after[0] == '\t') &&
			(bytes.HasSuffix(before, []byte(" ")) || bytes.HasSuffix(before, []byte("\t")) || bytes.HasSuffix(before, []byte("**"))) {
			removed[last].stop++
		}
		first = last + 1
	}
	return removed
}

func cutSpans(s string, removed []sourceSpan) string {
	var out strings.Builder
	from := 0
	for _, span := range removed {
		out.WriteString(s[from:span.start])
		from = span.stop
	}
	out.WriteString(s[from:])
	return out.String()
}

var extraBlankLines = regexp.MustCompile(`\n{3,}`)

// tidyBlankLines trims the detail and shortens runs of blank lines outside
// code and HTML blocks. An indented list or code block keeps its indentation.
func tidyBlankLines(s string) string {
	o := outlineDetail(s, false)
	if bytes.Contains(o.source, []byte("\n\n\n")) {
		var literal []sourceSpan
		_ = ast.Walk(o.doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			switch node.Kind() {
			case ast.KindCodeBlock, ast.KindFencedCodeBlock, ast.KindHTMLBlock:
				if lines := node.Lines(); entering && lines.Len() > 0 {
					literal = append(literal, sourceSpan{start: lines.At(0).Start, stop: lines.At(lines.Len()-1).Stop - 1})
				}
				return ast.WalkSkipChildren, nil
			}
			return ast.WalkContinue, nil
		})
		literal = o.inDetail(literal)
		var extra []sourceSpan
		for _, run := range extraBlankLines.FindAllStringIndex(s, -1) {
			for len(literal) > 0 && literal[0].stop <= run[0] {
				literal = literal[1:]
			}
			if len(literal) == 0 || literal[0].start >= run[1] {
				extra = append(extra, sourceSpan{start: run[0] + 2, stop: run[1]})
			}
		}
		s = cutSpans(s, extra)
	}
	s = strings.TrimRightFunc(s, unicode.IsSpace)
	body := strings.TrimLeftFunc(s, unicode.IsSpace)
	if first := o.doc.FirstChild(); first != nil {
		switch first.Kind() {
		case ast.KindList, ast.KindCodeBlock, ast.KindFencedCodeBlock:
			return s[strings.LastIndexByte(s[:len(s)-len(body)], '\n')+1:]
		}
	}
	return body
}

// part is one piece of what a reader sees: text, code, a tag, or the start or
// end of a structure. Two details with equal parts say the same.
type part struct{ kind, value string }

// meaningBuilder joins neighbouring text and keeps a paragraph break only
// between two inline pieces, where nothing else separates them.
type meaningBuilder struct {
	parts  []part
	broken bool
}

func (b *meaningBuilder) structure(kind, value string) {
	b.trimText()
	b.parts, b.broken = append(b.parts, part{kind, value}), false
}

func (b *meaningBuilder) paragraph() {
	b.trimText()
	b.broken = true
}

func (b *meaningBuilder) trimText() {
	if last := len(b.parts) - 1; last >= 0 && b.parts[last].kind == "text" {
		if b.parts[last].value = strings.TrimRight(b.parts[last].value, " "); b.parts[last].value == "" {
			b.parts = b.parts[:last]
		}
	}
}

func (b *meaningBuilder) inline(kind, value string) {
	// Beside a tag that stays, line breaks are layout.
	if kind == "tag" {
		b.trimText()
	} else if last := len(b.parts) - 1; b.broken && last >= 0 && inlinePart(b.parts[last].kind) && b.parts[last].kind != "tag" {
		b.parts = append(b.parts, part{"paragraph", ""})
	}
	b.broken = false
	b.parts = append(b.parts, part{kind, value})
}

func inlinePart(kind string) bool {
	switch kind {
	case "text", "code", "tag", "strong", "/strong", "em", "/em", "link", "/link":
		return true
	}
	return false
}

// openingPart reports that whitespace after this inline piece is layout.
func openingPart(kind string) bool {
	return kind == "strong" || kind == "em" || kind == "link" || kind == "tag"
}

func (b *meaningBuilder) text(value string) {
	// Layout whitespace is one space, and none at the start of a block.
	fields := strings.FieldsFunc(value, isLayoutSpace)
	joined := strings.Join(fields, " ")
	leading := value != "" && isLayoutSpace(rune(value[0]))
	last := len(b.parts) - 1
	atStart := b.broken || last < 0 || !inlinePart(b.parts[last].kind) || openingPart(b.parts[last].kind)
	follows := !atStart && b.parts[last].kind == "text"
	if leading && !atStart && !(follows && strings.HasSuffix(b.parts[last].value, " ")) {
		joined = " " + joined
	}
	if len(fields) > 0 && isLayoutSpace(rune(value[len(value)-1])) {
		joined += " "
	}
	switch {
	case joined == "":
	case follows:
		b.parts[last].value += joined
	default:
		b.inline("text", joined)
	}
}

func isLayoutSpace(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' }

// meaning lists what the detail shows, leaving out the removed ranges.
func (o *detailOutline) meaning(removed []sourceSpan) []part {
	var b meaningBuilder
	hidden := func(start int) bool {
		at, found := slices.BinarySearchFunc(removed, start, func(s sourceSpan, at int) int { return s.start - at })
		return found || at > 0 && start < removed[at-1].stop
	}
	var run text.Segment // adjoining text, decoded together
	flush := func() {
		if run.Start < run.Stop {
			b.text(decodeMarkdownText(o.source[run.Start:run.Stop]))
		}
		run = text.Segment{}
	}
	pair := func(entering bool, kind, value string) {
		if entering {
			b.structure(kind, value)
		} else {
			b.structure("/"+kind, value)
		}
	}
	inlinePair := func(entering bool, kind, value string) {
		if entering {
			b.inline(kind, value)
		} else {
			b.inline("/"+kind, value)
		}
	}
	_ = ast.Walk(o.doc, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if n, ok := node.(*ast.Text); ok {
			if !entering {
				return ast.WalkContinue, nil
			}
			// Removal can start or end inside one text node only by the space
			// after an icon, which is layout.
			if !hidden(n.Segment.Start) || n.Segment.Stop > n.Segment.Start && !hidden(n.Segment.Stop-1) {
				if run.Stop != n.Segment.Start || hidden(n.Segment.Start) {
					flush()
					run.Start = n.Segment.Start
				}
				run.Stop = n.Segment.Stop
				if n.SoftLineBreak() || n.HardLineBreak() {
					flush()
					b.text(" ")
				}
			}
			return ast.WalkContinue, nil
		}
		flush()
		switch node.(type) {
		case *ast.Paragraph, *ast.TextBlock, readableHTMLBlock:
			// These may go on after a removed range that starts them.
			b.paragraph()
			return ast.WalkContinue, nil
		}
		if node.Kind() != ast.KindDocument && hidden(node.Pos()) {
			return ast.WalkSkipChildren, nil
		}
		switch n := node.(type) {
		case *ast.LinkReferenceDefinition:
			if entering {
				b.structure("reference", fmt.Sprintf("%q %q %q", n.Label, n.Destination, n.Title))
			}
		case *ast.Heading:
			pair(entering, "heading", fmt.Sprint(n.Level))
		case *ast.ThematicBreak:
			if entering {
				b.structure("rule", "")
			}
		case *ast.Blockquote:
			pair(entering, "quote", "")
		case *ast.List:
			pair(entering, "list", listValue(n.IsOrdered(), n.Start))
		case *ast.ListItem:
			pair(entering, "item", "")
		case *ast.CodeBlock:
			if entering {
				b.structure("block", "\n"+codeLines(n, o.source))
			}
		case *ast.FencedCodeBlock:
			if entering {
				info := ""
				if n.Info != nil {
					info = string(n.Info.Segment.Value(o.source))
				}
				b.structure("block", info+"\n"+codeLines(n, o.source))
			}
			return ast.WalkSkipChildren, nil
		case *ast.CodeSpan:
			if entering {
				b.inline("code", codeSpanText(n, o.source))
			}
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			if entering {
				b.inline("tag", string(n.Segments.Value(o.source)))
			}
		case *ast.AutoLink:
			if entering {
				b.inline("tag", "<"+string(n.Label(o.source))+">")
			}
		case *ast.Emphasis:
			kind := "em"
			if n.Level == 2 {
				kind = "strong"
			}
			inlinePair(entering, kind, "")
		case *ast.Link:
			inlinePair(entering, "link", linkValue(string(util.UnescapePunctuations(n.Destination)), string(n.Title)))
		case *ast.Image:
			inlinePair(entering, "link", "image "+linkValue(string(util.UnescapePunctuations(n.Destination)), string(n.Title)))
		}
		return ast.WalkContinue, nil
	})
	flush()
	b.trimText()
	return b.parts
}

func listValue(ordered bool, start int) string {
	if ordered {
		return fmt.Sprint(start)
	}
	return "-"
}

func codeLines(node ast.Node, source []byte) string {
	return strings.TrimSuffix(strings.ReplaceAll(string(node.Lines().Value(source)), "\r\n", "\n"), "\n")
}

func codeSpanText(node *ast.CodeSpan, source []byte) string {
	var value strings.Builder
	for child := node.FirstChild(); child != nil; child = child.NextSibling() {
		if segment, ok := child.(*ast.Text); ok {
			value.Write(segment.Segment.Value(source))
		}
	}
	return strings.ReplaceAll(strings.ReplaceAll(value.String(), "\r\n", " "), "\n", " ")
}

var markdownEscapeOrEntity = regexp.MustCompile("\\\\[!-/:-@\\[-`{-~]|" + htmlEntity.String())
var htmlEntity = regexp.MustCompile(`&(?:#[0-9]{1,7}|#[xX][0-9A-Fa-f]{1,6}|[A-Za-z][A-Za-z0-9]*);`)

func decodeMarkdownText(source []byte) string {
	return string(markdownEscapeOrEntity.ReplaceAllFunc(source, func(match []byte) []byte {
		if match[0] == '\\' {
			return match[1:]
		}
		return []byte(html.UnescapeString(string(match)))
	}))
}
