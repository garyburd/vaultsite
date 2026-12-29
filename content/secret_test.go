package content

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/garyburd/vaultsite/diag"
)

const testKey = "4F0C2A9E-7B31-4D58-A6E2-93D1B85C7F04"

func secretNote(title, secret string) string {
	return "---\ntitle: " + title + "\nvaultsite: {secret: " + secret + "}\n---\n"
}

func TestSecretToken(t *testing.T) {
	// Changing this value breaks every secret link already sent.
	if got, want := secretToken(testKey, "/trips/", "1"), "h7amyetqhidc2r7m3egqaajy"; got != want {
		t.Errorf("token = %q, want %q", got, want)
	}
	if got := secretToken(testKey, "/trips/", "1"); !regexp.MustCompile(`^[a-z2-7]{24}$`).MatchString(got) {
		t.Errorf("token %q is not 24 base32 characters", got)
	}
	seen := map[string]bool{}
	for _, args := range [][3]string{
		{testKey, "/trips/", "1"},
		{testKey, "/trips/", "2"},
		{testKey, "/trips/day1/", "1"},
		{strings.ToLower(testKey), "/trips/", "1"},
	} {
		seen[secretToken(args[0], args[1], args[2])] = true
	}
	if len(seen) != 4 {
		t.Errorf("%d distinct tokens, want 4", len(seen))
	}
}

func TestProtectedURLs(t *testing.T) {
	x, diags := scan(t, map[string]string{
		"index.md":            "---\ntitle: Home\n---\n",
		"trips/index.md":      secretNote("Trips", `"1"`),
		"trips/day1.md":       secretNote("Day one", `"1"`),
		"trips/day2.md":       "---\ntitle: Day two\n---\n",
		"trips/a/b.md":        "---\ntitle: B\n---\n",
		"trips/a/route.pdf":   "pdf",
		"trips/deep/index.md": secretNote("Deep", "x"),
		"trips/deep/one.md":   "---\ntitle: One\n---\n",
		"trips-old/index.md":  "---\ntitle: Old\n---\n",
		"alone.md":            secretNote("Alone", "x"),
		"wip/index.md":        "---\nvaultsite: {draft: true, secret: x}\n---\n",
		"wip/one.md":          "---\ntitle: One\n---\n",
		"hidden/index.md":     secretNote("Hidden", "x"),
		"hidden/one.md":       "---\ntitle: One\n---\n",
		"gone/index.md":       "---\nvaultsite: {secret: }\n---\n",
		"public.pdf":          "pdf",
	}, Options{SecretKey: testKey, Exclude: []string{"hidden/index.md", "gone"}})
	if len(diags) != 0 {
		t.Fatalf("diagnostics: %q", diags)
	}

	token := func(url, secret string) string { return "~" + secretToken(testKey, url, secret) }
	trips := "/trips" + token("/trips/", "1") + "/"
	deep := trips + "deep" + token("/trips/deep/", "x") + "/"
	day1 := trips + "day1" + token("/trips/day1/", "1") + "/"
	alone := "/alone" + token("/alone/", "x") + "/"
	wip := "/wip" + token("/wip/", "x") + "/"
	hidden := "/hidden" + token("/hidden/", "x") + "/"
	tests := []struct {
		path, url string
		prot      []string
	}{
		{"index.md", "/", nil},
		{"trips/index.md", trips, []string{trips}},
		{"trips/day1.md", day1, []string{trips, day1}},
		{"trips/day2.md", trips + "day2/", []string{trips}},
		{"trips/a/b.md", trips + "a/b/", []string{trips}},
		{"trips/a/route.pdf", trips + "a/route.pdf", []string{trips}},
		{"trips/deep/index.md", deep, []string{trips, deep}},
		{"trips/deep/one.md", deep + "one/", []string{trips, deep}},
		{"trips-old/index.md", "/trips-old/", nil},
		{"alone.md", alone, []string{alone}},
		{"wip/one.md", wip + "one/", []string{wip}},
		{"hidden/one.md", hidden + "one/", []string{hidden}},
		{"public.pdf", "/public.pdf", nil},
	}
	for _, tt := range tests {
		f, st := x.Lookup(tt.path)
		if st != Found {
			t.Errorf("%s: status %v", tt.path, st)
			continue
		}
		if f.URL != tt.url || !slices.Equal(f.Protection, tt.prot) {
			t.Errorf("%s: URL %q, protection %q\nwant %q, %q", tt.path, f.URL, f.Protection, tt.url, tt.prot)
		}
		if n := f.Note; n != nil {
			if n.URL != tt.url || !slices.Equal(n.Protection, tt.prot) {
				t.Errorf("%s: note URL %q, protection %q", tt.path, n.URL, n.Protection)
			}
			if o, _ := n.Meta["vaultsite"].(map[string]any); o["secret"] != nil {
				t.Errorf("%s: Meta has the secret", tt.path)
			}
		}
	}

	var got []string
	for _, s := range x.Secrets() {
		got = append(got, s.Path+" "+s.Prefix)
		if !strings.HasSuffix(s.Prefix, "~"+s.Token+"/") {
			t.Errorf("%s: prefix %q does not end with token %q", s.Path, s.Prefix, s.Token)
		}
	}
	want := []string{"alone.md " + alone, "hidden/index.md " + hidden, "trips/day1.md " + day1, "trips/deep/index.md " + deep, "trips/index.md " + trips, "wip/index.md " + wip}
	if !slices.Equal(got, want) {
		t.Errorf("secrets %q\nwant %q", got, want)
	}

	day, _ := x.Lookup("trips/day1.md")
	for url, want := range map[string]bool{
		day1: true, day1 + "more/": true, trips: false, trips + "day2/": false, "/": false, "/trips/": false,
	} {
		if got := day.Protection.VisibleFrom(url); got != want {
			t.Errorf("day1 visible from %s = %v", url, got)
		}
	}
	if !(Protection)(nil).VisibleFrom("/") {
		t.Error("an unprotected page is not visible from /")
	}
}

