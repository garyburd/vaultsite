// Command migrate converts an Obsidian-vault site to the plain site layout,
// in place, once. It is temporary: remove it after the sites are migrated.
//
// Usage:
//
//	go run ./migrate -archive /path/to/photos vault...
//	go run ./migrate -galleries site...
//
// For each vault, migrate moves the site directory's files to the vault
// root, moves notes to content/ at the paths their permalinks gave, and
// rewrites front matter and links. In image-grid notes, each run of figures
// becomes a list of images, a gallery. Full-size photos and their
// thumbnails are copied into the archive, which gets a manifest built from
// the gallery notes, and content/photos is linked to it. Obsidian files,
// .base files, thumbnails, and full-size photos are deleted. Nothing is
// committed.
//
// With -galleries, migrate converts the gallery notes of sites migrated
// before galleries became lists: in each note with vaultsite-gallery: true,
// it removes that property and turns each run of figures into a list.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/garyburd/vaultsite/markdown"
)

func main() {
	archive := flag.String("archive", "", "photo archive `directory` to create")
	galleries := flag.Bool("galleries", false, "convert gallery notes of migrated sites to lists")
	flag.Parse()
	if *galleries && flag.NArg() > 0 {
		for _, s := range flag.Args() {
			if err := convertGalleryNotes(s); err != nil {
				log.Fatalf("%s: %v", s, err)
			}
		}
		return
	}
	if *archive == "" || flag.NArg() == 0 {
		log.Fatal("usage: migrate -archive dir vault... | migrate -galleries site...")
	}
	a := &archiveWriter{dir: *archive}
	for _, v := range flag.Args() {
		if err := migrate(v, a); err != nil {
			log.Fatalf("%s: %v", v, err)
		}
	}
	if err := a.finish(); err != nil {
		log.Fatal(err)
	}
}

// A note is a Markdown file being moved.
type note struct {
	old, new string // vault path and content path
	title    string
	front    []string // front matter lines without delimiters
	hasFront bool
	body     string
	errorURL string // the permalink of a note that becomes a template
	gallery  bool
	lrPath   string // lightroom-path
}

