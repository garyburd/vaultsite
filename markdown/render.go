package markdown

import (
	"io"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/renderer"
	"github.com/yuin/goldmark/v2/renderer/html"
	"github.com/yuin/goldmark/v2/util"
)

var (
	kindEmbed   = ast.NewNodeKind("Embed")
	kindFigure  = ast.NewNodeKind("Figure")
	kindCaption = ast.NewNodeKind("FigureCaption")
)

// block is a block node with no data beyond its kind.
type block struct {
	ast.BaseBlock
	kind ast.NodeKind
}

func (n *block) Kind() ast.NodeKind          { return n.kind }
func (n *block) Dump(_ []byte) *ast.NodeDump { return ast.NewNodeDump(n, nil) }

func newBlock(kind ast.NodeKind) *block {
	n := &block{kind: kind}
	n.Init(n)
	return n
}

// figureNode holds a tile or nested gallery figures, then an optional caption.
type figureNode struct {
	ast.BaseBlock
	gallery bool
	// ratio is the tile's aspect ratio, or "" if unknown. CSS needs it on the
	// figure because a child's property cannot size its parent.
	ratio string
}

func (n *figureNode) Kind() ast.NodeKind          { return kindFigure }
func (n *figureNode) Dump(_ []byte) *ast.NodeDump { return ast.NewNodeDump(n, nil) }

// embedNode is an ![alt](target) resolved to a media type and URL.
type embedNode struct {
	ast.BaseInline
	embed  Embed
	target string // as written in the note
	alt    string
	title  string
	// tile wraps a leading figure image in a link to its original.
	tile bool
}

func (n *embedNode) Kind() ast.NodeKind          { return kindEmbed }
func (n *embedNode) Dump(_ []byte) *ast.NodeDump { return ast.NewNodeDump(n, nil) }

func (n *embedNode) isImage() bool {
	return n.embed.Kind == EmbedImage || n.embed.Kind == EmbedUnchanged
}

// ratio returns the image's width/height to four decimal places, or "" if its size is unknown.
func (n *embedNode) ratio() string {
	e := n.embed
	if e.Kind != EmbedImage || e.Width <= 0 || e.Height <= 0 {
		return ""
	}
	return strconv.FormatFloat(float64(e.Width)/float64(e.Height), 'f', 4, 64)
}

func (n *embedNode) src() string {
	if n.embed.Kind == EmbedUnchanged {
		return n.target
	}
	return n.embed.URL
}

// escapeAttr escapes s for a double-quoted attribute value.
var escapeAttr = strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;").Replace

// escapeText escapes s for text content.
var escapeText = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace

func writeID(w util.BufWriter, src []byte, n ast.Node) {
	if v, ok := n.Attribute("id"); ok {
		_, _ = w.WriteString(` id="`)
		_, _ = w.WriteString(escapeAttr(v.Value(src)))
		_ = w.WriteByte('"')
	}
}

type rendererExtension struct{}

func (rendererExtension) RendererOptions(*html.Config) []html.Option {
	return []html.Option{html.WithNodeRenderers(map[ast.NodeKind]html.NodeRenderer{
		kindEmbed:   html.NodeRendererFunc(renderEmbed),
		kindFigure:  html.NodeRendererFunc(renderFigure),
		kindCaption: html.NodeRendererFunc(renderCaption),
		// Preserve resolved URLs and unresolved targets without URL re-encoding.
		ast.KindLink: html.NodeRendererFunc(renderLink),
	})}
}

func renderLink(writer io.Writer, src []byte, node ast.Node, entering bool, _ renderer.Context) (ast.WalkStatus, error) {
	w := writer.(util.BufWriter)
	if !entering {
		_, _ = w.WriteString("</a>")
		return ast.WalkContinue, nil
	}
	n := node.(*ast.Link)
	_, _ = w.WriteString(`<a href="`)
	_, _ = w.WriteString(escapeAttr(n.Destination.Value(src)))
	_ = w.WriteByte('"')
	if !n.Title.IsEmpty() {
		_, _ = w.WriteString(` title="`)
		_, _ = w.WriteString(escapeAttr(n.Title.Value(src)))
		_ = w.WriteByte('"')
	}
	_ = w.WriteByte('>')
	return ast.WalkContinue, nil
}

