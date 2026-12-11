package markdown

import (
	"bytes"
	"net/url"
	"path"
	"strings"

	"github.com/yuin/goldmark/v2/ast"
	"github.com/yuin/goldmark/v2/text"

	"github.com/garyburd/vaultsite/diag"
)

func ownedText(s string) *ast.Text {
	return ast.NewText(text.NewSingleLineValueFromString(s, text.IdentityDecoder))
}

// collect returns descendants of type T, including root if it matches.
func collect[T ast.Node](root ast.Node) []T {
	// Collect before editing: mutating the tree during ast.Walk is unsafe.
	var out []T
	_ = ast.Walk(root, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if v, ok := n.(T); ok && entering {
			out = append(out, v)
		}
		return ast.WalkContinue, nil
	})
	return out
}

// linksAndEmbeds resolves links and embeds. A link with empty text, such
// as [](articles/azt.md), shows the title of the note it links to.
func (c *conversion) linksAndEmbeds(root ast.Node) {
	if c.resolver == nil {
		return
	}
	for _, l := range collect[*ast.Link](root) {
		empty := isEmptyLink(l, c.src)
		href, title := c.resolver.Link(l.Destination.Value(c.src), c.line(l.Pos()), empty)
		l.Destination = text.NewSingleLineValueFromString(href, text.IdentityDecoder)
		if empty && title != "" {
			l.RemoveChildren()
			l.AppendChild(ownedText(title))
		}
	}
	for _, img := range collect[*ast.Image](root) {
		target := img.Destination.Value(c.src)
		var alt bytes.Buffer
		plainText(&alt, img, c.src)
		e := c.resolver.Embed(target, c.line(img.Pos()))
		n := &embedNode{
			embed:  e,
			target: target,
			alt:    alt.String(),
			title:  img.Title.Value(c.src),
		}
		n.Init(n)
		img.Parent().ReplaceChild(img, n)
	}
}

// isEmptyLink reports whether l has no text. goldmark gives [](x) one
// empty text node.
func isEmptyLink(l *ast.Link, src []byte) bool {
	for n := l.FirstChild(); n != nil; n = n.NextSibling() {
		t, ok := n.(*ast.Text)
		if !ok || t.Value.Value(src) != "" {
			return false
		}
	}
	return true
}

// fileName supplies decoded fallback text for an embed link without alt text.
func fileName(target string) string {
	if i := strings.IndexAny(target, "#?"); i >= 0 {
		target = target[:i]
	}
	if d, err := url.PathUnescape(target); err == nil {
		target = d
	}
	return path.Base(target)
}

func isBlankText(n ast.Node, src []byte) bool {
	t, ok := n.(*ast.Text)
	return ok && strings.TrimSpace(t.Value.Value(src)) == ""
}

func leadsWithImage(n ast.Node) bool {
	e, ok := n.FirstChild().(*embedNode)
	return ok && e.isImage()
}

// figure turns n's leading image into a linked tile and its remaining content
// into a caption. n must start with an image.
func (c *conversion) figure(n ast.Node) *figureNode {
	fig := &figureNode{}
	fig.Init(fig)

	e := n.FirstChild().(*embedNode)
	e.tile = true
	fig.ratio = e.ratio()
	n.RemoveChild(e)
	fig.AppendChild(e)

	for n.FirstChild() != nil && isBlankText(n.FirstChild(), c.src) {
		n.RemoveChild(n.FirstChild())
	}
	if n.FirstChild() != nil {
		c.caption(n, fig)
	}
	return fig
}

// caption moves the inlines of n into a caption at the end of fig.
func (c *conversion) caption(n ast.Node, fig ast.Node) {
	if t, ok := n.FirstChild().(*ast.Text); ok {
		v := t.Value.Value(c.src)
		if s := strings.TrimLeft(v, " \t"); s != v {
			t.Value = text.NewSingleLineValueFromString(s, text.IdentityDecoder)
		}
	}
	caption := newBlock(kindCaption)
	moveChildren(n, caption)
	fig.AppendChild(caption)
}

// galleryItems returns l's paragraphs if each starts with an image.
// The last may be a text-only gallery caption. Other lists return nil.
func galleryItems(l *ast.List) (items []ast.Node, captioned bool) {
	for li := l.FirstChild(); li != nil; li = li.NextSibling() {
		b := li.FirstChild()
		if b == nil || b != li.LastChild() {
			return nil, false
		}
		if _, ok := b.(*ast.Paragraph); !ok {
			return nil, false
		}
		if !leadsWithImage(b) {
			if li.NextSibling() != nil || items == nil {
				return nil, false
			}
			captioned = true
		}
		items = append(items, b)
	}
	return items, captioned
}

// gallery replaces a list of images with nested figures and captions.
func (c *conversion) gallery(root ast.Node, l *ast.List) {
	items, captioned := galleryItems(l)
	if items == nil {
		return
	}
	outer := &figureNode{gallery: true}
	outer.Init(outer)
	for i, b := range items {
		if captioned && i == len(items)-1 {
			c.caption(b, outer)
			break
		}
		outer.AppendChild(c.figure(b))
	}
	root.ReplaceChild(l, outer)
}

// downloadAll appends the download-all button when the note has a figure image.
func (c *conversion) downloadAll(root ast.Node) {
	for _, e := range collect[*embedNode](root) {
		if e.tile {
			root.AppendChild(newBlock(kindDownloadAll))
			return
		}
	}
	c.rep.Warnf(diag.Pos{Path: c.path, Line: c.first}, "vaultsite.download-all is true, but the note has no figure images")
}

// figures converts top-level image paragraphs and lists to figures and galleries.
func (c *conversion) figures(root ast.Node) {
	var blocks []ast.Node
	for n := root.FirstChild(); n != nil; n = n.NextSibling() {
		blocks = append(blocks, n)
	}
	for _, n := range blocks {
		switch n := n.(type) {
		case *ast.Paragraph:
			if leadsWithImage(n) {
				root.ReplaceChild(n, c.figure(n))
			}
		case *ast.List:
			c.gallery(root, n)
		}
	}
}
