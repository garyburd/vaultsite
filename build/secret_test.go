package build

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/garyburd/vaultsite/content"
)

const secretSite = "base_url: https://example.com\nsecret_key: 4F0C2A9E-7B31-4D58-A6E2-93D1B85C7F04\n"

var tokenRE = regexp.MustCompile(`~[a-z2-7]{24}`)

// secretFiles is a site with a protected directory and a protected note.
func secretFiles(files map[string]string) map[string]string {
	m := map[string]string{
		"site.yaml":               secretSite,
		"templates/_default.html": "{{.Content}}",
		"index.md":                "---\ntitle: Home\n---\n",
		"trips/index.md":          "---\ntitle: Trips\nvaultsite: {secret: x}\n---\n[](day2.md)\n",
		"trips/day1.md":           "---\ntitle: Day one\nvaultsite: {secret: x}\n---\n[](day2.md) [self](/trips/day1.md)\n",
		"trips/day2.md":           "---\ntitle: Day two\n---\n[](index.md) [map](./route.pdf) ![](/trips/a.png)\n\n<span id=\"x\"></span>\n",
		"trips/route.pdf":         "pdf",
		"trips/a.png":             pngImage(8, 8),
		"alone.md":                "---\ntitle: Alone\nvaultsite: {secret: x}\n---\nText\n",
	}
	maps.Copy(m, files)
	return m
}

func (b *built) secretURL(contentPath string) string {
	b.t.Helper()
	for r := range b.res.Resources.All() {
		if r.Source == content.Name(contentPath) {
			return r.Path
		}
	}
	b.t.Fatalf("%s is not published", contentPath)
	return ""
}

func TestSecretPages(t *testing.T) {
	b := runSite(t, secretFiles(map[string]string{
		"public.md":       "---\ntitle: Public\n---\n![](trips/a.png)\n",
		"templates/x.txt": "{{.URL}}",
		"templates/_build.tmpl": `{{$u := (pages.Get "trips/index.md").URL}}` +
			`{{publish.Render (url.Join $u "more/") "x.txt" nil}}` +
			`{{publish.RSS (url.Join $u "feed.xml") "Trips" (collections.Slice (pages.Get "trips/day2.md"))}}` +
			`{{publish.Redirect (url.Join $u "old/") (pages.Get "trips/day2.md").URL}}`,
	}), Options{})
	if len(b.diags) != 0 {
		t.Fatalf("diagnostics %q", b.diags)
	}
	trips := b.secretURL("trips/index.md")
	for p, want := range map[string]string{
		"trips/day2.md":   trips + "day2/",
		"trips/route.pdf": trips + "route.pdf",
	} {
		if got := b.secretURL(p); got != want {
			t.Errorf("%s is at %s, want %s", p, got, want)
		}
	}
	if u := b.secretURL("trips/day1.md"); !strings.HasPrefix(u, trips+"day1~") {
		t.Errorf("trips/day1.md is at %s", u)
	}
	for _, u := range b.urls() {
		p := tokenRE.ReplaceAllString(u, "~T")
		if strings.HasPrefix(p, "/trips") && !strings.HasPrefix(p, "/trips~T/") {
			t.Errorf("%s is published without a token", u)
		}
		if strings.HasPrefix(p, "/_media/") && strings.Contains(u, "~") {
			t.Errorf("image URL %s has a token", u)
		}
	}
}

