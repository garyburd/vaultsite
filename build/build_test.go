package build

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
	"github.com/garyburd/vaultsite/urlpath"
)

func writeSite(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(sitePath(name)))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// sitePath maps a fixture name to a path relative to the site root:
// site.yaml and names in templates/, static/, and assets/ stay at the root,
// and other names are in content/.
func sitePath(name string) string {
	first, _, _ := strings.Cut(name, "/")
	switch first {
	case "site.yaml", "templates", "static", "assets":
		return name
	}
	return "content/" + name
}

func jpegImage(w, h int) string {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		panic(err)
	}
	return buf.String()
}

func pngImage(w, h int) string {
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range m.Pix {
		m.Pix[i] = uint8(i * 7)
	}
	m.SetNRGBA(0, 0, color.NRGBA{1, 2, 3, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, m); err != nil {
		panic(err)
	}
	return buf.String()
}

type built struct {
	t     *testing.T
	dir   string
	res   *Result
	diags []string
	out   string
}

func lookup(m *resource.Map, url string) *resource.Resource {
	k, err := urlpath.Key(url)
	if err != nil {
		return nil
	}
	return m.ByKey(k)
}

func runSite(t *testing.T, files map[string]string, opts Options) *built {
	t.Helper()
	return runDir(t, writeSite(t, files), opts)
}

func loadSite(t *testing.T, dir string) *site.Config {
	t.Helper()
	var out bytes.Buffer
	cfg := site.Load(dir, diag.New(&out))
	if cfg == nil {
		t.Fatalf("site.Load failed:\n%s", &out)
	}
	return cfg
}

func runDir(t *testing.T, dir string, opts Options) *built {
	t.Helper()
	var out bytes.Buffer
	opts.Config, opts.Output = loadSite(t, dir), &out
	res := Run(context.Background(), opts)
	b := &built{t: t, dir: dir, res: res, out: out.String()}
	for _, d := range res.rep.Diagnostics() {
		b.diags = append(b.diags, d.String())
	}
	return b
}

func (b *built) urls() []string {
	var out []string
	for r := range b.res.Resources.All() {
		out = append(out, r.Path)
	}
	for m := range b.res.Images.All() {
		out = append(out, m.Path)
	}
	return out
}

func (b *built) get(url string) *resource.Resource {
	b.t.Helper()
	r := lookup(b.res.Resources, url)
	if r == nil {
		b.t.Fatalf("no resource at %s; have:\n  %s", url, strings.Join(b.urls(), "\n  "))
	}
	return r
}

func (b *built) body(url string) string {
	b.t.Helper()
	rc, err := b.get(url).Open()
	if err != nil {
		b.t.Fatalf("opening %s: %v", url, err)
	}
	defer rc.Close()
	data, _ := io.ReadAll(rc)
	return string(data)
}

func (b *built) wantDiags(want ...string) {
	b.t.Helper()
	got := slices.Clone(b.diags)
	slices.Sort(got)
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		b.t.Errorf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

var hashURL = regexp.MustCompile(`/_(assets|media)/[a-z2-7]{2}/[a-z2-7]{22}(-\d+e\d+q\d+)?\.[a-z0-9]+`)

// mask replaces content-addressed URLs with ASSET or MEDIA and their extensions.
func mask(s string) string {
	return hashURL.ReplaceAllStringFunc(s, func(u string) string {
		kind := "ASSET"
		if strings.HasPrefix(u, resource.MediaPrefix) {
			kind = "MEDIA"
		}
		name := u[strings.LastIndex(u, "/")+1:]
		if i := strings.Index(name, "-"); i >= 0 {
			return kind + name[i:]
		}
		return kind + filepath.Ext(name)
	})
}

// exampleSite exercises the user guide’s templates, listings, feeds, and redirects.
func exampleSite() map[string]string {
	return map[string]string{
		"site.yaml":           "base_url: https://example.com\n",
		"index.md":            "---\ntitle: Home\n---\nWelcome. See the [first walk](articles/first-walk.md#the-ridge) and [](special/Articles.md).\n",
		"photos/one.jpg":      jpegImage(600, 300),
		"files/route-map.pdf": "%PDF-1.4 not really",
		"articles/first-walk.md": `---
title: First walk
vaultsite: {template: article.html}
date: 2026-10-04
tags: [walking]
description: Where it began.
---
The walk begins here.

![Ridge at dawn](/photos/one.jpg)
Two days on the north side.

## The Ridge

See the [map](../files/route-map.pdf#page=3), the [ridge](#the-ridge), the [tags](/tags/walking/), and [home](/index.md).
`,
		"special/Articles.md": "---\ntitle: Articles\nvaultsite: {template: articles.html, unlisted: true}\n---\nThese are my recent articles.\n",
		"templates/base.html": `<!doctype html>
<html>
<head>
  <meta charset="utf-8">
  <title>{{block "title" .}}{{with .Page}}{{.Title}}{{end}}{{end}}</title>
  <link rel="canonical" href="{{url.Abs .URL}}">
  <link rel="stylesheet" href="{{assets "gallery.css" "site.css"}}">
  {{block "head" .}}{{end}}
</head>
<body>
  {{block "body" .}}{{.Content}}{{end}}
  {{block "footer" .}}<footer>Example site</footer>{{end}}
  <script src="{{asset "gallery.js"}}"></script>
</body>
</html>
`,
		"templates/_default.html": "{{/* extends base.html */}}\n",
		"templates/article.html": `{{/* extends base.html */}}
{{define "body"}}
<article>
  <h1>{{.Page.Title}}</h1>
  {{with .Page}}{{if not .Date.IsZero}}<p>{{.Date.Format "January 2006"}}</p>{{end}}{{end}}
  {{.Content}}
</article>
{{end}}
`,
		"templates/articles.html": `{{/* extends base.html */}}
{{define "body"}}
<h1>{{.Page.Title}}</h1>
{{.Content}}
<ul>
{{range pages.All | pages.Glob "articles/**" | collections.Sort "-$date" "$path" | collections.First 20}}
  <li><a href="{{.URL}}">{{.Title}}</a></li>
{{end}}
</ul>
{{end}}
`,
		"templates/tag.html": `{{/* extends base.html */}}
{{define "title"}}Tag: {{pages.TagName .Data.tag}}{{end}}
{{define "body"}}
<h1>{{template "title" .}}</h1>
<ul>{{range pages.All | pages.WithTag .Data.tag}}<li><a href="{{.URL}}">{{.Title}}</a></li>{{end}}</ul>
{{end}}
`,
		"templates/_build.tmpl": `{{$pages := pages.All}}
{{range pages.TagGroups $pages}}
  {{publish.Render (url.Join "/tags" .Tag "/") "tag.html" (collections.Map "tag" .Tag)}}
{{end}}
{{$articles := $pages | pages.Glob "articles/**"}}
{{publish.RSS "/feed.xml" "Articles" ($articles | collections.Where "$date" "exists" true | collections.Sort "-$date" "$path" | collections.First 20)}}
{{publish.Redirect "/first-walk/" "/articles/first-walk/"}}
`,
		"templates/_partials/nav.html":    `{{define "nav"}}nav{{end}}`,
		"assets/site.css":                 "/* site */\nbody { margin: 0; }\n",
		"assets/gallery.css":              "figure { margin: 0; }\n",
		"assets/gallery.js":               "function open(a) { return a.href }\n",
		"static/favicon.ico":              "icon",
		"static/.well-known/security.txt": "Contact: mailto:x@example.com\n",
		"static/downloads/index.html":     "<p>static index</p>",
	}
}

func TestExampleSite(t *testing.T) {
	b := runSite(t, exampleSite(), Options{})
	b.wantDiags()
	if b.res.Failed(true) {
		t.Fatal("the example site failed")
	}

	var got []string
	for _, u := range b.urls() {
		got = append(got, mask(u))
	}
	slices.Sort(got)
	want := []string{
		"/",
		"/.well-known/security.txt",
		"/articles/first-walk/",
		"/downloads/",
		"/favicon.ico",
		"/feed.xml",
		"/files/route-map.pdf",
		"/first-walk/",
		"/special/Articles/",
		"/tags/walking/",
		"ASSET.css",
		"ASSET.js",
		"MEDIA-395e3q87.jpg",
		"MEDIA.jpg",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("URLs:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}

	article := mask(b.body("/articles/first-walk/"))
	for _, want := range []string{
		"<title>First walk</title>",
		`<link rel="canonical" href="https://example.com/articles/first-walk/">`,
		`<link rel="stylesheet" href="ASSET.css">`,
		`<script src="ASSET.js"></script>`,
		"<h1>First walk</h1>",
		"<p>October 2026</p>",
		`<p>The walk begins here.</p>`,
		`<figure style="--aspect-ratio: 2.0000">
<a href="MEDIA.jpg"><img src="MEDIA.jpg" srcset="MEDIA.jpg 600w, MEDIA-395e3q87.jpg 395w" width="600" height="300" alt="Ridge at dawn" sizes="auto, 100vw" loading="lazy" style="--aspect-ratio: 2.0000"></a>
<figcaption>Two days on the north side.</figcaption>
</figure>`,
		`<h2 id="the-ridge">The Ridge</h2>`,
		`<a href="/files/route-map.pdf#page=3">map</a>`,
		`<a href="#the-ridge">ridge</a>`,
		`<a href="/tags/walking/">tags</a>`,
		`<a href="/">home</a>`,
		"<footer>Example site</footer>",
	} {
		if !strings.Contains(article, want) {
			t.Errorf("the article page lacks %q", want)
		}
	}
	if t.Failed() {
		t.Logf("article page:\n%s", article)
	}

	home := b.body("/")
	if !strings.Contains(home, `<a href="/articles/first-walk/#the-ridge">first walk</a>`) || !strings.Contains(home, `<a href="/special/Articles/">Articles</a>`) {
		t.Errorf("home page:\n%s", home)
	}
	if listing := b.body("/special/Articles/"); !strings.Contains(listing, "<p>These are my recent articles.</p>") || !strings.Contains(listing, `<li><a href="/articles/first-walk/">First walk</a></li>`) {
		t.Errorf("articles page:\n%s", listing)
	}
	if tag := b.body("/tags/walking/"); !strings.Contains(tag, "<title>Tag: walking</title>") || !strings.Contains(tag, "<h1>Tag: walking</h1>") || !strings.Contains(tag, `<li><a href="/articles/first-walk/">First walk</a></li>`) {
		t.Errorf("tag page:\n%s", tag)
	}

	const feed = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom">
<channel>
<title>Articles</title>
<link>https://example.com/</link>
<description>Articles</description>
<atom:link href="https://example.com/feed.xml" rel="self" type="application/rss+xml"/>
<lastBuildDate>Sun, 04 Oct 2026 00:00:00 +0000</lastBuildDate>
<item>
<title>First walk</title>
<link>https://example.com/articles/first-walk/</link>
<guid>https://example.com/articles/first-walk/</guid>
<description>Where it began.</description>
<pubDate>Sun, 04 Oct 2026 00:00:00 +0000</pubDate>
</item>
</channel>
</rss>
`
	if got := b.body("/feed.xml"); got != feed {
		t.Errorf("feed:\n%s\nwant:\n%s", got, feed)
	}
	const redirect = `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<title>/articles/first-walk/</title>
<link rel="canonical" href="https://example.com/articles/first-walk/">
<meta name="robots" content="noindex">
<meta http-equiv="refresh" content="0; url=/articles/first-walk/">
</head>
<body>
<p><a href="/articles/first-walk/">/articles/first-walk/</a></p>
</body>
</html>
`
	if got := b.body("/first-walk/"); got != redirect {
		t.Errorf("redirect:\n%s\nwant:\n%s", got, redirect)
	}

	checks := []struct {
		url, contentType string
		content, source  string
	}{
		{"/", "text/html; charset=utf-8", "resource.Bytes", "content/index.md"},
		{"/tags/walking/", "text/html; charset=utf-8", "resource.Bytes", "templates/tag.html"},
		{"/feed.xml", "application/rss+xml; charset=utf-8", "resource.Bytes", "templates/_build.tmpl"},
		{"/first-walk/", "text/html; charset=utf-8", "resource.Bytes", "templates/_build.tmpl"},
		{"/favicon.ico", "image/x-icon", "resource.File", "static/favicon.ico"},
		{"/downloads/", "text/html; charset=utf-8", "resource.File", "static/downloads/index.html"},
		{"/.well-known/security.txt", "text/plain; charset=utf-8", "resource.File", "static/.well-known/security.txt"},
		{"/files/route-map.pdf", "application/pdf", "resource.File", "content/files/route-map.pdf"},
	}
	for _, c := range checks {
		r := b.get(c.url)
		content := fmt.Sprintf("%T", r.Content)
		if r.ContentType != c.contentType || content != c.content || r.Source != c.source {
			t.Errorf("%s: type %q, %s, source %q; want %q, %s, %q", c.url, r.ContentType, content, r.Source, c.contentType, c.content, c.source)
		}
	}
	if b.res.Resources.ByKey("articles/first-walk/index.html") == nil {
		t.Error("the article is not found by its output key")
	}

	// A warm build reads no image bytes.
	if _, err := os.Stat(filepath.Join(b.dir, "state", "cache.json")); err != nil {
		t.Errorf("no cache file: %v", err)
	}
	again := runDir(t, b.dir, Options{})
	again.wantDiags()
	if !reflect.DeepEqual(again.urls(), b.urls()) {
		t.Error("a second build produced different URLs")
	}
	if again.body("/articles/first-walk/") != b.body("/articles/first-walk/") {
		t.Error("a second build produced a different page")
	}
}

func TestVerbose(t *testing.T) {
	b := runSite(t, exampleSite(), Options{Verbose: true})
	for _, want := range []string{
		"File content/index.md -> /\n",
		"File static/favicon.ico -> /favicon.ico\n",
		"File templates/tag.html -> /tags/walking/\n",
		"File content/files/route-map.pdf -> /files/route-map.pdf\n",
		"File assets/gallery.css, assets/site.css -> /_assets/",
		"File content/photos/one.jpg -> /_media/",
	} {
		if !strings.Contains(b.out, want) {
			t.Errorf("verbose output lacks %q:\n%s", want, b.out)
		}
	}
	quiet := runSite(t, exampleSite(), Options{})
	if quiet.out != "" {
		t.Errorf("output without -v: %q", quiet.out)
	}
}

// minimal returns a valid site fixture to extend in tests.
func minimal(extra map[string]string) map[string]string {
	files := map[string]string{
		"site.yaml":               "base_url: https://example.com\n",
		"templates/_default.html": "<main>{{.Content}}</main>",
	}
	maps.Copy(files, extra)
	return files
}

// note returns a note with front matter that sets title, then props. The
// body starts on line 4 plus the number of lines in props.
func note(title, props, body string) string {
	return "---\ntitle: " + title + "\n" + props + "---\n" + body
}

func TestLinks(t *testing.T) {
	b := runSite(t, minimal(map[string]string{
		"site.yaml": "base_url: https://example.com\nexclude: [\"Templates/**\"]\n",
		"a.md": note("A", "", strings.Join([]string{
			"[ok](b.md)",                      // 4
			"[heading](b.md#cost-summary)",    // 5
			"[second](b.md#cost-summary-1)",   // 6
			"[text](b.md#Cost%20Summary)",     // 7: heading text is not an ID
			"[raw](b.md#raw)",                 // 8
			"[self](#mine) [selfbad](#Mine)",  // 9
			"[missing](nope.md) [case](B.md)", // 10
			"[excluded](Templates/t.md)",      // 11
			"[draft](draft.md)",               // 12
			"[ext](https://example.org/x) [mail](mailto:a@b.c) [proto](//cdn.example/x)",                                                   // 13
			"[site](/feed.xml) [sitebad](/nope/) [static](/robots.txt) [key](/b/index.html?x=1#y) [esc](/bad%zz) [slash](/b%2Findex.html)", // 14
			"[badesc](b%zz.md)", // 15
			"[img](pic.png) [img view](pic.png#view) [file](doc.txt) [file again](doc.txt#frag)", // 16
			"[](b.md) [](b.md#raw) [](doc.txt) [](https://example.org/) [](#mine) [](nope2.md)",  // 17
			"",
			"## Mine",
		}, "\n")),
		"b.md":                  note("Bee & <Co>", "", "## Cost: Summary\n\n<span id=\"raw\">x</span>\n\n## Cost Summary\n"),
		"draft.md":              "---\nvaultsite: {draft: true}\n---\n",
		"Templates/t.md":        "",
		"pic.png":               pngImage(4, 4),
		"doc.txt":               "words",
		"unused.txt":            "never linked",
		"static/robots.txt":     "x",
		"templates/_build.tmpl": `{{publish.RSS "/feed.xml" "F" pages.All}}`,
	}), Options{})

	b.wantDiags(
		`content/a.md:7: warning: ID "Cost Summary" not found in content/b.md`,
		`content/a.md:9: warning: ID "Mine" not found in content/a.md`,
		`content/a.md:10: warning: unresolved link "nope.md"`,
		`content/a.md:10: warning: unresolved link "B.md"`,
		`content/a.md:11: warning: link to excluded path "Templates/t.md"`,
		`content/a.md:12: warning: unresolved link "draft.md"`,
		`content/a.md:14: warning: unresolved site link "/nope/"`,
		`content/a.md:14: warning: unresolved site link "/bad%zz"`,
		`content/a.md:14: warning: unresolved site link "/b%2Findex.html"`,
		`content/a.md:15: warning: unresolved link "b%zz.md": invalid URL escape "%zz"`,
		`content/a.md:17: link to "doc.txt" has no text: only a link to a note takes the note's title`,
		`content/a.md:17: link to "https://example.org/" has no text: only a link to a note takes the note's title`,
		`content/a.md:17: link to "#mine" has no text: only a link to a note takes the note's title`,
		`content/a.md:17: warning: unresolved link "nope2.md"`,
	)

	page := mask(b.body("/a/"))
	for _, want := range []string{
		`<a href="/b/">ok</a>`,
		`<a href="/b/#cost-summary">heading</a>`,
		`<a href="/b/#cost-summary-1">second</a>`,
		`<a href="/b/#Cost%20Summary">text</a>`,
		`<a href="/b/#raw">raw</a>`,
		`<a href="#mine">self</a>`,
		`<a href="nope.md">missing</a>`,
		`<a href="Templates/t.md">excluded</a>`,
		`<a href="draft.md">draft</a>`,
		`<a href="https://example.org/x">ext</a>`,
		`<a href="mailto:a@b.c">mail</a>`,
		`<a href="//cdn.example/x">proto</a>`,
		`<a href="/feed.xml">site</a>`,
		`<a href="/b/index.html?x=1#y">key</a>`,
		`<a href="MEDIA.png">img</a>`,
		`<a href="MEDIA.png#view">img view</a>`,
		`<a href="/doc.txt">file</a>`,
		`<a href="/doc.txt#frag">file again</a>`,
		`<a href="/b/">Bee &amp; &lt;Co&gt;</a> <a href="/b/#raw">Bee &amp; &lt;Co&gt;</a> <a href="/doc.txt"></a> <a href="https://example.org/"></a> <a href="#mine"></a> <a href="nope2.md"></a>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if t.Failed() {
		t.Logf("page:\n%s", page)
	}

	for _, u := range []string{"/unused.txt", "/draft/", "/Templates/t/"} {
		if lookup(b.res.Resources, u) != nil {
			t.Errorf("%s was published", u)
		}
	}
	r := b.get("/doc.txt")
	if _, ok := r.Content.(resource.File); !ok || r.Source != "content/doc.txt" {
		t.Errorf("/doc.txt = %+v", r)
	}
}

func TestLinkPaths(t *testing.T) {
	b := runSite(t, minimal(map[string]string{
		"sub/n.md": note("N", "", strings.Join([]string{
			"[sibling](b.md) [dot](./b.md) [deeper](deep/c.md) [up](../top.md)", // 4
			"[rooted](/top.md) [rooted sub](/sub/b.md#x) [](/sub/deep/c.md)",    // 5
			"[gone](/gone.md) [above](../../top.md) [stale](sub/b.md)",          // 6
			"[file](/files/f.txt) [site](/feed.xml) [sitebad](/nope/)",          // 7
			"![rooted](/pic.png) ![relative](../pic.png)",                       // 8
		}, "\n")),
		"sub/b.md":              note("B", "", "<span id=\"x\"></span>\n"),
		"sub/deep/c.md":         note("C", "", ""),
		"top.md":                note("Top", "", ""),
		"files/f.txt":           "words",
		"pic.png":               pngImage(4, 4),
		"templates/_build.tmpl": `{{publish.RSS "/feed.xml" "F" pages.All}}`,
	}), Options{})

	b.wantDiags(
		`content/sub/n.md:6: warning: unresolved link "/gone.md"`,
		`content/sub/n.md:6: warning: unresolved link "../../top.md"`,
		`content/sub/n.md:6: warning: unresolved link "sub/b.md"`,
		`content/sub/n.md:7: warning: unresolved site link "/nope/"`,
	)

	page := mask(b.body("/sub/n/"))
	for _, want := range []string{
		`<a href="/sub/b/">sibling</a> <a href="/sub/b/">dot</a> <a href="/sub/deep/c/">deeper</a> <a href="/top/">up</a>`,
		`<a href="/top/">rooted</a> <a href="/sub/b/#x">rooted sub</a> <a href="/sub/deep/c/">C</a>`,
		`<a href="/files/f.txt">file</a> <a href="/feed.xml">site</a>`,
		`<img src="MEDIA.png" width="4" height="4" alt="rooted"`,
		`<img src="MEDIA.png" width="4" height="4" alt="relative"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if t.Failed() {
		t.Logf("page:\n%s", page)
	}
}

func TestMounts(t *testing.T) {
	dir := writeSite(t, minimal(map[string]string{
		"a.md": note("A", "", strings.Join([]string{
			"![Fog](photos/3c/3cf3.jpg)",       // 4
			"Fog over the ridge.",              // 5
			"",                                 // 6
			"[manifest](photos/manifest.json)", // 7
			"[gone](photos/3c/gone.jpg) [dir](photos/3c)", // 8
			"[unplugged](unplugged/3c/3cf3.jpg)",          // 9
			"[nested](sub/linked/x.txt)",                  // 10
			"[note](photos/readme.md)",                    // 11
		}, "\n")),
		"sub/x.txt": "x",
	}))
	archive := writeSite(t, map[string]string{
		"3c/3cf3.jpg":       jpegImage(600, 300),
		"3c/3cf3.thumb.jpg": jpegImage(60, 30),
		"manifest.json":     "{}",
		"readme.md":         "x",
	})
	archive = filepath.Join(archive, "content")
	content := filepath.Join(dir, "content")
	for name, target := range map[string]string{
		"photos":     archive,
		"unplugged":  filepath.Join(archive, "gone"),
		"sub/linked": archive,
	} {
		if err := os.Symlink(target, filepath.Join(content, name)); err != nil {
			t.Skipf("cannot make a symbolic link: %v", err)
		}
	}
	b := runDir(t, dir, Options{})
	b.wantDiags(
		`content/a.md:8: "photos/3c/gone.jpg" is not in the mount photos -> `+archive,
		`content/a.md:8: "photos/3c" is not in the mount photos -> `+archive,
		`content/a.md:9: "unplugged/3c/3cf3.jpg" is in the mount unplugged, but its target `+filepath.Join(archive, "gone")+` is missing`,
		`content/a.md:10: warning: unresolved link "sub/linked/x.txt"`,
		`content/a.md:11: "photos/readme.md" is a note in a mount; only notes in content/ itself are published`,
		`content/sub/linked: warning: symbolic link to a directory skipped; only a link at the top of content/ is a mount`,
	)
	if !b.res.Failed(false) {
		t.Error("a build with missing photos did not fail")
	}
	page := mask(b.body("/a/"))
	for _, want := range []string{
		`<figure style="--aspect-ratio: 2.0000">`,
		`srcset="MEDIA.jpg 600w, MEDIA-395e3q87.jpg 395w"`,
		`<figcaption>Fog over the ridge.</figcaption>`,
		`<a href="/photos/manifest.json">manifest</a>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s:\n%s", want, page)
		}
	}
	// Only linked files in a mount are published.
	var sources []string
	for r := range b.res.Resources.All() {
		if strings.HasPrefix(r.Source, "content/photos/") {
			sources = append(sources, r.Source)
		}
	}
	for m := range b.res.Images.All() {
		sources = append(sources, m.Source)
	}
	slices.Sort(sources)
	sources = slices.Compact(sources)
	if want := []string{"content/photos/3c/3cf3.jpg", "content/photos/manifest.json"}; !reflect.DeepEqual(sources, want) {
		t.Errorf("published from the mount: %q, want %q", sources, want)
	}
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
}

func TestSymlinkedDirectories(t *testing.T) {
	outside := writeSite(t, map[string]string{"a.md": note("A", "", "x"), "static/robots.txt": "x"})
	dir := writeSite(t, minimal(nil))
	for _, name := range []string{"content", "static"} {
		symlink(t, filepath.Join(outside, name), filepath.Join(dir, name))
	}
	b := runDir(t, dir, Options{})
	b.wantDiags()
	b.get("/a/")
	b.get("/robots.txt")
}

func TestMissingSources(t *testing.T) {
	// Deploying either site would delete published files.
	b := runSite(t, minimal(map[string]string{"x.txt": "x"}), Options{})
	b.wantDiags("content: no notes to publish")

	dir := writeSite(t, minimal(map[string]string{"a.md": note("A", "", "x")}))
	symlink(t, filepath.Join(dir, "gone"), filepath.Join(dir, "static"))
	if b := runDir(t, dir, Options{}); !b.res.Failed(false) || len(b.diags) != 1 || !strings.HasPrefix(b.diags[0], "static: ") {
		t.Errorf("diagnostics = %q, want one error for static", b.diags)
	}
}

func TestUnpluggedMountKeepsCache(t *testing.T) {
	archive := t.TempDir()
	drive := filepath.Join(archive, "photos")
	if err := os.Mkdir(drive, 0o755); err != nil {
		t.Fatal(err)
	}
	photo := filepath.Join(drive, "one.jpg")
	if err := os.WriteFile(photo, []byte(jpegImage(60, 30)), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := writeSite(t, minimal(map[string]string{"a.md": note("A", "", "![](/photos/one.jpg)")}))
	symlink(t, drive, filepath.Join(dir, "content", "photos"))
	cached := func() bool {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, "state", "cache.json"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(data), "photos/one.jpg")
	}

	runDir(t, dir, Options{}).wantDiags()
	if err := os.Rename(drive, drive+"-unplugged"); err != nil {
		t.Fatal(err)
	}
	if b := runDir(t, dir, Options{}); !b.res.Failed(false) || !cached() {
		t.Errorf("failed = %v, cached = %v; want both with the drive unplugged", b.res.Failed(false), cached())
	}
	if err := os.Rename(drive+"-unplugged", drive); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(photo); err != nil {
		t.Fatal(err)
	}
	if runDir(t, dir, Options{}); cached() {
		t.Error("the cache keeps a photo deleted from the archive")
	}
}

func TestMediaBase(t *testing.T) {
	files := minimal(map[string]string{
		"templates/_default.html": `<link href="{{asset "site.css"}}">{{.Content}}`,
		"assets/site.css":         "a{b:c}",
		"a.md":                    note("A", "", "![one](one.jpg)\n\n[image](one.jpg) [map](map.pdf)\n"),
		"map.pdf":                 "pdf",
		"one.jpg":                 jpegImage(600, 300),
	})
	local := runSite(t, files, Options{})
	remote := runSite(t, files, Options{MediaBase: "https://media.example.com/site/"})

	// Only image URLs change, and no resource moves.
	if !strings.Contains(local.body("/a/"), `"/_media/`) {
		t.Errorf("the page has no local images:\n%s", local.body("/a/"))
	}
	want := strings.ReplaceAll(local.body("/a/"), "/_media/", "https://media.example.com/site/")
	if got := remote.body("/a/"); got != want {
		t.Errorf("page:\n%s\nwant:\n%s", got, want)
	}
	if !slices.Equal(remote.urls(), local.urls()) {
		t.Errorf("resources = %q, want %q", remote.urls(), local.urls())
	}
}

func TestEmbeds(t *testing.T) {
	b := runSite(t, minimal(map[string]string{
		"site.yaml": "base_url: https://example.com\nmarkdown:\n  figures: false\n",
		"a.md": note("A", "", strings.Join([]string{
			"![img](pic.jpeg) ![svg](logo.svg) ![again](pic.jpeg)",
			"![v](clip.mp4) ![a](song.mp3) ![p](files/Map.pdf#page=2)",
			"![n](b.md#top) ![o](data.csv)",
			"![missing](nope.png) ![ext](https://e.example/i.png) ![site](/img/x.png) ![sitebad](/img/nope.png)",
			"![broken](broken.jpg)",
		}, "\n")),
		"b.md":             note("B", "", "# Top\n"),
		"pic.jpeg":         jpegImage(600, 300),
		"logo.svg":         `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="10"/>`,
		"clip.mp4":         "v",
		"song.mp3":         "a",
		"files/Map.pdf":    "p",
		"data.csv":         "a,b",
		"broken.jpg":       "not a jpeg",
		"static/img/x.png": "x",
	}), Options{})
	b.wantDiags(
		`content/a.md:6: warning: note embed rendered as a link`,
		`content/a.md:6: warning: embed of "data.csv" rendered as a link: the file is not a JPEG, PNG, GIF, or SVG image, a video, audio, or a PDF`,
		`content/a.md:7: warning: unresolved link "nope.png"`,
		`content/a.md:7: warning: unresolved site link "/img/nope.png"`,
		`content/broken.jpg: warning: image cannot be decoded; it is published as it is, without sizes or variants`,
	)
	page := mask(b.body("/a/"))
	for _, want := range []string{
		`<img src="MEDIA.jpeg" srcset="MEDIA.jpeg 600w, MEDIA-395e3q87.jpg 395w" width="600" height="300" alt="img" sizes="auto, 100vw" loading="lazy" style="--aspect-ratio: 2.0000">`,
		`<img src="MEDIA.svg" width="20" height="10" alt="svg" loading="lazy" style="--aspect-ratio: 2.0000">`,
		`<video controls preload="metadata" src="/clip.mp4">v</video>`,
		`<audio controls src="/song.mp3">a</audio>`,
		`<a href="/files/Map.pdf#page=2" class="embed-pdf">p</a>`,
		`<a href="/b/#top">n</a>`,
		`<a href="/data.csv">o</a>`,
		`<img src="nope.png" alt="missing">`,
		`<img src="https://e.example/i.png" alt="ext">`,
		`<img src="/img/x.png" alt="site">`,
		`<img src="MEDIA.jpg" alt="broken" loading="lazy">`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	if t.Failed() {
		t.Logf("page:\n%s", page)
	}
	for _, u := range []string{"/clip.mp4", "/song.mp3", "/files/Map.pdf", "/data.csv"} {
		if c, ok := b.get(u).Content.(resource.File); !ok {
			t.Errorf("%s content is %T, want File", u, c)
		}
	}
	if b.get("/clip.mp4").ContentType != "video/mp4" {
		t.Errorf("clip content type = %q", b.get("/clip.mp4").ContentType)
	}
}

func TestCollisions(t *testing.T) {
	b := runSite(t, minimal(map[string]string{
		"foo.md":                 note("Foo", "", "one"),
		"foo/index.md":           note("Foo index", "", "two"),
		"page.md":                note("Page", "", "five"),
		"static/page/index.html": "static",
		"static/feed.xml":        "static feed",
		"ok.md":                  note("OK", "", "fine [f](files/x.txt)"),
		"files/x.txt":            "content",
		"static/files/x.txt":     "static",
		"_assets/mine.md":        note("Mine", "", ""),
		"_media/mine.md":         note("Mine", "", ""),
		"templates/_build.tmpl":  `{{publish.RSS "/feed.xml" "F" pages.All}}{{publish.Redirect "/ok/" "/"}}`,
	}), Options{})
	b.wantDiags(
		`content/foo.md: content/foo/index.md and content/foo.md both produce /foo/`,
		`static/page/index.html: content/page.md and static/page/index.html both produce /page/`,
		`templates/_build.tmpl: publish.RSS "/feed.xml": static/feed.xml and templates/_build.tmpl both produce /feed.xml`,
		`templates/_build.tmpl: publish.Redirect "/ok/": content/ok.md and templates/_build.tmpl both produce /ok/`,
		`content/files/x.txt: static/files/x.txt and content/files/x.txt both produce /files/x.txt`,
		`content/_assets/mine.md: /_assets/mine/: /_assets/ is reserved for content-addressed files; content/_assets/mine.md cannot be published there`,
		`content/_media/mine.md: /_media/mine/: /_media/ is reserved for content-addressed files; content/_media/mine.md cannot be published there`,
	)
	if !b.res.Failed(false) {
		t.Error("a build with collisions did not fail")
	}
	// The first claimant wins: scanning visits foo/ before foo.md.
	if got := b.body("/foo/"); got != "<main><p>two</p>\n</main>" {
		t.Errorf("/foo/ = %q", got)
	}
	if got := b.body("/files/x.txt"); got != "static" {
		t.Errorf("/files/x.txt = %q", got)
	}
}

func TestTemplateProblems(t *testing.T) {
	b := runSite(t, minimal(map[string]string{
		"missing.md":             "---\ntitle: T\nvaultsite: {template: nope.html}\n---\n",
		"text.md":                "---\ntitle: T\nvaultsite: {template: feed.xml}\n---\n",
		"broken.md":              "---\ntitle: T\nvaultsite: {template: broken.html}\n---\n",
		"broken2.md":             "---\ntitle: T\nvaultsite: {template: broken.html}\n---\n",
		"fails.md":               "---\ntitle: T\nvaultsite: {template: fails.html}\n---\n",
		"ok.md":                  note("OK", "", "fine"),
		"target.md":              note("Target", "", "## Here\n"),
		"linker.md":              "---\ntitle: T\nvaultsite: {template: fails.html}\n---\n[x](target.md#here) [y](fails.md)",
		"templates/feed.xml":     "x",
		"templates/broken.html":  "{{if}}",
		"templates/fails.html":   "a\n{{.Page.Nope}}",
		"templates/usesbad.html": "{{.Nope}}",
		"templates/_build.tmpl": `{{publish.Render "/a/b/" "nope.html" nil}}
{{publish.Render "no-slash" "feed.xml" nil}}
{{publish.Render "/x%2Fy/" "feed.xml" nil}}
{{publish.Render "/broken/" "broken.html" nil}}
{{publish.Render "/bad/" "usesbad.html" nil}}
{{publish.Render "/good.xml" "feed.xml" nil}}
{{publish.Render "/CAF%c3%a9/" "feed.xml" nil}}
{{publish.RSS "bad url" "T" pages.All}}
{{publish.Redirect "/r1/" ""}}
{{publish.Redirect "/r2/" "target.md"}}
{{publish.Redirect "/r3/" "#frag"}}
{{publish.Redirect "/r4/" "/bad%zz/"}}
{{publish.Redirect "/r5/" "ftp://example.org/"}}
{{publish.Redirect "/r6/" "//example.org/x"}}
{{publish.Redirect "/r7/" "/nowhere/?q=1#f"}}
{{publish.Redirect "/r8/" "/target/#here" "Moved & gone"}}
{{publish.Redirect "/r9/" "https://example.org/a?b=1&c=2"}}
{{publish.Redirect "bad old" "/target/"}}
`,
	}), Options{})
	b.wantDiags(
		`templates/broken.html:1: missing value for if`,
		`content/missing.md: template "nope.html" is not a file in templates/`,
		`content/text.md: template "feed.xml" is not an HTML template; a note is rendered with one`,
		`templates/fails.html:2: executing "fails.html" at <.Page.Nope>: can't evaluate field Nope in type *tmpl.Page (rendering content/fails.md)`,
		`templates/fails.html:2: executing "fails.html" at <.Page.Nope>: can't evaluate field Nope in type *tmpl.Page (rendering content/linker.md)`,
		`templates/_build.tmpl: publish.Render "/a/b/": unknown template "nope.html"`,
		`templates/_build.tmpl: publish.Render "no-slash": invalid URL: must start with "/"`,
		`templates/_build.tmpl: publish.Render "/x%2Fy/": invalid URL: URL has an encoded "/"`,
		`templates/_build.tmpl: publish.Render "/broken/": template "broken.html" failed to parse`,
		`templates/_build.tmpl: publish.Render "/bad/": templates/usesbad.html:1: executing "usesbad.html" at <.Nope>: can't evaluate field Nope in type *tmpl.Context`,
		`templates/_build.tmpl: publish.RSS "bad url": invalid URL: must start with "/"`,
		`templates/_build.tmpl: warning: redirect "/r1/" has invalid target "": it is empty`,
		`templates/_build.tmpl: warning: redirect "/r2/" has invalid target "target.md": it must be a site URL that starts with "/" or an absolute http or https URL`,
		`templates/_build.tmpl: warning: redirect "/r3/" has invalid target "#frag": it must be a site URL that starts with "/" or an absolute http or https URL`,
		`templates/_build.tmpl: warning: redirect "/r4/" has invalid target "/bad%zz/": invalid URL escape "%zz"`,
		`templates/_build.tmpl: warning: redirect "/r5/" has invalid target "ftp://example.org/": it must be a site URL that starts with "/" or an absolute http or https URL`,
		`templates/_build.tmpl: warning: redirect "/r6/" has invalid target "//example.org/x": it must be a site URL that starts with "/" or an absolute http or https URL`,
		`templates/_build.tmpl: warning: redirect "/r7/" has unresolved target "/nowhere/?q=1#f"`,
		`templates/_build.tmpl: publish.Redirect "bad old": invalid URL: must start with "/"`,
	)

	if b.body("/ok/") == "" || b.body("/good.xml") != "x" || b.body("/CAF%C3%A9/") != "x" {
		t.Error("an output that should have been built is wrong")
	}
	for _, u := range []string{"/missing/", "/text/", "/broken/", "/broken2/", "/fails/", "/linker/", "/a/b/", "/bad/", "/r1/", "/r2/", "/r6/"} {
		if lookup(b.res.Resources, u) != nil {
			t.Errorf("%s was published", u)
		}
	}
	// An unresolved target is only a warning: the redirect is published.
	if got := b.body("/r7/"); !strings.Contains(got, `content="0; url=/nowhere/?q=1#f"`) || !strings.Contains(got, `href="https://example.com/nowhere/?q=1#f"`) {
		t.Errorf("/r7/:\n%s", got)
	}
	if got := b.body("/r8/"); !strings.Contains(got, "<title>Moved &amp; gone</title>") || !strings.Contains(got, `<a href="/target/#here">Moved &amp; gone</a>`) {
		t.Errorf("/r8/:\n%s", got)
	}
	if got := b.body("/r9/"); !strings.Contains(got, `<link rel="canonical" href="https://example.org/a?b=1&amp;c=2">`) || !strings.Contains(got, `url=https://example.org/a?b=1&amp;c=2"`) {
		t.Errorf("/r9/:\n%s", got)
	}
}

func TestDrafts(t *testing.T) {
	files := minimal(map[string]string{
		"pub.md":                  note("Pub", "", "[d](wip.md)"),
		"wip.md":                  "---\nvaultsite: {draft: true}\ntitle: 12\n---\n![p](only-in-draft.png)",
		"only-in-draft.png":       pngImage(8, 8),
		"templates/_default.html": `{{if .Page.Draft}}DRAFT {{end}}{{.Content}}|{{range pages.All}}{{.Path}} {{end}}`,
	})
	b := runSite(t, files, Options{})
	b.wantDiags(`content/pub.md:4: warning: unresolved link "wip.md"`)
	if lookup(b.res.Resources, "/wip/") != nil || len(b.urls()) != 1 {
		t.Errorf("without drafts: %q", b.urls())
	}
	if got := b.body("/pub/"); got != "<p><a href=\"wip.md\">d</a></p>\n|pub.md " {
		t.Errorf("/pub/ = %q", got)
	}

	b = runSite(t, files, Options{Drafts: true})
	b.wantDiags(`content/wip.md:3: title must be a string`)
	if got := b.body("/wip/"); !strings.HasPrefix(got, "DRAFT <figure") || !strings.HasSuffix(got, "|pub.md wip.md ") {
		t.Errorf("/wip/ = %q", got)
	}
	if got := b.body("/pub/"); !strings.HasPrefix(got, `<p><a href="/wip/">d</a></p>`) {
		t.Errorf("/pub/ with drafts = %q", got)
	}
}

func TestLineBreaksAndFigures(t *testing.T) {
	files := minimal(map[string]string{
		"a.md":  note("A", "", "one\ntwo\\\nthree\n\n![p](p.png)\ncaption\n"),
		"p.png": pngImage(4, 4),
	})
	b := runSite(t, files, Options{})
	b.wantDiags()
	if got := b.body("/a/"); !strings.Contains(got, "<p>one\ntwo<br>\nthree</p>") || !strings.Contains(got, "<figcaption>caption</figcaption>") {
		t.Errorf("defaults: %q", got)
	}

	files["site.yaml"] = "base_url: https://example.com\nmarkdown: {figures: false}\n"
	b = runSite(t, files, Options{})
	if got := b.body("/a/"); strings.Contains(got, "<figure") {
		t.Errorf("no figures: %q", got)
	}
}

func TestPartialResultAfterFailure(t *testing.T) {
	b := runSite(t, minimal(map[string]string{
		"good.md":           note("Good", "", "fine"),
		"bad.md":            note("Bad", "date: nonsense\n", "still rendered"),
		"static/robots.txt": "x",
	}), Options{})
	if !b.res.Failed(false) {
		t.Fatal("the build did not fail")
	}
	for _, u := range []string{"/good/", "/bad/", "/robots.txt"} {
		if lookup(b.res.Resources, u) == nil {
			t.Errorf("%s is missing from a failed build", u)
		}
	}
}

func TestCancel(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
	}{
		{"notes", map[string]string{"a.md": note("A", "", "a"), "b.md": note("B", "", "b")}},
		{"no notes", map[string]string{"templates/_build.tmpl": `{{publish.Redirect "/old/" "https://example.org/"}}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeSite(t, minimal(tt.files))
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			res := Run(ctx, Options{Config: loadSite(t, dir)})
			if !res.Failed(false) {
				t.Error("a canceled build did not fail")
			}
			if lookup(res.Resources, "/a/") != nil {
				t.Error("a canceled build rendered a note")
			}
		})
	}
}

func TestSiteFileDiagnostics(t *testing.T) {
	notFound := func(url string) map[string]string {
		return minimal(map[string]string{
			"site.yaml":         "base_url: https://example.com\nserve:\n  not_found: " + url + "\n",
			"static/error.html": "gone",
			"missing.md":        note("Missing", "", ""),
		})
	}
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"no templates", map[string]string{"site.yaml": "base_url: https://example.com\n", "a.md": note("A", "", "x")},
			[]string{`content/a.md: template "_default.html" is not a file in templates/`}},
		{"not_found static file", notFound("/error.html"), nil},
		{"not_found directory URL", notFound("/missing/"), nil},
		{"not_found index key", notFound("/missing/index.html"), nil},
		{"not_found unpublished", notFound("/nope.html"), []string{`site.yaml: warning: serve.not_found "/nope.html" is not published`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runSite(t, tt.files, Options{}).wantDiags(tt.want...)
		})
	}
}

func TestNow(t *testing.T) {
	now := time.Date(2031, 3, 4, 5, 6, 7, 0, time.UTC)
	b := runSite(t, minimal(map[string]string{
		"a.md":                    note("A", "", "x"),
		"b.md":                    note("B", "", "y"),
		"templates/_default.html": `{{time.Now.Format "2006-01-02T15:04:05"}}`,
		"templates/_build.tmpl":   `{{publish.Render "/stamp.txt" "stamp.txt" nil}}`,
		"templates/stamp.txt":     `{{time.Now.Year}}`,
	}), Options{Now: now})
	b.wantDiags()
	for u, want := range map[string]string{"/a/": "2031-03-04T05:06:07", "/b/": "2031-03-04T05:06:07", "/stamp.txt": "2031"} {
		if got := b.body(u); got != want {
			t.Errorf("%s = %q, want %q", u, got, want)
		}
	}

	b = runSite(t, minimal(map[string]string{"a.md": note("A", "", "x"), "templates/_default.html": `{{time.Now.Year}}`}), Options{})
	if got, want := b.body("/a/"), strconv.Itoa(time.Now().Year()); got != want {
		t.Errorf("/a/ = %q, want %q", got, want)
	}
}
