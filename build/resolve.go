package build

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/garyburd/vaultsite/content"
	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/images"
	"github.com/garyburd/vaultsite/markdown"
)

// A fragLink retains a note fragment for checking after all notes render.
type fragLink struct {
	pos      diag.Pos
	target   string // content path of the note linked to
	fragment string // decoded, as the author wrote it
}

// A siteLink retains a site URL for checking after publication.
type siteLink struct {
	pos    diag.Pos
	target string
}

type resolver struct {
	b    *builder
	note *content.Note
	name string // the note as diagnostics give it
}

var scheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

func isExternal(target string) bool {
	return strings.HasPrefix(target, "//") || scheme.MatchString(target)
}

func (r *resolver) pos(line int) diag.Pos {
	return diag.Pos{Path: r.name, Line: line}
}

// contentPath returns the content path, still percent-encoded, that the
// path part of a link names, or false for a site URL. A path that starts
// with "/" is relative to the content directory, and names content when it
// names a note or a file in the index or a mount; otherwise it is a site
// URL. Any other path is relative to the linking note's directory.
func (r *resolver) contentPath(pathPart string) (string, bool) {
	rest, rooted := strings.CutPrefix(pathPart, "/")
	if !rooted {
		return path.Join(path.Dir(r.note.Path), pathPart), true
	}
	decoded, err := url.PathUnescape(rest)
	if err != nil {
		return "", false
	}
	// A link to a missing note is a missing note, not a site URL: no URL
	// ends in .md.
	if strings.HasSuffix(decoded, ".md") {
		return rest, true
	}
	if _, status := r.b.index.Lookup(decoded); status != content.Missing {
		return rest, true
	}
	return "", false
}

// fragmentHref returns a fragment URL and queues validation until all notes
// render. A fragment names an HTML ID in the target note.
func (r *resolver) fragmentHref(target, raw string, line int) string {
	if raw == "" {
		return ""
	}
	frag, err := url.PathUnescape(raw)
	if err != nil {
		frag = raw
	}
	r.b.fragLinks = append(r.b.fragLinks, fragLink{pos: r.pos(line), target: target, fragment: frag})
	return "#" + raw
}

// lookup warns on missing or excluded targets, and reports an error for a
// target missing from a mount, so that a site cannot deploy without its
// photos. It returns nil for those targets, which callers leave unchanged.
func (r *resolver) lookup(target, pathPart string, line int) *content.File {
	decoded, err := url.PathUnescape(pathPart)
	if err != nil {
		r.b.rep.Warnf(r.pos(line), "unresolved link %q: %v", target, err)
		return nil
	}
	f, status := r.b.index.Lookup(decoded)
	switch status {
	case content.Excluded:
		r.b.rep.Warnf(r.pos(line), "link to excluded path %q", target)
		return nil
	case content.Missing:
		r.b.rep.Warnf(r.pos(line), "unresolved link %q", target)
		return nil
	case content.MissingFromMount:
		mount, _, _ := strings.Cut(decoded, "/")
		link := filepath.Join(r.b.cfg.ContentRoot(), mount)
		dest, _ := os.Readlink(link)
		if _, err := os.Stat(link); err != nil {
			r.b.rep.Errorf(r.pos(line), "%q is in the mount %s, but its target %s is missing", target, mount, dest)
		} else {
			r.b.rep.Errorf(r.pos(line), "%q is not in the mount %s -> %s", target, mount, dest)
		}
		return nil
	}
	return f
}

func ext(contentPath string) string {
	return strings.ToLower(path.Ext(contentPath))
}

func isImage(e string) bool {
	switch e {
	case ".jpg", ".jpeg", ".png", ".gif", ".svg":
		return true
	}
	return false
}

func (r *resolver) image(f *content.File) (*images.Image, bool) {
	im, err := r.b.images.Image(images.File{
		Key:     f.Path,
		Name:    content.Name(f.Path),
		Source:  f.Source,
		Size:    f.Size,
		ModTime: f.ModTime.UnixNano(),
	})
	if err != nil {
		r.b.rep.Error(diag.Pos{Path: content.Name(f.Path)}, err)
		return nil, false
	}
	return im, true
}

// publish registers a referenced content file once per build.
func (r *resolver) publish(f *content.File) {
	if r.b.published[f.Path] {
		return
	}
	r.b.published[f.Path] = true
	r.b.addFile(content.Name(f.Path), f.URL, f.Source, f.Size, f.ModTime)
}

// withFragment preserves raw fragments, such as PDF page numbers and SVG views.
func withFragment(url, raw string, has bool) string {
	if !has {
		return url
	}
	return url + "#" + raw
}