var (
	photoLink = regexp.MustCompile(`\[!\[([^\]]*)\]\(([^)\s]+)\)\]\(vaultsite-fullsize:([a-z0-9-]+)/([0-9a-f]{2})/([0-9a-f]{32})\)`)
	link      = regexp.MustCompile(`(!?)\[([^\]]*)\]\(([^)\s]+)\)`)
	safeName  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func migrate(vault string, a *archiveWriter) error {
	vault, err := filepath.Abs(vault)
	if err != nil {
		return err
	}
	siteDir := ""
	for _, name := range []string{".vaultsite.nosync", ".vaultsite"} {
		if fi, err := os.Stat(filepath.Join(vault, name)); err == nil && fi.IsDir() {
			siteDir = filepath.Join(vault, name)
		}
	}
	if siteDir == "" {
		return errors.New("no site directory")
	}
	content := filepath.Join(vault, "content")
	if _, err := os.Stat(content); err == nil {
		return errors.New("content/ exists: already migrated")
	}

	// Collect the vault's files.
	var notes []*note
	var files []string // other files, as vault paths
	var bases []string // Obsidian bases, deleted
	err = filepath.WalkDir(vault, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(vault, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		switch path.Ext(rel) {
		case ".md":
			n, err := readNote(vault, rel)
			if err != nil {
				return err
			}
			notes = append(notes, n)
		case ".base":
			bases = append(bases, rel)
		default:
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return err
	}

	byOld := make(map[string]*note)
	for _, n := range notes {
		byOld[n.old] = n
	}
	thumbs := make(map[string]string) // photo path in the archive to the thumbnail it replaces
	for _, n := range notes {
		if err := n.rewrite(byOld, thumbs, a); err != nil {
			return fmt.Errorf("%s: %v", n.old, err)
		}
	}

	// Site files move to the root.
	for _, name := range []string{"site.yaml", "templates", "assets", "static", "state"} {
		from := filepath.Join(siteDir, name)
		if _, err := os.Stat(from); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := os.Rename(from, filepath.Join(vault, name)); err != nil {
			return err
		}
	}
	if err := editSiteYAML(filepath.Join(vault, "site.yaml")); err != nil {
		return err
	}

	// Photos go to the archive before their sources are deleted.
	for photo, thumb := range thumbs {
		service, rest, _ := strings.Cut(photo, "/")
		if err := a.copy(filepath.Join(siteDir, "fullsize", service, filepath.FromSlash(rest)), rest); err != nil {
			return err
		}
		if err := a.copy(filepath.Join(vault, filepath.FromSlash(thumb)), strings.TrimSuffix(rest, ".jpg")+".thumb.jpg"); err != nil {
			return err
		}
	}

	for _, n := range notes {
		if err := n.write(vault); err != nil {
			return fmt.Errorf("%s: %v", n.old, err)
		}
	}
	for _, f := range bases {
		if err := os.Remove(filepath.Join(vault, f)); err != nil {
			return err
		}
	}
	for _, f := range files {
		if strings.Contains(f, "/Attachments/thumbs/") {
			if err := os.Remove(filepath.Join(vault, f)); err != nil {
				return err
			}
			continue
		}
		for _, seg := range strings.Split(f, "/") {
			if !safeName.MatchString(seg) {
				return fmt.Errorf("%s: name is not URL-safe", f)
			}
		}
		if err := move(filepath.Join(vault, f), filepath.Join(content, f)); err != nil {
			return err
		}
	}
	if len(thumbs) > 0 {
		if err := os.Symlink(a.dir, filepath.Join(content, "photos")); err != nil {
			return err
		}
	}

	// Remove what the new layout doesn't use.
	for _, name := range []string{".obsidian", ".obscura-staging"} {
		if err := os.RemoveAll(filepath.Join(vault, name)); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(siteDir); err != nil {
		return err
	}
	if err := removeOld(vault); err != nil {
		return err
	}
	return editGitignore(filepath.Join(vault, ".gitignore"))
}

func readNote(vault, rel string) (*note, error) {
	data, err := os.ReadFile(filepath.Join(vault, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	n := &note{old: rel}
	s := string(data)
	if rest, ok := strings.CutPrefix(s, "---\n"); ok {
		i := strings.Index(rest, "\n---")
		if i < 0 {
			return nil, fmt.Errorf("%s: no closing ---", rel)
		}
		n.hasFront = true
		n.front = strings.Split(rest[:i], "\n")
		rest = rest[i+len("\n---"):]
		rest = strings.TrimPrefix(rest, "\n")
		s = rest
	}
	n.body = s

	permalink := ""
	var front []string
	for i := 0; i < len(n.front); i++ {
		line := n.front[i]
		key, value, _ := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		switch key {
		case "title":
			n.title = unquote(value)
		case "permalink", "vaultsite-permalink":
			permalink = unquote(value)
			continue
		case "lightroom-path":
			n.lrPath = unquote(value)
			continue
		case "lightroom-collection":
			continue
		case "cssclasses":
			for i+1 < len(n.front) && strings.HasPrefix(n.front[i+1], " ") {
				i++
				if strings.Contains(n.front[i], "image-grid") {
					n.gallery = true
				}
			}
			if strings.Contains(value, "image-grid") {
				n.gallery = true
			}
			continue
		}
		front = append(front, line)
	}
	if n.title == "" {
		n.title = strings.TrimSuffix(path.Base(rel), ".md")
		front = append([]string{"title: " + quote(n.title)}, front...)
	}
	n.front = front

	switch {
	case permalink == "":
		n.new = rel
	case permalink == "/":
		n.new = "index.md"
	case strings.HasSuffix(permalink, "/"):
		n.new = strings.TrimPrefix(permalink, "/")
		n.new = strings.TrimSuffix(n.new, "/") + ".md"
	case strings.HasSuffix(permalink, ".html"):
		n.errorURL = permalink
	default:
		return nil, fmt.Errorf("%s: permalink %q has no content path", rel, permalink)
	}
	if n.new != "" {
		for _, seg := range strings.Split(n.new, "/") {
			if !safeName.MatchString(seg) {
				return nil, fmt.Errorf("%s: content path %s is not URL-safe; give it a permalink", rel, n.new)
			}
		}
	}
	return n, nil
}

// rewrite converts photo links and note links in the body, and records
// photos for the archive.
func (n *note) rewrite(byOld map[string]*note, thumbs map[string]string, a *archiveWriter) error {
	var photos []string
	lines := strings.Split(n.body, "\n")
	for i, line := range lines {
		line = photoLink.ReplaceAllStringFunc(line, func(m string) string {
			sm := photoLink.FindStringSubmatch(m)
			alt, thumb, service, xx, id := sm[1], sm[2], sm[3], sm[4], sm[5]
			rest := xx + "/" + id + ".jpg"
			thumbs[service+"/"+rest] = thumb
			photos = append(photos, rest)
			// The caption is the rest of the paragraph.
			var caption []string
			for _, l := range lines[i+1:] {
				if strings.TrimSpace(l) == "" {
					break
				}
				caption = append(caption, strings.TrimSpace(l))
			}
			a.photo(rest, strings.Join(caption, " "))
			return "![" + alt + "](photos/" + rest + ")"
		})
		lines[i] = line
	}
	n.body = strings.Join(lines, "\n")
	if n.gallery {
		body, err := galleryLists(n.body)
		if err != nil {
			return err
		}
		n.body = body
	}
	if n.lrPath != "" {
		a.collection(n.lrPath, photos)
	}

	var err error
	n.body = link.ReplaceAllStringFunc(n.body, func(m string) string {
		sm := link.FindStringSubmatch(m)
		bang, text, target := sm[1], sm[2], sm[3]
		if strings.HasPrefix(target, "photos/") || strings.Contains(target, ":") || strings.HasPrefix(target, "/") {
			return m
		}
		p, frag, hasFrag := strings.Cut(target, "#")
		if hasFrag {
			heading, e := url.PathUnescape(frag)
			if e != nil {
				err = e
				return m
			}
			frag = markdown.Slug(heading)
		}
		if p == "" {
			return bang + "[" + text + "](#" + frag + ")"
		}
		decoded, e := url.PathUnescape(p)
		if e != nil {
			err = e
			return m
		}
		var newPath string
		var title string
		if t := byOld[decoded]; t != nil {
			if t.new == "" {
				err = fmt.Errorf("link to %s, which becomes a template", decoded)
				return m
			}
			newPath, title = t.new, t.title
		} else {
			newPath = decoded
		}
		out := newPath
		if hasFrag {
			out += "#" + frag
		}
		if bang == "" && title != "" && text == title {
			text = ""
		}
		return bang + "[" + text + "](" + out + ")"
	})
	return err
}

// galleryLists turns each run of top-level figures in body, paragraphs
// that start with an image, into a list of images, which renders as the
// gallery that the run made in an image-grid note.
func galleryLists(body string) (string, error) {
	lines := strings.Split(body, "\n")
	// Paragraph chunks: line ranges between blank lines, with fenced code
	// kept whole.
	type chunk struct {
		start, end int
		figure     bool
	}
	var chunks []chunk
	for i := 0; i < len(lines); {
		if strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		c := chunk{start: i, figure: strings.HasPrefix(lines[i], "![")}
		fence := ""
		for ; i < len(lines); i++ {
			l := lines[i]
			t := strings.TrimSpace(l)
			if fence == "" && t == "" {
				break
			}
			if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
				if fence == "" {
					fence = t[:3]
				} else if strings.HasPrefix(t, fence) {
					fence = ""
				}
				if c.figure {
					return "", fmt.Errorf("line %d: code in a figure paragraph", i+1)
				}
			}
			// A figure's later lines must continue its paragraph, except that
			// a heading ends it.
			if c.figure && i > c.start && atxHeading.MatchString(l) {
				break
			}
			if c.figure && i > c.start && interrupts.MatchString(l) {
				return "", fmt.Errorf("line %d: %q may end the figure paragraph", i+1, l)
			}
		}
		c.end = i
		chunks = append(chunks, c)
	}

	var out []string
	next := 0 // next line of lines to copy
	for i := 0; i < len(chunks); {
		if !chunks[i].figure {
			i++
			continue
		}
		out = append(out, lines[next:chunks[i].start]...)
		for ; i < len(chunks) && chunks[i].figure; i++ {
			c := chunks[i]
			out = append(out, "- "+lines[c.start])
			for _, l := range lines[c.start+1 : c.end] {
				out = append(out, "  "+strings.TrimLeft(l, " \t"))
			}
			next = c.end
		}
		if next < len(lines) && strings.TrimSpace(lines[next]) != "" {
			out = append(out, "")
		}
	}
	out = append(out, lines[next:]...)
	return strings.Join(out, "\n"), nil
}

var atxHeading = regexp.MustCompile(`^\s{0,3}#{1,6}(\s|$)`)

// interrupts matches lines that could start a block or a setext heading
// underline rather than continue a paragraph.
var interrupts = regexp.MustCompile(`^\s{0,3}([-*+]\s|\d+[.)]\s|#|>|<|=+\s*$|-+\s*$|\*\*\*)`)

// convertGalleryNotes converts the gallery notes in site's content/.
func convertGalleryNotes(site string) error {
	n := 0
	err := filepath.WalkDir(filepath.Join(site, "content"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".md" {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rest, ok := strings.CutPrefix(string(data), "---\n")
		if !ok {
			return nil
		}
		front, body, ok := strings.Cut(rest, "\n---\n")
		if !ok {
			return fmt.Errorf("%s: no closing ---", p)
		}
		var kept []string
		gallery := false
		for _, l := range strings.Split(front, "\n") {
			if strings.TrimSpace(l) == "vaultsite-gallery: true" {
				gallery = true
				continue
			}
			kept = append(kept, l)
		}
		if !gallery {
			return nil
		}
		body, err = galleryLists(body)
		if err != nil {
			return fmt.Errorf("%s: %v", p, err)
		}
		n++
		return os.WriteFile(p, []byte("---\n"+strings.Join(kept, "\n")+"\n---\n"+body), 0o644)
	})
	log.Printf("%s: converted %d gallery notes", site, n)
	return err
}

func (n *note) write(vault string) error {
	if err := os.Remove(filepath.Join(vault, filepath.FromSlash(n.old))); err != nil {
		return err
	}
	if n.errorURL != "" {
		return n.writeTemplate(vault)
	}
	var b strings.Builder
	b.WriteString("---\n")
	for _, l := range n.front {
		b.WriteString(l + "\n")
	}
	b.WriteString("---\n")
	b.WriteString(n.body)
	p := filepath.Join(vault, "content", filepath.FromSlash(n.new))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if _, err := os.Stat(p); err == nil {
		return fmt.Errorf("%s exists", n.new)
	}
	return os.WriteFile(p, []byte(b.String()), 0o644)
}

// writeTemplate turns a note published at an .html URL, such as an error
// page, into a template that _build.tmpl renders. Its body must be plain
// paragraphs.
func (n *note) writeTemplate(vault string) error {
	name := path.Base(n.errorURL)
	var paras []string
	for _, p := range strings.Split(strings.TrimSpace(n.body), "\n\n") {
		if strings.ContainsAny(p, "[]*_`<>#") {
			return fmt.Errorf("body is not plain text: %q", p)
		}
		paras = append(paras, "<p>"+html.EscapeString(strings.TrimSpace(p))+"</p>")
	}
	tmpl := fmt.Sprintf("{{/* extends _default.html */}}\n{{define \"title\"}}%s{{end}}\n{{define \"body\"}}%s\n{{end}}\n",
		html.EscapeString(n.title), strings.Join(paras, "\n"))
	tdir := filepath.Join(vault, "templates")
	if err := os.WriteFile(filepath.Join(tdir, name), []byte(tmpl), 0o644); err != nil {
		return err
	}
	build := filepath.Join(tdir, "_build.tmpl")
	data, err := os.ReadFile(build)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		data = append(data, '\n')
	}
	data = fmt.Appendf(data, "{{publish.Render %q %q nil}}\n", n.errorURL, name)
	return os.WriteFile(build, data, 0o644)
}

func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// quote returns s as a YAML scalar, quoting it only when needed.
func quote(s string) string {
	if strings.ContainsAny(s, "\"\\#:{}[]&*!|>%@`") || strings.HasPrefix(s, "'") || strings.HasPrefix(s, "-") || strings.HasPrefix(s, "?") {
		b, _ := json.Marshal(s)
		return string(b)
	}
	return s
}

// editSiteYAML removes the lr_publish key.
func editSiteYAML(p string) error {
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	var out []string
	skip := false
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, "lr_publish:") {
			skip = true
			continue
		}
		if skip && (l == "" || strings.HasPrefix(l, " ")) {
			continue
		}
		skip = false
		out = append(out, l)
	}
	s := strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
	return os.WriteFile(p, []byte(s), 0o644)
}

func editGitignore(p string) error {
	data, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	out := []string{"/state/"}
	for _, l := range strings.Split(string(data), "\n") {
		if l == "" || strings.Contains(l, ".vaultsite") || strings.Contains(l, ".obsidian") || l == "/state/" {
			continue
		}
		out = append(out, l)
	}
	return os.WriteFile(p, []byte(strings.Join(out, "\n")+"\n"), 0o644)
}

func move(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("%s exists", to)
	}
	return os.Rename(from, to)
}

// removeOld removes vault directories that are empty but for .DS_Store
// files, deepest first.
func removeOld(vault string) error {
	var dirs []string
	err := filepath.WalkDir(vault, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || p == filepath.Join(vault, "content") || p == filepath.Join(vault, "templates") ||
			p == filepath.Join(vault, "static") || p == filepath.Join(vault, "assets") || p == filepath.Join(vault, "state")) {
			return fs.SkipDir
		}
		if d.IsDir() && p != vault {
			dirs = append(dirs, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.Reverse(dirs)
	for _, d := range dirs {
		entries, err := os.ReadDir(d)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() != ".DS_Store" }) {
			return fmt.Errorf("%s is not empty after migration", d)
		}
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	return nil
}

// An archiveWriter fills an archivephotos directory and its manifest.
type archiveWriter struct {
	dir         string
	photos      map[string]string // path to caption
	collections []*collection
	created     bool
}

type collection struct {
	Name        string        `json:"name"`
	Photos      []string      `json:"photos,omitempty"`
	Collections []*collection `json:"collections,omitempty"`
}

func (a *archiveWriter) photo(p, caption string) {
	if a.photos == nil {
		a.photos = make(map[string]string)
	}
	if a.photos[p] == "" {
		a.photos[p] = caption
	}
}

// collection adds a collection at its Lightroom path of set names.
func (a *archiveWriter) collection(lrPath string, photos []string) {
	list := &a.collections
	var c *collection
	for _, name := range strings.Split(lrPath, "/") {
		i := slices.IndexFunc(*list, func(c *collection) bool { return c.Name == name })
		if i < 0 {
			*list = append(*list, &collection{Name: name})
			i = len(*list) - 1
		}
		c = (*list)[i]
		list = &c.Collections
	}
	for _, p := range photos {
		if !slices.Contains(c.Photos, p) {
			c.Photos = append(c.Photos, p)
		}
	}
}

func (a *archiveWriter) copy(from, rel string) error {
	if !a.created {
		if entries, err := os.ReadDir(a.dir); err == nil && len(entries) > 0 {
			return fmt.Errorf("archive %s is not empty", a.dir)
		}
		a.created = true
	}
	to := filepath.Join(a.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	return os.Chtimes(to, fi.ModTime(), fi.ModTime())
}

// finish writes manifest.json in the format of archivephotos' Manifest.lua.
func (a *archiveWriter) finish() error {
	if !a.created {
		return nil
	}
	type photo struct {
		Path    string `json:"path"`
		Caption string `json:"caption,omitempty"`
	}
	var m struct {
		Version     int           `json:"version"`
		Photos      []photo       `json:"photos"`
		Collections []*collection `json:"collections,omitempty"`
	}
	m.Version = 1
	for _, p := range slices.Sorted(maps.Keys(a.photos)) {
		m.Photos = append(m.Photos, photo{p, a.photos[p]})
	}
	var sortTree func([]*collection)
	sortTree = func(cs []*collection) {
		slices.SortFunc(cs, func(a, b *collection) int { return strings.Compare(a.Name, b.Name) })
		for _, c := range cs {
			slices.Sort(c.Photos)
			sortTree(c.Collections)
		}
	}
	sortTree(a.collections)
	m.Collections = a.collections
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(a.dir, "manifest.json"), append(data, '\n'), 0o644)
}
