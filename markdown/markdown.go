// Package markdown renders CommonMark with GFM extensions, footnotes, math,
// figures, and galleries. A caller-supplied Resolver rewrites links and
// embeds. Raw HTML passes through.
package markdown

import (
	"bytes"
	"html"
	"regexp"
	"slices"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/extension"
	"github.com/yuin/goldmark/v2/parser"
	ghtml "github.com/yuin/goldmark/v2/renderer/html"

	"github.com/garyburd/vaultsite/diag"
)

// Options controls Markdown rendering.
type Options struct {
	// Figures turns a top-level paragraph that starts with an image into a
	// figure, and a list of images into a gallery.
	Figures bool
}

// NoteOptions controls the conversion of one note.
type NoteOptions struct {
	// DownloadAll ends the body with a hidden button that $gallery.js shows
	// and uses to save the figure images as one zip file.
	DownloadAll bool
}

// Parser converts note bodies and may be reused sequentially, but not concurrently.
type Parser struct {
	opts     Options
	parser   parser.Parser
	renderer ghtml.Renderer
}

// New returns a Parser.
func New(opts Options) *Parser {
	ropts := []ghtml.Option{
		ghtml.WithExtensions(
			extension.NewGFMHTMLRenderer(),
			extension.NewFootnoteHTMLRenderer(),
			rendererExtension{},
		),
		ghtml.WithUnsafe(),
	}
	return &Parser{
		opts: opts,
		// Assign heading IDs after inline parsing. goldmark's generator runs
		// at block closure, when markup still obscures the text.
		parser: parser.New(parser.WithExtensions(
			extension.NewGFMParser(),
			extension.NewFootnoteParser(),
			parserExtension{},
		)),
		renderer: ghtml.New(ropts...),
	}
}

// Doc is a converted note body.
type Doc struct {
	// HTML is the rendered body.
	HTML []byte
	// Outline is the heading tree.
	Outline []*Heading
	// IDs lists the id attributes in HTML, the targets of links into the
	// note, in order.
	IDs []string
}

// Heading is a heading in a note's outline.
type Heading struct {
	Level    int
	ID, Text string
	Children []*Heading
}

// Resolver rewrites links and embeds and reports its own diagnostics.
// Targets are passed as written; line is the 1-based source-file line.
type Resolver interface {
	// Link returns the href for a link to target. For a link with empty
	// text, title is true, and Link also returns the text to show: the
	// title of the note target names, or "" after reporting an error.
	Link(target string, line int, title bool) (href, text string)
	// Embed resolves an ![alt](target) embed.
	Embed(target string, line int) Embed
}

// EmbedKind is the element an embed is rendered as.
type EmbedKind int

const (
	// EmbedUnchanged renders a plain img with the original target.
	EmbedUnchanged EmbedKind = iota
	// EmbedImage renders an img element for a published image.
	EmbedImage
	// EmbedVideo renders a video element.
	EmbedVideo
	// EmbedAudio renders an audio element.
	EmbedAudio
	// EmbedPDF renders a link with the class embed-pdf.
	EmbedPDF
	// EmbedLink renders an ordinary link.
	EmbedLink
)

// Embed describes how to render an embedded file.
type Embed struct {
	Kind EmbedKind
	// URL is the URL of the embedded file. EmbedUnchanged ignores it.
	URL string
	// Width and Height are an image's dimensions, or 0 when unknown.
	Width, Height int
	// Srcset is the image's srcset attribute, or empty if it has no variants.
	Srcset string
}

type conversion struct {
	p        *Parser
	src      []byte
	path     string
	note     NoteOptions
	first    int // file line of the body's first line
	resolver Resolver
	rep      *diag.Reporter
	doc      *Doc
}

// line maps a body offset to a 1-based file line.
func (c *conversion) line(pos int) int {
	if pos < 0 {
		return c.first
	}
	return c.first + bytes.Count(c.src[:min(pos, len(c.src))], []byte("\n"))
}

func (c *conversion) pos(n ast.Node) diag.Pos {
	return diag.Pos{Path: c.path, Line: c.line(n.Pos())}
}

// Convert renders body, using firstLine as its 1-based starting file line
// and path for diagnostics. A nil r leaves links and images unresolved.
// Rendering errors are reported to rep.
func (p *Parser) Convert(body []byte, firstLine int, path string, note NoteOptions, r Resolver, rep *diag.Reporter) *Doc {
	c := &conversion{p: p, src: body, path: path, note: note, first: firstLine, resolver: r, rep: rep, doc: &Doc{}}

	root := p.parser.Parse(body)

	// Figures need resolved embeds.
	c.headings(root)
	c.linksAndEmbeds(root)
	if p.opts.Figures {
		c.figures(root)
	}
	if note.DownloadAll {
		c.downloadAll(root)
	}

	var buf bytes.Buffer
	if err := p.renderer.Render(&buf, body, root); err != nil {
		rep.Errorf(diag.Pos{Path: path}, "rendering: %v", err)
	}
	c.doc.HTML = buf.Bytes()
	for _, m := range idAttr.FindAllSubmatch(c.doc.HTML, -1) {
		id := slices.Concat(m[1], m[2], m[3])
		c.doc.IDs = append(c.doc.IDs, html.UnescapeString(string(id)))
	}
	return c.doc
}

// idAttr matches an id attribute in rendered HTML, including raw HTML.
// Text is escaped, so an id in prose or code does not match.
var idAttr = regexp.MustCompile(`<[A-Za-z][^>]*?\sid=(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))`)

// plainText appends inline text without markup.
func plainText(b *bytes.Buffer, n ast.Node, src []byte) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch v := c.(type) {
		case *ast.Text:
			b.WriteString(v.Value.Value(src))
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.CodeSpan:
			b.WriteString(v.Value.Value(src))
		case *ast.RawHTML:
		case *mathNode:
			b.WriteString(v.tex)
		case *embedNode:
			b.WriteString(v.alt)
		default:
			plainText(b, c, src)
		}
	}
}

func moveChildren(from, to ast.Node) {
	for c := from.FirstChild(); c != nil; {
		next := c.NextSibling()
		from.RemoveChild(c)
		to.AppendChild(c)
		c = next
	}
}