func TestSecretMovesWithIndex(t *testing.T) {
	a, _ := scan(t, map[string]string{"foo.md": secretNote("Foo", "x")}, Options{SecretKey: testKey})
	b, _ := scan(t, map[string]string{"foo/index.md": secretNote("Foo", "x")}, Options{SecretKey: testKey})
	if u, v := a.Notes()[0].URL, b.Notes()[0].URL; u != v {
		t.Errorf("foo.md is at %s and foo/index.md at %s", u, v)
	}
}

func TestSecretProblems(t *testing.T) {
	const draft = "---\nvaultsite:\n  draft: true\n"
	const noKey = "none" // stands for an empty key
	one := "---\ntitle: One\n---\n"
	tests := []struct {
		name  string
		files map[string]string
		opts  Options
		want  []string
	}{
		{"null", map[string]string{"a.md": secretNote("A", "")}, Options{},
			[]string{"content/a.md:3: vaultsite.secret is empty"}},
		{"empty", map[string]string{"a.md": secretNote("A", `""`)}, Options{},
			[]string{"content/a.md:3: vaultsite.secret is empty"}},
		{"blank", map[string]string{"a.md": secretNote("A", `" "`)}, Options{},
			[]string{"content/a.md:3: vaultsite.secret is empty"}},
		{"number", map[string]string{"a.md": secretNote("A", "1")}, Options{},
			[]string{"content/a.md:3: vaultsite.secret must be a string"}},
		{"misspelled", map[string]string{"a.md": "---\ntitle: A\nvaultsite: {secrets: x}\n---\n"}, Options{},
			[]string{"content/a.md:3: unknown property vaultsite.secrets"}},
		{"case", map[string]string{"a.md": "---\ntitle: A\nvaultsite: {Secret: x}\n---\n"}, Options{},
			[]string{"content/a.md:3: unknown property vaultsite.Secret"}},
		{"bare", map[string]string{"a.md": "---\ntitle: A\nsecret: x\n---\n"}, Options{},
			[]string{"content/a.md:3: secret is not supported: set secret under vaultsite"}},
		{"merged", map[string]string{"a.md": "---\ntitle: A\nx: &x {vaultsite: {secrets: y}}\n<<: *x\n---\n"}, Options{},
			[]string{"content/a.md: unknown property vaultsite.secrets"}},
		{"no key", map[string]string{"a.md": secretNote("A", "x")}, Options{SecretKey: noKey},
			[]string{"content/a.md:3: vaultsite.secret needs secret_key in site.yaml"}},
		{"root", map[string]string{"index.md": secretNote("Home", "x")}, Options{},
			[]string{"content/index.md:3: vaultsite.secret cannot protect the whole site: the root has no path element for the token"}},
		{"beside a directory", map[string]string{"trips.md": secretNote("Trips", "x"), "trips/one.md": one}, Options{},
			[]string{"content/trips.md:3: vaultsite.secret does not protect the directory content/trips/; set it in content/trips/index.md"}},
		{"draft beside a directory", map[string]string{"trips.md": draft + "  secret: x\n---\n", "trips/one.md": one}, Options{},
			[]string{"content/trips.md:4: vaultsite.secret does not protect the directory content/trips/; set it in content/trips/index.md"}},
		{"beside an excluded directory", map[string]string{"trips.md": secretNote("Trips", "x"), "trips/one.md": one}, Options{Exclude: []string{"trips"}}, nil},
		{"beside a mount", map[string]string{"photos.md": secretNote("Photos", "x"), "photos@": ""}, Options{},
			[]string{"content/photos.md:3: vaultsite.secret does not protect the mount content/photos/, and nothing can: move files that need a secret into a directory of content/"}},
		{"collision with a secret index", map[string]string{"trips.md": one, "trips/index.md": secretNote("Trips", "x")}, Options{},
			[]string{"content/trips.md: content/trips/index.md and content/trips.md both produce /trips/ without their secrets"}},
		{"draft index", map[string]string{"trips/index.md": draft + "  secret:\n  secrets: x\nsecret: x\nVaultsite: x\ntitle: 1\n---\n"}, Options{}, []string{
			"content/trips/index.md:4: vaultsite.secret is empty",
			"content/trips/index.md:7: unknown property Vaultsite: write vaultsite",
			"content/trips/index.md:5: unknown property vaultsite.secrets",
		}},
		{"draft index without key", map[string]string{"trips/index.md": draft + "  secret: x\n---\n"}, Options{SecretKey: noKey},
			[]string{"content/trips/index.md:4: vaultsite.secret needs secret_key in site.yaml"}},
		{"excluded index", map[string]string{"trips/index.md": "---\nvaultsite: {secrets: x}\n---\n"}, Options{Exclude: []string{"**/index.md"}},
			[]string{"content/trips/index.md:2: unknown property vaultsite.secrets"}},
		{"malformed excluded index", map[string]string{"trips/index.md": "---\nvaultsite: {secret: [x\n---\n"}, Options{Exclude: []string{"**/index.md"}},
			[]string{"content/trips/index.md:3: did not find expected ',' or ']'"}},
		{"unclosed excluded index", map[string]string{"trips/index.md": "---\nvaultsite: {secret: x}\n"}, Options{Exclude: []string{"**/index.md"}},
			[]string{"content/trips/index.md:1: front matter is not closed: no second --- line"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			switch tt.opts.SecretKey {
			case "":
				tt.opts.SecretKey = testKey
			case noKey:
				tt.opts.SecretKey = ""
			}
			_, diags := scan(t, tt.files, tt.opts)
			if !slices.Equal(diags, tt.want) {
				t.Errorf("diagnostics\n%s\nwant\n%s", strings.Join(diags, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

func TestSecretInMount(t *testing.T) {
	for _, tt := range []struct{ name, index, want string }{
		{"secret", secretNote("Photos", "x"), "content/photos/index.md:3: vaultsite.secret has no effect in a mount: files linked from it keep their ordinary URLs\n"},
		{"no secret", "---\ntags: 1\n---\n", ""},
		{"malformed", "---\na: [\n---\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := writeDir(t, nil)
			archive := writeDir(t, map[string]string{"index.md": tt.index})
			if err := os.Symlink(archive, filepath.Join(root, "photos")); err != nil {
				t.Skipf("cannot make a symbolic link: %v", err)
			}
			var out bytes.Buffer
			if _, err := Scan(Options{Root: root, SecretKey: testKey}, diag.New(&out)); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("diagnostics:\n%s\nwant:\n%s", &out, tt.want)
			}
		})
	}
}
