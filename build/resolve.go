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
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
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

// A link is the result of resolving a link or embed target.
type link struct {
	// file is nil if the target names no content file.
	file *content.File
	kind kind
	// fragment is the target's raw fragment.
	fragment    string
	hasFragment bool
	// reported says that the target does not resolve, and that a diagnostic
	// says so.
	reported bool
}

// kind is how a content file is published.
type kind int

const (
	// kindNone is for a target without a file, or whose URL the note may not
	// show.
	kindNone kind = iota
	kindNote
	kindImage
	kindFile
)

// lookup warns on missing or excluded targets. It reports an error for a
// target missing from a mount, so that a site cannot deploy without its
// photos, and for a note in a mount, which would publish as Markdown. It returns nil for those targets, which callers leave unchanged.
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
	case content.MissingFromMount, content.MountMissing:
		mount, _, _ := strings.Cut(decoded, "/")
		dest, _ := os.Readlink(filepath.Join(r.b.cfg.ContentRoot(), mount))
		if status == content.MountMissing {
			r.b.rep.Errorf(r.pos(line), "%q is in the mount %s, but its target %s is missing", target, mount, dest)
		} else {
			r.b.rep.Errorf(r.pos(line), "%q is not in the mount %s -> %s", target, mount, dest)
		}
		return nil
	}
	if f.Note == nil && strings.HasSuffix(f.Path, ".md") {
		r.b.rep.Errorf(r.pos(line), "%q is a note in a mount; only notes in %s/ itself are published", target, site.ContentDir)
		return nil
	}
	return f
}

func (r *resolver) image(f *content.File) (*images.Image, bool) {
	im, err := r.b.images.Image(images.File{
		Key:     f.Path,
		Name:    content.Name(f.Path),
		Source:  f.Source,
		Size:    f.Size,
		ModTime: f.ModTime,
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
func (l *link) withFragment(url string) string {
	if !l.hasFragment {
		return url
	}
	return url + "#" + l.fragment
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
	l := r.resolve(target, line)
	href := r.href(&l, target, line)
	switch {
	case !title || l.reported:
		return href, ""
	case l.file != nil && l.file.Note != nil:
		return href, l.file.Note.Title
	}
	r.b.rep.Errorf(r.pos(line), "link to %q has no text: only a link to a note takes the note's title", target)
	return href, ""
}

// resolve finds the content file that target, a link or embed target, names.
// It finds none for an external URL, a fragment alone, a site URL, which it
// queues for checking, and a content path that does not resolve, which it
// reports.
func (r *resolver) resolve(target string, line int) link {
	if target == "" || isExternal(target) {
		return link{}
	}
	pathPart, fragment, hasFragment := strings.Cut(target, "#")
	if pathPart == "" {
		return link{}
	}
	contentPath, ok := r.contentPath(pathPart)
	if !ok {
		// Site URLs may name outputs registered later; check them after publication.
		r.b.siteLinks = append(r.b.siteLinks, siteLink{pos: r.pos(line), target: target})
		return link{}
	}
	f := r.lookup(target, contentPath, line)
	if f == nil {
		return link{reported: true}
	}
	l := link{file: f, fragment: fragment, hasFragment: hasFragment}
	switch {
	case images.Supported(resource.Ext(f.Path)):
		// Images have content-addressed URLs, which reveal no secret.
		l.kind = kindImage
	case !r.visible(f, target, line):
		l.reported = true
	case f.Note != nil:
		l.kind = kindNote
	default:
		l.kind = kindFile
	}
	return l
}

// href returns the published URL of l, or target if there is none.
func (r *resolver) href(l *link, target string, line int) string {
	switch l.kind {
	case kindNote:
		return l.file.URL + r.fragmentHref(l.file.Path, l.fragment, line)
	case kindImage:
		if im, ok := r.image(l.file); ok {
			return l.withFragment(im.URL)
		}
	case kindFile:
		r.publish(l.file)
		return l.withFragment(l.file.URL)
	default:
		if fragment, ok := strings.CutPrefix(target, "#"); ok {
			r.fragmentHref(r.note.Path, fragment, line)
		}
	}
	return target
}

// Embed resolves target's media type and published URL.
func (r *resolver) Embed(target string, line int) markdown.Embed {
	l := r.resolve(target, line)
	switch l.kind {
	case kindNote:
		// Transclusion needs cycle detection, heading rules, and multiple bodies
		// in memory; the current pipeline handles one body at a time.
		r.b.rep.Warnf(r.pos(line), "note embed rendered as a link")
		return markdown.Embed{Kind: markdown.EmbedLink, URL: r.href(&l, target, line)}
	case kindImage:
		if im, ok := r.image(l.file); ok {
			return markdown.Embed{Kind: markdown.EmbedImage, URL: im.URL, Width: im.Width, Height: im.Height, Srcset: im.Srcset()}
		}
	case kindFile:
		// Ordinary URLs keep large media out of the hashing path.
		e := markdown.Embed{URL: r.href(&l, target, line)}
		switch resource.Ext(l.file.Path) {
		case ".mp4", ".webm", ".mov":
			e.Kind = markdown.EmbedVideo
		case ".mp3", ".m4a", ".ogg", ".flac", ".wav":
			e.Kind = markdown.EmbedAudio
		case ".pdf":
			e.Kind = markdown.EmbedPDF
		default:
			r.b.rep.Warnf(r.pos(line), "embed of %q rendered as a link: the file is not a JPEG, PNG, GIF, or SVG image, a video, audio, or a PDF", target)
			e.Kind = markdown.EmbedLink
		}
		return e
	}
	return markdown.Embed{Kind: markdown.EmbedUnchanged}
}
