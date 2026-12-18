// Package mdsafe renders the markdown of a message written by someone else as
// HTML that is safe to put in a page. The body is untrusted: raw HTML shows
// as text, an image shows as text (nothing is fetched), a link is clickable
// only for http(s) with a host and mailto, and its destination is always
// visible. A guard tells when the formatted text would hide something from
// the raw body, and the caller then shows the raw text.
package mdsafe

import (
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"asterism/internal/precheck"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Limit is the size of the body above which it is not rendered.
const Limit = 64 << 10

// maxNest is how many blockquote and list markers one line may open. goldmark
// takes time quadratic in the depth (65536 ">" take seconds), and nobody
// writes a message nested this deep: past it the body shows as plain text.
const maxNest = 32

// maxDelims is how many emphasis delimiters ("*", "_" and "~") a body may have.
// goldmark takes quadratic time on them (about 1.5 s for 24000 in a row), and
// a message with so many is not prose: past it the body shows as plain text.
const maxDelims = 8192

// maxTicks is the same for backticks: unmatched code spans also take quadratic
// time (about 0.6 s for 32000 of them).
const maxTicks = 16384

// The parse work goldmark (v1.8.2) does out of proportion to the body, each
// with its ceiling; costs counts it, and past any ceiling the body shows as
// plain text. A real message stays far below all of them.
const (
	// maxCells: every row of a table is filled up to the columns of the
	// delimiter row, so a wide header over many short lines builds columns x
	// rows nodes (2000 x 28000 are GBs). A table written cell by cell fits at
	// most Limit/2 cells in Limit.
	maxCells = Limit
	// maxLinkWork: each "]" that closes a pending "[" reads, and may copy, up
	// to the rest of the paragraph (the destination, an unclosed title, the
	// label and its nodes): "[x](" 16000 times in a line take 3 s, and 2000
	// "[" before 2000 "]" copy 64 MB. Each reference definition of a
	// paragraph also moves the lines after it.
	maxLinkWork = 1 << 25
	// maxEmailWork: each "*", "_" and "~" makes linkify read the rest of the
	// word as the local part of an e-mail ("a_" 8192 times before 48 KiB of
	// letters take 0.5 s).
	maxEmailWork = 1 << 24
	// maxPipeWork: each code span in a table cell with "\|" is checked against
	// every escaped pipe of the body.
	maxPipeWork = 1 << 22
)

// maxOut is the most HTML Render builds. A link repeats its destination and a
// reference link repeats the one of its definition, so a body of 64 KiB can ask
// for hundreds of MB of output; past this the body shows as plain text.
const maxOut = 8 * Limit

var errTooBig = errors.New("mdsafe: output over the limit")

// budget is the output of a render. Every write goes through it: what would
// pass maxOut is dropped and marks the render as over, and the next node
// renderer (see guard) stops the walk.
type budget struct {
	b    strings.Builder
	over bool
}

// fits says whether n more bytes fit, and marks the budget as over if not.
func (b *budget) fits(n int) bool {
	if !b.over && b.b.Len()+n > maxOut {
		b.over = true
	}
	return !b.over
}

func (b *budget) Write(p []byte) (int, error) {
	if b.fits(len(p)) {
		b.b.Write(p)
	}
	return len(p), nil
}

func (b *budget) WriteString(s string) (int, error) {
	if b.fits(len(s)) {
		b.b.WriteString(s)
	}
	return len(s), nil
}

func (b *budget) WriteByte(c byte) error {
	if b.fits(1) {
		b.b.WriteByte(c)
	}
	return nil
}

func (b *budget) WriteRune(r rune) (int, error) {
	n := utf8.RuneLen(r)
	if n < 0 {
		n = 3 // written as U+FFFD
	}
	if b.fits(n) {
		b.b.WriteRune(r)
	}
	return n, nil
}

func (*budget) Available() int { return 4096 }
func (*budget) Buffered() int  { return 0 }
func (*budget) Flush() error   { return nil }

// guard registers the funcs of every renderer used by Render, each one
// stopping the walk once the output is over maxOut: no node renderer can keep
// building text that is going to be dropped.
type guard struct{ renderers []renderer.NodeRenderer }

func (g guard) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	for _, r := range g.renderers { // the last one registered for a kind wins
		r.RegisterFuncs(guardReg{reg})
	}
}

type guardReg struct {
	renderer.NodeRendererFuncRegisterer
}

func (g guardReg) Register(k ast.NodeKind, f renderer.NodeRendererFunc) {
	g.NodeRendererFuncRegisterer.Register(k, func(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if b, ok := w.(*budget); !ok || b.over {
			return ast.WalkStop, errTooBig
		}
		return f(w, src, n, entering)
	})
}