func renderEmbed(writer io.Writer, _ []byte, node ast.Node, entering bool, _ renderer.Context) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkSkipChildren, nil
	}
	w := writer.(util.BufWriter)
	n := node.(*embedNode)
	attr := func(name, value string) {
		_ = w.WriteByte(' ')
		_, _ = w.WriteString(name)
		_, _ = w.WriteString(`="`)
		_, _ = w.WriteString(escapeAttr(value))
		_ = w.WriteByte('"')
	}
	title := func() {
		if n.title != "" {
			attr("title", n.title)
		}
	}
	e := n.embed

	switch e.Kind {
	case EmbedImage, EmbedUnchanged:
		if n.tile {
			_, _ = w.WriteString("<a")
			attr("href", n.src())
			_ = w.WriteByte('>')
		}
		_, _ = w.WriteString("<img")
		attr("src", n.src())
		ratio := n.ratio() // empty if the size is unknown
		if ratio != "" {
			if e.Srcset != "" {
				attr("srcset", e.Srcset)
			}
			attr("width", strconv.Itoa(e.Width))
			attr("height", strconv.Itoa(e.Height))
		}
		attr("alt", n.alt)
		title()
		if e.Kind == EmbedImage {
			if ratio != "" && e.Srcset != "" {
				attr("sizes", "auto, 100vw")
			}
			attr("loading", "lazy")
			if ratio != "" {
				attr("style", "--aspect-ratio: "+ratio)
			}
		}
		_ = w.WriteByte('>')
		if n.tile {
			_, _ = w.WriteString("</a>\n")
		}

	case EmbedVideo, EmbedAudio:
		tag := "audio"
		if e.Kind == EmbedVideo {
			tag = "video"
		}
		_, _ = w.WriteString("<" + tag + " controls")
		if e.Kind == EmbedVideo {
			attr("preload", "metadata")
		}
		attr("src", e.URL)
		title()
		_ = w.WriteByte('>')
		_, _ = w.WriteString(escapeText(n.alt))
		_, _ = w.WriteString("</" + tag + ">")

	case EmbedPDF, EmbedLink:
		_, _ = w.WriteString("<a")
		attr("href", e.URL)
		if e.Kind == EmbedPDF {
			attr("class", "embed-pdf")
		}
		title()
		_ = w.WriteByte('>')
		text := n.alt
		if text == "" {
			text = fileName(n.target)
		}
		_, _ = w.WriteString(escapeText(text))
		_, _ = w.WriteString("</a>")
	}
	return ast.WalkSkipChildren, nil
}

func renderFigure(writer io.Writer, src []byte, node ast.Node, entering bool, _ renderer.Context) (ast.WalkStatus, error) {
	w := writer.(util.BufWriter)
	if entering {
		n := node.(*figureNode)
		_, _ = w.WriteString("<figure")
		if n.gallery {
			_, _ = w.WriteString(` class="gallery"`)
		}
		writeID(w, src, node)
		if n.ratio != "" {
			_, _ = w.WriteString(` style="--aspect-ratio: ` + n.ratio + `"`)
		}
		_, _ = w.WriteString(">\n")
	} else {
		_, _ = w.WriteString("</figure>\n")
	}
	return ast.WalkContinue, nil
}

func renderCaption(writer io.Writer, _ []byte, _ ast.Node, entering bool, _ renderer.Context) (ast.WalkStatus, error) {
	w := writer.(util.BufWriter)
	if entering {
		_, _ = w.WriteString("<figcaption>")
	} else {
		_, _ = w.WriteString("</figcaption>\n")
	}
	return ast.WalkContinue, nil
}