// visible reports an error for a link whose target, at a protected URL, is
// not visible from the note: the link would publish the URL.
func (r *resolver) visible(f *content.File, target string, line int) bool {
	if f.Protection.VisibleFrom(r.note.URL) {
		return true
	}
	r.b.rep.Errorf(r.pos(line), "link to %q would publish its secret URL: only a page under that URL can link to it", target)
	return false
}

// Link returns target's published URL, leaving unresolved targets
// unchanged. With title, it also returns the title of the note target
// names, reporting an error when target is not a note.
func (r *resolver) Link(target string, line int, title bool) (string, string) {
	href, f := r.link(target, line)
	if !title {
		return href, ""
	}
	if f != nil && f.Note != nil {
		return href, f.Note.Title
	}
	// A content path that did not resolve was reported already.
	isContent := false
	if pathPart, _, _ := strings.Cut(target, "#"); pathPart != "" && !isExternal(target) {
		_, isContent = r.contentPath(pathPart)
	}
	if f != nil || !isContent {
		r.b.rep.Errorf(r.pos(line), "link to %q has no text: only a link to a note takes the note's title", target)
	}
	return href, ""
}

// resolve returns the content file that target, a link or embed target,
// names, and target's raw fragment. It returns a nil file for an external
// URL, a fragment alone, a site URL, which it queues for checking, and a
// content path that does not resolve, which it reports.
func (r *resolver) resolve(target string, line int) (f *content.File, raw string, hasFrag bool) {
	if target == "" || isExternal(target) {
		return nil, "", false
	}
	pathPart, raw, hasFrag := strings.Cut(target, "#")
	if pathPart == "" {
		return nil, "", false
	}
	contentPath, ok := r.contentPath(pathPart)
	if !ok {
		// Site URLs may name outputs registered later; check them after publication.
		r.b.siteLinks = append(r.b.siteLinks, siteLink{pos: r.pos(line), target: target})
		return nil, "", false
	}
	return r.lookup(target, contentPath, line), raw, hasFrag
}

// link returns target's published URL and, for a content path, its file.
// A target that does not resolve stays unchanged and has no file.
func (r *resolver) link(target string, line int) (string, *content.File) {
	if frag, ok := strings.CutPrefix(target, "#"); ok {
		if href := r.fragmentHref(r.note.Path, frag, line); href != "" {
			return href, nil
		}
		return target, nil
	}
	f, raw, hasFrag := r.resolve(target, line)
	if f == nil {
		return target, nil
	}
	switch e := ext(f.Path); {
	case !isImage(e) && !r.visible(f, target, line):
		return target, f
	case f.Note != nil:
		return f.URL + r.fragmentHref(f.Path, raw, line), f
	case isImage(e):
		im, ok := r.image(f)
		if !ok {
			return target, f
		}
		return withFragment(im.URL, raw, hasFrag), f
	default:
		r.publish(f)
		return withFragment(f.URL, raw, hasFrag), f
	}
}

// Embed resolves target's media type and published URL.
func (r *resolver) Embed(target string, line int) markdown.Embed {
	unchanged := markdown.Embed{Kind: markdown.EmbedUnchanged}
	f, raw, hasFrag := r.resolve(target, line)
	if f == nil {
		return unchanged
	}
	switch e := ext(f.Path); {
	case !isImage(e) && !r.visible(f, target, line):
		return unchanged
	case f.Note != nil:
		// Transclusion needs cycle detection, heading rules, and multiple bodies
		// in memory; the current pipeline handles one body at a time.
		r.b.rep.Warnf(r.pos(line), "note embed rendered as a link")
		return markdown.Embed{Kind: markdown.EmbedLink, URL: f.URL + r.fragmentHref(f.Path, raw, line)}
	case isImage(e):
		im, ok := r.image(f)
		if !ok {
			return unchanged
		}
		return markdown.Embed{Kind: markdown.EmbedImage, URL: im.URL, Width: im.Width, Height: im.Height, Srcset: im.Srcset()}
	}

	// Ordinary URLs keep large media out of the hashing path.
	r.publish(f)
	url := withFragment(f.URL, raw, hasFrag)
	switch ext(f.Path) {
	case ".mp4", ".webm", ".mov":
		return markdown.Embed{Kind: markdown.EmbedVideo, URL: url}
	case ".mp3", ".m4a", ".ogg", ".flac", ".wav":
		return markdown.Embed{Kind: markdown.EmbedAudio, URL: url}
	case ".pdf":
		return markdown.Embed{Kind: markdown.EmbedPDF, URL: url}
	}
	r.b.rep.Warnf(r.pos(line), "embed of %q rendered as a link: the file is not a JPEG, PNG, GIF, or SVG image, a video, audio, or a PDF", target)
	return markdown.Embed{Kind: markdown.EmbedLink, URL: url}
}