// Texts shown in the page (pt-BR, as in the app).
const (
	refsTitle = "Referências no texto:"
	imageFmt  = "[imagem: %s] %s"
)

var (
	// md only parses; its renderer is not used.
	md = goldmark.New(goldmark.WithExtensions(
		extension.Strikethrough,
		extension.TaskList,
		extension.Linkify,
		extension.Table,
	))
	// rend renders what md parses: the renderers of goldmark and of the
	// extensions above, then safeRenderer over them, all under guard.
	rend = renderer.NewRenderer(renderer.WithNodeRenderers(util.Prioritized(guard{[]renderer.NodeRenderer{
		gmhtml.NewRenderer(), // no WithUnsafe
		// align="..." and never style="...".
		extension.NewTableHTMLRenderer(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
		extension.NewStrikethroughHTMLRenderer(),
		extension.NewTaskCheckBoxHTMLRenderer(),
		safeRenderer{},
	}}, 0)))

	// defRefRe matches the lines of reference definitions ("[x]: url "title""),
	// which goldmark takes out of the tree (and, if repeated, keeps the first).
	defRefRe = regexp.MustCompile(`(?m)^ {0,3}\[[^\]\n]+\]:.*$`)
	// listMarkRe is the only discount on the raw body: the marker of a list or
	// task item, which the formatted text draws without text.
	listMarkRe = regexp.MustCompile(`(?m)^[ \t>]*(?:\d+[.)]|[-*+])[ \t]+(?:\[[ xX]\][ \t]+)?`)
	tagRe      = regexp.MustCompile(`<[^>]*>`)
)

// Render turns body into safe HTML. ok is false when the formatted text could
// hide something of the raw body (or the body is over Limit, which is not
// parsed and gives ""); the caller then shows the raw text. out is safe even
// when ok is false.
func Render(body string) (out template.HTML, ok bool) {
	if len(body) > Limit {
		return "", false
	}
	body = strings.ReplaceAll(body, "\r", "")
	body = precheck.ShowInvisible(body)
	if tooCostly(body) {
		return plainText(body), false
	}
	src := []byte(body)
	ctx := parser.NewContext()
	root := md.Parser().Parse(text.NewReader(src), parser.WithContext(ctx))
	var buf budget
	err := rend.Render(&buf, src, root)
	ok = true
	if defs := defRefRe.FindAllString(body, -1); len(defs) > 0 {
		buf.WriteString(`<div class="refs"><p>` + refsTitle + `</p><pre>` + html.EscapeString(strings.Join(defs, "\n")) + `</pre></div>`)
		if len(defs) != len(ctx.References()) { // repeated label or a definition goldmark did not read
			ok = false
		}
	}
	if err != nil || buf.over {
		return plainText(body), false // over maxOut
	}
	s := buf.b.String()
	return template.HTML(s), ok && covers(body, s) //nolint:gosec // every text above is escaped; the only tags are the renderer's
}

// tooCostly says whether parsing body would cost more than its size allows:
// see maxNest, maxDelims, maxTicks and the ceilings of costs.
func tooCostly(body string) bool {
	ticks := strings.Count(body, "`")
	if tooNested(body) || strings.Count(body, "*")+strings.Count(body, "_")+strings.Count(body, "~") > maxDelims || ticks > maxTicks {
		return true
	}
	c := costs(body)
	return c.cells > maxCells || c.links > maxLinkWork || c.email > maxEmailWork ||
		ticks/2*strings.Count(body, `\|`) > maxPipeWork
}

type cost struct{ cells, links, email int }

// costs is at least the work of each kind goldmark does on body. A paragraph
// never crosses a blank line, so the work of a paragraph is bounded by its
// block (the lines between blank lines), wherever its blockquote and list
// markers are:
//   - cells: each line of a table is a row with as many cells as the delimiter
//     row has columns, and each column has its own run of "-": the lines of the
//     block times the most runs of a line that can be a delimiter row (after
//     the markers, only "-", ":", "|" and spaces);
//   - links: at most min("[", "]") of the block close a label or a
//     definition, each reading at most the block.
//
// email is the length of each word that linkify can read as an e-mail times
// the delimiters in it.
func costs(body string) (c cost) {
	var lines, cols, opens, closes, size int
	for line := range strings.SplitSeq(body+"\n", "\n") {
		if strings.Trim(line, " \t") == "" {
			c.cells += lines * cols
			c.links += min(opens, closes) * size
			lines, cols, opens, closes, size = 0, 0, 0, 0, 0
			continue
		}
		lines++
		size += len(line) + 1
		opens += strings.Count(line, "[")
		closes += strings.Count(line, "]")
		if d := strings.TrimLeft(line, " \t>"); strings.Trim(d, " \t-:|") == "" {
			runs := 0
			for i := range len(d) {
				if d[i] == '-' && (i == 0 || d[i-1] != '-') {
					runs++
				}
			}
			cols = max(cols, runs)
		}
	}
	word, delims := 0, 0
	for i := range len(body) + 1 {
		if i < len(body) && emailChar(body[i]) {
			word++
			if b := body[i]; b == '*' || b == '_' || b == '~' {
				delims++
			}
			continue
		}
		c.email += word * delims
		word, delims = 0, 0
	}
	return c
}

// emailChar says whether linkify reads b in the local part of an e-mail
// (util.FindEmailIndex): letters, digits and !#$%&'*+-./=?^_`{|}~.
func emailChar(b byte) bool {
	return b < 0x80 && (b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("!#$%&'*+-./=?^_`{|}~", b) >= 0)
}

// plainText is the body as escaped text: what Render gives when it does not format.
func plainText(body string) template.HTML {
	return template.HTML(`<pre class="cru">` + html.EscapeString(body) + `</pre>`) //nolint:gosec // escaped
}

// tooNested says whether some line opens more than maxNest blockquote or list
// markers in a row at its start.
func tooNested(body string) bool {
	for line := range strings.SplitSeq(body, "\n") {
		depth := 0
		for i := 0; i < len(line); {
			switch c := line[i]; {
			case c == ' ' || c == '\t':
				i++
				continue
			case c == '>':
				i++
			case (c == '-' || c == '*' || c == '+') && (i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t'):
				i++
			case c >= '0' && c <= '9':
				j := i
				for j < len(line) && line[j] >= '0' && line[j] <= '9' {
					j++
				}
				if j == len(line) || (line[j] != '.' && line[j] != ')') || (j+1 < len(line) && line[j+1] != ' ' && line[j+1] != '\t') {
					i = len(line)
					continue
				}
				i = j + 1
			default:
				i = len(line)
				continue
			}
			if depth++; depth > maxNest {
				return true
			}
		}
	}
	return false
}

// covers is the guard: every word of the raw body, counted, appears at least
// as many times in what a person sees of the formatted text.
func covers(body, rendered string) bool {
	// Inline text sometimes glues ("bo**ld**" shows "bold") and sometimes
	// separates ("foo*bar*baz" has three words in the raw body): the larger
	// count of each word, between the two readings, is what counts.
	seen := map[string]int{}
	for _, sep := range []string{"", " "} {
		for w, n := range words(html.UnescapeString(tagRe.ReplaceAllString(rendered, sep))) {
			seen[w] = max(seen[w], n)
		}
	}
	for w, n := range words(html.UnescapeString(listMarkRe.ReplaceAllString(body, ""))) {
		if seen[w] < n {
			return false
		}
	}
	return true
}

// words counts the words (Unicode letters and digits) of s.
func words(s string) map[string]int {
	m := map[string]int{}
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		m[w]++
	}
	return m
}

// SafeLink says whether a link can be clickable: only http(s) with a host and
// mailto. Any other scheme (file:, vscode:, ssh:, smb:) or a relative URL is
// shown as text.
func SafeLink(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && safeURL(u)
}

func safeURL(u *url.URL) bool {
	switch u.Scheme {
	case "http", "https":
		return u.Host != ""
	case "mailto":
		return true
	}
	return false
}

// safeHref is the normalized URL of a safe link (scheme in lower case, spaces
// escaped), so what goes into href always starts with http://, https:// or mailto:.
func safeHref(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || !safeURL(u) {
		return "", false
	}
	return u.String(), true
}

// safeRenderer renders what the default renderer would render in a way that
// is not safe for text from others (or that would lose text).
type safeRenderer struct{}

func (r safeRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindRawHTML, r.rawHTML)
	reg.Register(ast.KindHTMLBlock, r.htmlBlock)
	reg.Register(ast.KindImage, r.image)
	reg.Register(ast.KindLink, r.link)
	reg.Register(ast.KindAutoLink, r.autoLink)
	reg.Register(ast.KindFencedCodeBlock, r.fenced)
}