// TestSecretLeaks checks that each way to publish a protected URL elsewhere
// fails the build without printing a token.
func TestSecretLeaks(t *testing.T) {
	const note = "---\ntitle: N\n---\n"
	first := runSite(t, secretFiles(nil), Options{})
	trips := first.secretURL("trips/index.md")
	alone := first.secretURL("alone.md")
	day1 := first.secretURL("trips/day1.md")
	link := func(pos, target string) string {
		return pos + `: link to "` + target + `" would publish its secret URL: only a page under that URL can link to it`
	}
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"link", map[string]string{"n.md": note + "[x](trips/index.md)"}, []string{link("content/n.md:4", "trips/index.md")}},
		{"link to a page in the directory", map[string]string{"n.md": note + "\n[](trips/day2.md#x)"}, []string{link("content/n.md:5", "trips/day2.md#x")}},
		{"link from the directory above", map[string]string{"index.md": note + "[](alone.md)"}, []string{link("content/index.md:4", "alone.md")}},
		{"link from a sibling", map[string]string{"trips/day3.md": note + "[x](day1.md)"}, []string{link("content/trips/day3.md:4", "day1.md")}},
		{"link between secrets", map[string]string{"trips/day1.md": "---\ntitle: D\nvaultsite: {secret: x}\n---\n[x](/alone.md)"}, []string{link("content/trips/day1.md:5", "/alone.md")}},
		{"note embed", map[string]string{"n.md": note + "![x](alone.md)"}, []string{link("content/n.md:4", "alone.md")}},
		{"file link", map[string]string{"n.md": note + "[x](trips/route.pdf#page=2)"}, []string{link("content/n.md:4", "trips/route.pdf#page=2")}},
		{"empty-text file link", map[string]string{"n.md": note + "[](trips/route.pdf)"}, []string{link("content/n.md:4", "trips/route.pdf")}},
		{"file embed", map[string]string{"n.md": note + "![x](trips/route.pdf)"}, []string{link("content/n.md:4", "trips/route.pdf")}},
		{"site URL", map[string]string{"n.md": note + "[x](" + trips + ")"}, []string{"content/n.md: the output has the secret URL of content/trips/index.md"}},
		{"external URL", map[string]string{"n.md": note + "<https://example.com" + trips + "day2/>"}, []string{"content/n.md: the output has the secret URL of content/trips/index.md"}},
		{"escaped URL", map[string]string{"n.md": note + "[x](" + strings.ReplaceAll(trips, "~", "%7E") + ")"}, []string{"content/n.md: the output has the secret URL of content/trips/index.md"}},
		{"raw HTML", map[string]string{"n.md": note + `<a href="` + alone + `">x</a>`}, []string{"content/n.md: the output has the secret URL of content/alone.md"}},
		{"inner token in the directory", map[string]string{"trips/day3.md": note + `<a href="` + day1 + `">x</a>`}, []string{"content/trips/day3.md: the output has the secret URL of content/trips/day1.md"}},
		{"page template", map[string]string{"templates/_default.html": `{{if eq .Page.Path "index.md"}}{{(pages.Get "alone.md").URL}}{{end}}`}, []string{"content/index.md: the output has the secret URL of content/alone.md"}},
		{"render", map[string]string{"templates/x.json": `[{{js (pages.Get "alone.md").URL}}]`, "templates/_build.tmpl": `{{publish.Render "/x.json" "x.json" nil}}`},
			[]string{`templates/_build.tmpl: publish.Render "/x.json": the output has the secret URL of content/alone.md`}},
		{"feed", map[string]string{"templates/_build.tmpl": `{{publish.RSS "/feed.xml" "F" (collections.Slice (pages.Get "alone.md"))}}`},
			[]string{`templates/_build.tmpl: publish.RSS "/feed.xml": the output has the secret URL of content/alone.md`}},
		{"redirect", map[string]string{"templates/_build.tmpl": `{{publish.Redirect "/old/" (pages.Get "alone.md").URL}}`},
			[]string{`templates/_build.tmpl: publish.Redirect "/old/": the output has the secret URL of content/alone.md`}},
		{"token of a draft index", map[string]string{
			"wip/index.md":            "---\nvaultsite: {draft: true, secret: x}\n---\n",
			"wip/one.md":              note,
			"templates/_default.html": `{{if eq .Page.Path "index.md"}}{{(pages.Get "wip/one.md").URL}}{{end}}`,
		}, []string{"content/index.md: the output has the secret URL of content/wip/index.md"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := runSite(t, secretFiles(tt.files), Options{})
			if !b.res.Failed(false) {
				t.Fatal("build succeeded")
			}
			var errs []string
			for _, d := range b.diags {
				if !strings.Contains(d, "warning: ") {
					errs = append(errs, d)
				}
			}
			if !slices.Equal(errs, tt.want) {
				t.Errorf("errors\n%s\nwant\n%s", strings.Join(errs, "\n"), strings.Join(tt.want, "\n"))
			}
			if tok := tokenRE.FindString(strings.Join(errs, "\n")); tok != "" {
				t.Errorf("an error prints the token %s", tok)
			}
			for r := range b.res.Resources.All() {
				if slices.Contains([]string{"/n/", "/x.json", "/feed.xml", "/old/"}, r.Path) {
					rc, err := r.Open()
					if err != nil {
						t.Fatal(err)
					}
					data := make([]byte, 1<<16)
					n, _ := rc.Read(data)
					rc.Close()
					if tokenRE.Match(data[:n]) {
						t.Errorf("%s is published with a token", r.Path)
					}
					if tt.name == "link to a page in the directory" && strings.Contains(string(data[:n]), "Day two") {
						t.Errorf("%s leaked the secret note's title: %s", r.Path, data[:n])
					}
				}
			}
		})
	}
}

func TestChangedSecret(t *testing.T) {
	a := runSite(t, secretFiles(nil), Options{})
	b := runSite(t, secretFiles(map[string]string{"alone.md": "---\ntitle: Alone\nvaultsite: {secret: y}\n---\n"}), Options{})
	if u, v := a.secretURL("alone.md"), b.secretURL("alone.md"); u == v {
		t.Errorf("the URL %s did not change with the secret", u)
	}
	if u, v := a.secretURL("trips/index.md"), b.secretURL("trips/index.md"); u != v {
		t.Errorf("the URL of another page changed from %s to %s", u, v)
	}
}