func esc(b []byte) string { return html.EscapeString(string(b)) }

// rawHTML: the HTML in the text shows as text.
func (safeRenderer) rawHTML(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		segs := n.(*ast.RawHTML).Segments
		for i := 0; i < segs.Len(); i++ {
			seg := segs.At(i)
			_, _ = w.WriteString(esc(seg.Value(src)))
		}
	}
	return ast.WalkSkipChildren, nil
}

// htmlBlock: a block of HTML shows as text, as it was written.
func (safeRenderer) htmlBlock(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		b := n.(*ast.HTMLBlock)
		_, _ = w.WriteString(`<pre class="html-cru">`)
		ls := b.Lines()
		for i := 0; i < ls.Len(); i++ {
			seg := ls.At(i)
			_, _ = w.WriteString(esc(seg.Value(src)))
		}
		if b.HasClosure() {
			_, _ = w.WriteString(esc(b.ClosureLine.Value(src)))
		}
		_, _ = w.WriteString(`</pre>`)
	}
	return ast.WalkSkipChildren, nil
}

// plain is the text of the descendants of n.
func plain(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := c.(*ast.Text); ok && entering {
			b.Write(t.Value(src))
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// image never loads: it shows as "[imagem: alt] url "title"".
func (safeRenderer) image(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		im := n.(*ast.Image)
		txt := fmt.Sprintf(imageFmt, plain(n, src), im.Destination)
		if len(im.Title) > 0 {
			txt += ` "` + string(im.Title) + `"`
		}
		if l := label(im.Reference); l != "" { // goldmark drops the label of "![alt][label]"
			txt += " " + l
		}
		_, _ = w.WriteString(`<span class="img">` + html.EscapeString(txt) + `</span>`)
	}
	return ast.WalkSkipChildren, nil
}

const linkAttrs = ` rel="noopener noreferrer nofollow" target="_blank"`

// label is the label used by a "[text][label]" link, which goldmark drops
// from the node: it is a word of the body and has to be visible. The shortcut
// and collapsed forms use the text of the link, which is already visible.
func label(r *ast.ReferenceLink) string {
	if r == nil || r.Type != ast.ReferenceLinkFull {
		return ""
	}
	return "[" + string(r.Value) + "]"
}

// destino writes the destination of a link next to it: the destination (if
// showDest), the title and the labels of its reference definitions.
func destino(w util.BufWriter, dest string, showDest bool, title string, labels []string) {
	var parts []string
	if showDest {
		parts = append(parts, dest)
	}
	if title != "" {
		parts = append(parts, `"`+title+`"`)
	}
	parts = append(parts, labels...)
	_, _ = w.WriteString(` <span class="destino">(` + html.EscapeString(strings.Join(parts, " ")) + `)</span>`)
}

// link is an <a> only for a safe destination; the destination always shows
// when it differs from the text or there is a title.
func (safeRenderer) link(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	l := n.(*ast.Link)
	href, safe := safeHref(string(l.Destination))
	if entering {
		if safe {
			_, _ = w.WriteString(`<a href="` + html.EscapeString(href) + `"` + linkAttrs + `>`)
		}
		return ast.WalkContinue, nil
	}
	if safe {
		_, _ = w.WriteString(`</a>`)
	}
	var labels []string
	if x := label(l.Reference); x != "" {
		labels = []string{x}
	}
	showDest := !safe || plain(n, src) != string(l.Destination)
	if showDest || len(l.Title) > 0 || len(labels) > 0 {
		destino(w, string(l.Destination), showDest, string(l.Title), labels)
	}
	return ast.WalkContinue, nil
}

// autoLink is the link of <url>, of an e-mail and of a bare address.
func (safeRenderer) autoLink(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	a := n.(*ast.AutoLink)
	dest, label := string(a.URL(src)), string(a.Label(src))
	href := dest
	if a.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(dest), "mailto:") {
		href = "mailto:" + dest
	}
	if h, ok := safeHref(href); ok {
		_, _ = w.WriteString(`<a href="` + html.EscapeString(h) + `"` + linkAttrs + `>` + html.EscapeString(label) + `</a>`)
	} else {
		_, _ = w.WriteString(html.EscapeString(label))
		destino(w, dest, true, "", nil)
		return ast.WalkSkipChildren, nil
	}
	if label != dest {
		destino(w, dest, true, "", nil)
	}
	return ast.WalkSkipChildren, nil
}

// fenced shows the whole line after the fence, which the default renderer
// would cut to the first word.
func (safeRenderer) fenced(w util.BufWriter, src []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		f := n.(*ast.FencedCodeBlock)
		if f.Info != nil {
			if info := strings.TrimSpace(string(f.Info.Segment.Value(src))); info != "" {
				_, _ = w.WriteString(`<div class="cerca">` + html.EscapeString(info) + `</div>`)
			}
		}
		_, _ = w.WriteString(`<pre><code>`)
		ls := n.Lines()
		for i := 0; i < ls.Len(); i++ {
			seg := ls.At(i)
			_, _ = w.WriteString(esc(seg.Value(src)))
		}
		_, _ = w.WriteString("</code></pre>\n")
	}
	return ast.WalkSkipChildren, nil
}
