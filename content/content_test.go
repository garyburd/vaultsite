package content

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/garyburd/vaultsite/diag"
)

// writeDir creates a content directory from files. A name ending in "@"
// creates a mount: a symbolic link to an empty directory.
func writeDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if mount, ok := strings.CutSuffix(p, "@"); ok {
			if err := os.Symlink(t.TempDir(), mount); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// scan builds a content directory from files and returns its index and diagnostic lines.
func scan(t *testing.T, files map[string]string, opts Options) (*Index, []string) {
	t.Helper()
	opts.Root = writeDir(t, files)
	var out bytes.Buffer
	x, err := Scan(opts, diag.New(&out))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	if s := strings.TrimSpace(out.String()); s != "" {
		lines = strings.Split(s, "\n")
	}
	return x, lines
}

func TestSplitFrontMatter(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		yaml     string
		noYAML   bool
		body     string
		bodyLine int
		wantErr  bool
	}{
		{name: "none", in: "Hello\n", noYAML: true, body: "Hello\n", bodyLine: 1},
		{name: "empty file", in: "", noYAML: true, body: "", bodyLine: 1},
		{name: "simple", in: "---\ntitle: A\n---\nBody\n", yaml: "title: A\n", body: "Body\n", bodyLine: 4},
		{name: "empty front matter", in: "---\n---\nBody", yaml: "", body: "Body", bodyLine: 3},
		{name: "no body", in: "---\na: 1\n---", yaml: "a: 1\n", body: "", bodyLine: 4},
		{name: "no body with newline", in: "---\na: 1\n---\n", yaml: "a: 1\n", body: "", bodyLine: 4},
		{name: "bom", in: "\xEF\xBB\xBF---\na: 1\n---\nBody\n", yaml: "a: 1\n", body: "Body\n", bodyLine: 4},
		{name: "bom without front matter", in: "\xEF\xBB\xBFBody\n", noYAML: true, body: "Body\n", bodyLine: 1},
		{name: "crlf", in: "---\r\na: 1\r\n---\r\nBody\r\n", yaml: "a: 1\r\n", body: "Body\r\n", bodyLine: 4},
		{name: "trailing blanks", in: "--- \t\na: 1\n---  \nBody\n", yaml: "a: 1\n", body: "Body\n", bodyLine: 4},
		{name: "blank lines inside", in: "---\na: 1\n\nb: 2\n---\nBody\n", yaml: "a: 1\n\nb: 2\n", body: "Body\n", bodyLine: 6},
		{name: "later rule is body", in: "---\na: 1\n---\nBody\n---\nMore\n", yaml: "a: 1\n", body: "Body\n---\nMore\n", bodyLine: 4},
		{name: "not first line", in: "\n---\na: 1\n---\n", noYAML: true, body: "\n---\na: 1\n---\n", bodyLine: 1},
		{name: "four dashes", in: "----\na: 1\n---\n", noYAML: true, body: "----\na: 1\n---\n", bodyLine: 1},
		{name: "indented delimiter", in: "---\na: 1\n ---\n", wantErr: true},
		{name: "unclosed", in: "---\ntitle: A\nBody\n", wantErr: true},
		{name: "only opener", in: "---\n", wantErr: true},
		{name: "only opener no newline", in: "---", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fm, err := splitFrontMatter([]byte(tt.in))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if tt.noYAML != (fm.yaml == nil) {
				t.Errorf("yaml = %q, want none = %v", fm.yaml, tt.noYAML)
			}
			if string(fm.yaml) != tt.yaml {
				t.Errorf("yaml = %q, want %q", fm.yaml, tt.yaml)
			}
			if got := tt.in[fm.bodyOffset:]; got != tt.body {
				t.Errorf("body = %q, want %q", got, tt.body)
			}
			if fm.bodyLine != tt.bodyLine {
				t.Errorf("bodyLine = %d, want %d", fm.bodyLine, tt.bodyLine)
			}
		})
	}
}

func TestURLs(t *testing.T) {
	const note = "---\ntitle: T\n---\n"
	x, diags := scan(t, map[string]string{
		"articles/azt.md":     note,
		"articles/index.md":   note,
		"index.md":            note,
		"files/route-map.pdf": "pdf",
		"Animals.md":          note,
		"deep/a/b/index.md":   note,
		"indexes.md":          note,
	}, Options{})
	if len(diags) != 0 {
		t.Errorf("diagnostics: %q", diags)
	}
	want := map[string]string{
		"articles/azt.md":     "/articles/azt/",
		"articles/index.md":   "/articles/",
		"index.md":            "/",
		"files/route-map.pdf": "/files/route-map.pdf",
		"Animals.md":          "/Animals/",
		"deep/a/b/index.md":   "/deep/a/b/",
		"indexes.md":          "/indexes/",
	}
	for p, u := range want {
		f, st := x.Lookup(p)
		if st != Found {
			t.Errorf("Lookup(%q) status = %v", p, st)
			continue
		}
		if f.URL != u {
			t.Errorf("%q URL = %q, want %q", p, f.URL, u)
		}
		if isNote := strings.HasSuffix(p, ".md"); isNote != (f.Note != nil) {
			t.Errorf("%q Note = %v", p, f.Note)
		} else if isNote && f.Note.URL != u {
			t.Errorf("%q Note.URL = %q", p, f.Note.URL)
		}
	}
	if f, _ := x.Lookup("files/route-map.pdf"); f.Size != 3 || f.ModTime.IsZero() || !strings.HasSuffix(f.Source, "route-map.pdf") {
		t.Errorf("file = %+v", f)
	}
	for _, p := range []string{"animals.md", "articles/Azt.md", "articles/azt", "nope.md"} {
		if _, st := x.Lookup(p); st != Missing {
			t.Errorf("Lookup(%q) status = %v, want Missing", p, st)
		}
	}
}

func TestNames(t *testing.T) {
	const note = "---\ntitle: T\n---\n"
	x, diags := scan(t, map[string]string{
		"ok_Name-1.2.md":        note,
		"Hello World.md":        note,
		"café.md":               note,
		"bad dir/inner.md":      note,
		"good/a+b.pdf":          "x",
		".well-known/x.txt":     "x",
		"Templates/bad name.md": note,
	}, Options{Exclude: []string{"Templates"}})
	slices.Sort(diags)
	want := []string{
		`content/Hello World.md: name "Hello World.md" has characters other than ASCII letters, digits, "-", "_", and "."`,
		`content/bad dir: name "bad dir" has characters other than ASCII letters, digits, "-", "_", and "."`,
		`content/café.md: name "café.md" has characters other than ASCII letters, digits, "-", "_", and "."`,
		`content/good/a+b.pdf: name "a+b.pdf" has characters other than ASCII letters, digits, "-", "_", and "."`,
	}
	if !reflect.DeepEqual(diags, want) {
		t.Errorf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(diags, "\n  "), strings.Join(want, "\n  "))
	}
	if _, st := x.Lookup("ok_Name-1.2.md"); st != Found {
		t.Errorf("a safe name is %v", st)
	}
	if _, st := x.Lookup(".well-known/x.txt"); st != Found {
		t.Errorf("a dot-prefixed name is %v", st)
	}
	if _, st := x.Lookup("bad dir/inner.md"); st != Missing {
		t.Errorf("a file in a directory with an unsafe name is %v", st)
	}
}

func TestScanOrder(t *testing.T) {
	const note = "---\ntitle: T\n---\n"
	x, _ := scan(t, map[string]string{
		"b.md": note, "a/z.md": note, "a/b/c.md": note, "a.md": note, "a-b.md": note, "index.md": note,
	}, Options{})
	var got []string
	for _, n := range x.Notes() {
		got = append(got, n.Path)
	}
	// WalkDir sorts siblings and visits directories depth-first.
	want := []string{"a/b/c.md", "a/z.md", "a-b.md", "a.md", "b.md", "index.md"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Notes order = %q, want %q", got, want)
	}
}

func TestProperties(t *testing.T) {
	x, diags := scan(t, map[string]string{
		"full.md": `---
title: A walk
description: Two days
tags: [Photos/Alaska, "#walking", photos]
vaultsite:
  unlisted: true
  template: article.html
date: 2024-01-15
updated: "2024-02-01T10:00:00-08:00"
order: 3
publish: false
series: azt
---
Body
`,
		"plain.md":       "---\ntitle: Plain\n---\nJust a body\n",
		"nulls.md":       "---\ntitle: Nulls\ntags:\ndate:\nvaultsite: {draft:}\n---\n",
		"one-tag.md":     "---\ntitle: T\ntags: Solo\n---\n",
		"quoted-date.md": "---\ntitle: T\ndate: \"2024-03-05\"\n---\n",
	}, Options{})
	if len(diags) != 0 {
		t.Errorf("diagnostics: %q", diags)
	}

	f, _ := x.Lookup("full.md")
	n := f.Note
	if n.Title != "A walk" || n.Description != "Two days" || !n.Unlisted || n.Draft || n.Template != "article.html" {
		t.Errorf("note = %+v", n)
	}
	if n.URL != "/full/" || f.URL != "/full/" {
		t.Errorf("URL = %q, file URL = %q", n.URL, f.URL)
	}
	if want := []string{"photos", "photos/alaska", "walking"}; !reflect.DeepEqual(n.Tags, want) {
		t.Errorf("Tags = %q, want %q", n.Tags, want)
	}
	if want := []string{"Photos/Alaska", "walking", "photos"}; !reflect.DeepEqual(n.TagsWritten, want) {
		t.Errorf("TagsWritten = %q, want %q", n.TagsWritten, want)
	}
	if want := time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC); !n.Date.Equal(want) || n.Date.Location() != time.UTC {
		t.Errorf("Date = %v", n.Date)
	}
	if got := n.Updated.Format(time.RFC3339); got != "2024-02-01T10:00:00-08:00" {
		t.Errorf("Updated = %s; the written offset must be kept", got)
	}
	if n.Meta["order"] != 3 || n.Meta["publish"] != false || n.Meta["title"] != "A walk" || n.Meta["series"] != "azt" {
		t.Errorf("Meta = %v", n.Meta)
	}
	if n.BodyLine != 14 {
		t.Errorf("BodyLine = %d, want 14", n.BodyLine)
	}
	if body, err := n.Body(); err != nil || string(body) != "Body\n" {
		t.Errorf("Body = %q, %v", body, err)
	}

	f, _ = x.Lookup("plain.md")
	n = f.Note
	if n.Title != "Plain" || n.URL != "/plain/" || n.Template != DefaultTemplate || !n.Date.IsZero() || n.BodyLine != 4 || n.Tags != nil {
		t.Errorf("plain note = %+v", n)
	}
	if body, _ := n.Body(); string(body) != "Just a body\n" {
		t.Errorf("plain Body = %q", body)
	}

	// A key with no value is absent, not a type error.
	f, _ = x.Lookup("nulls.md")
	if n := f.Note; n == nil || n.Title != "Nulls" || !n.Date.IsZero() {
		t.Errorf("nulls note = %+v", f.Note)
	}

	f, _ = x.Lookup("one-tag.md")
	if want := []string{"solo"}; !reflect.DeepEqual(f.Note.Tags, want) {
		t.Errorf("single-string tags = %q", f.Note.Tags)
	}

	f, _ = x.Lookup("quoted-date.md")
	if want := time.Date(2024, 3, 5, 0, 0, 0, 0, time.UTC); !f.Note.Date.Equal(want) {
		t.Errorf("quoted date = %v", f.Note.Date)
	}
}

func TestPropertyProblems(t *testing.T) {
	tests := []struct {
		name string
		note string
		want []string
		// gone is set when the note must not be in the index.
		gone bool
	}{
		{"no title", "Body\n", []string{"content/n.md:1: title is required"}, false},
		{"empty front matter", "---\n---\nBody\n", []string{"content/n.md:1: title is required"}, false},
		{"null title", "---\ntitle:\n---\n", []string{"content/n.md:2: title is required"}, false},
		{"blank title", "---\ntitle: \" \"\n---\n", []string{"content/n.md:2: title is required"}, false},
		{"title type", "---\ntitle: 2024\n---\n", []string{"content/n.md:2: title must be a string"}, false},
		{"title date", "---\n\ntitle: 2024-01-15\n---\n", []string{"content/n.md:3: title must be a string"}, false},
		{"draft type", "---\ntitle: T\nvaultsite: {draft: \"yes\"}\n---\n", []string{"content/n.md:3: vaultsite.draft must be true or false"}, false},
		{"unlisted type", "---\ntitle: T\nvaultsite: {unlisted: 1}\n---\n", []string{"content/n.md:3: vaultsite.unlisted must be true or false"}, false},
		{"option number", "---\ntitle: T\nvaultsite:\n  1: x\n---\n", []string{"content/n.md:4: vaultsite must be a mapping of option names to values"}, false},
		{"option twice", "---\ntitle: T\nvaultsite:\n  draft: true\n  draft: false\n---\n", []string{`content/n.md:5: key "draft" is already set on line 4`}, true},
		{"vaultsite case", "---\ntitle: T\nVaultsite: {draft: true}\nVAULTSITE: x\nvaultSite:\nvaultsites: x\n---\n", []string{
			"content/n.md:4: unknown property VAULTSITE: write vaultsite",
			"content/n.md:3: unknown property Vaultsite: write vaultsite",
			"content/n.md:5: unknown property vaultSite: write vaultsite",
		}, false},
		{"unknown option", "---\ntitle: T\nvaultsite:\n  map-link: true\n  drafts: true\n  Draft: true\n  vaultsite: x\n  title: x\n---\n", []string{
			"content/n.md:4: unknown property vaultsite.map-link",
			"content/n.md:5: unknown property vaultsite.drafts",
			"content/n.md:6: unknown property vaultsite.Draft",
			"content/n.md:7: unknown property vaultsite.vaultsite",
			"content/n.md:8: unknown property vaultsite.title",
		}, false},
		{"draft options", "---\nVaultsite: x\nvaultsite:\n  draft: true\n  unlist: true\ndraft: 1\nsecret: x\n---\n", []string{
			"content/n.md:2: unknown property Vaultsite: write vaultsite",
			"content/n.md:5: unknown property vaultsite.unlist",
		}, true},
		{"draft yaml error", "---\nvaultsite: {draft: true}\ntags: [a\n---\n", []string{"content/n.md:4: did not find expected ',' or ']'"}, true},
		{"draft type with a bad title", "---\nvaultsite: {draft: maybe}\ntitle: 12\n---\n", []string{
			"content/n.md:2: vaultsite.draft must be true or false",
			"content/n.md:3: title must be a string",
		}, false},
		{"vaultsite string", "---\ntitle: T\nvaultsite: draft\n---\n", []string{"content/n.md:3: vaultsite must be a mapping of option names to values"}, false},
		{"vaultsite list", "---\ntitle: T\nvaultsite: [draft]\n---\n", []string{"content/n.md:3: vaultsite must be a mapping of option names to values"}, false},
		{"vaultsite null", "---\ntitle: T\nvaultsite:\n---\n", nil, false},
		{"vaultsite alias", "---\ntitle: T\nx: &x\n  a: 1\nvaultsite: *x\n---\n", []string{"content/n.md:4: unknown property vaultsite.a"}, false},
		{"vaultsite merge", "---\ntitle: T\nx: &x {draft: 1}\nvaultsite:\n  <<: *x\n---\n", []string{"content/n.md:5: vaultsite.draft must be true or false"}, false},
		{"not indented", "---\ntitle: T\nvaultsite:\ndraft: true\nunlisted: true\ntemplate: a.html\nsecret: x\n---\n", []string{
			"content/n.md:4: draft is not supported: set draft under vaultsite",
			"content/n.md:5: unlisted is not supported: set unlisted under vaultsite",
			"content/n.md:6: template is not supported: set template under vaultsite",
			"content/n.md:7: secret is not supported: set secret under vaultsite",
		}, false},
		{"tags type", "---\ntitle: T\ntags: 7\n---\n", []string{"content/n.md:3: tags must be a list of strings"}, false},
		{"tags element", "---\ntitle: T\ntags:\n  - a\n  - 7\n---\n", []string{"content/n.md:5: tags must be a list of strings"}, false},
		{"tags alias element", "---\ntitle: T\nx: &x\n  - a\n  - 7\ntags: *x\n---\n", []string{"content/n.md:5: tags must be a list of strings"}, false},
		{"date type", "---\ntitle: T\ndate: 20240115\n---\n", []string{"content/n.md:3: date must be a date"}, false},
		{"date text", "---\ntitle: T\nupdated: \"January 15\"\n---\n", []string{`content/n.md:3: updated: "January 15" is not a date: want YYYY-MM-DD or an RFC 3339 time`}, false},
		{"template type", "---\ntitle: T\nvaultsite: {template: [a]}\n---\n", []string{"content/n.md:3: vaultsite.template must be a string"}, false},
		{"several", "---\ntitle: 1\ndescription: 2\n---\n", []string{
			"content/n.md:2: title must be a string",
			"content/n.md:3: description must be a string",
		}, false},

		{"bad tags", "---\ntitle: T\ntags: [ok, \"a b\", \"2024\", a//b, /a, \"#\", \"2024/trip\"]\n---\n", []string{
			`content/n.md:3: warning: tag "a b" ignored: it contains ' '; a tag may have only letters, digits, _, -, and /`,
			`content/n.md:3: warning: tag "2024" ignored: it has only digits`,
			`content/n.md:3: warning: tag "a//b" ignored: it has an empty level`,
			`content/n.md:3: warning: tag "/a" ignored: it has an empty level`,
			`content/n.md:3: warning: tag "#" ignored: it is empty`,
		}, false},

		{"unclosed", "---\ntitle: x\nBody\n", []string{"content/n.md:1: front matter is not closed: no second --- line"}, true},
		{"yaml error", "---\ntitle: ok\ntags: [a, b\n---\n", []string{"content/n.md:4: did not find expected ',' or ']'"}, true},
		{"not a mapping", "---\n- a\n- b\n---\n", []string{"content/n.md:2: front matter must be a mapping of keys to values"}, true},
		{"scalar", "---\njust text\n---\n", []string{"content/n.md:2: front matter must be a mapping of keys to values"}, true},
		{"duplicate key", "---\ntitle: a\ntitle: b\n---\n", []string{`content/n.md:3: key "title" is already set on line 2`}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, diags := scan(t, map[string]string{"n.md": tt.note}, Options{})
			if !reflect.DeepEqual(diags, tt.want) {
				t.Errorf("diagnostics:\n  %s\nwant:\n  %s", strings.Join(diags, "\n  "), strings.Join(tt.want, "\n  "))
			}
			_, st := x.Lookup("n.md")
			if tt.gone != (st == Missing) {
				t.Errorf("Lookup status = %v, want gone = %v", st, tt.gone)
			}
		})
	}
}

func TestBadPropertyKeepsDefault(t *testing.T) {
	x, _ := scan(t, map[string]string{"n.md": "---\ntitle: 7\ntags: [good, \"bad tag\"]\n---\n"}, Options{})
	f, _ := x.Lookup("n.md")
	n := f.Note
	if n.Title != "" || n.URL != "/n/" || !reflect.DeepEqual(n.Tags, []string{"good"}) {
		t.Errorf("note = %+v", n)
	}
	if n.Meta["title"] != 7 {
		t.Errorf("Meta = %v", n.Meta)
	}
}

func TestDrafts(t *testing.T) {
	files := map[string]string{
		"pub.md": "---\ntitle: Published\n---\n",
		// Omitted drafts skip validation of all but their options' names.
		"draft.md":      "---\nvaultsite: {draft: true, unlisted: 7}\ntitle: 12\ndate: nonsense\ntags: [\"a b\"]\n---\n",
		"not-draft.md":  "---\ntitle: T\nvaultsite: {draft: false}\n---\n",
		"null-draft.md": "---\ntitle: T\nvaultsite: {draft:}\n---\n",
	}

	x, diags := scan(t, files, Options{})
	if len(diags) != 0 {
		t.Errorf("diagnostics without drafts: %q", diags)
	}
	if _, st := x.Lookup("draft.md"); st != Missing {
		t.Errorf("draft status = %v, want Missing", st)
	}
	if len(x.Notes()) != 3 {
		t.Errorf("%d notes, want 3", len(x.Notes()))
	}
	for _, n := range x.Notes() {
		if n.Draft {
			t.Errorf("%s has Draft set", n.Path)
		}
	}

	x, diags = scan(t, files, Options{Drafts: true})
	f, st := x.Lookup("draft.md")
	if st != Found || !f.Note.Draft {
		t.Fatalf("with drafts: status = %v, file = %+v", st, f)
	}
	if len(diags) != 4 {
		t.Errorf("diagnostics with drafts: %q", diags)
	}
	if len(x.Notes()) != 4 {
		t.Errorf("%d notes with drafts, want 4", len(x.Notes()))
	}
}

func TestExclusions(t *testing.T) {
	const note = "---\ntitle: T\n---\n"
	x, diags := scan(t, map[string]string{
		"index.md":             note,
		"Templates/note.md":    "---\ntitle: 1\n---\n",
		"Templates/sub/x.md":   "",
		"Daily/2024-01-01.md":  "",
		"Daily2/keep.md":       note,
		"articles/scratch.tmp": "",
		"articles/keep.md":     note,
	}, Options{Exclude: []string{"Templates/**", "Daily", "**/*.tmp"}})
	if len(diags) != 0 {
		t.Errorf("an excluded file was read: %q", diags)
	}
	var got []string
	for _, n := range x.Notes() {
		got = append(got, n.Path)
	}
	if want := []string{"Daily2/keep.md", "articles/keep.md", "index.md"}; !reflect.DeepEqual(got, want) {
		t.Errorf("notes = %q, want %q", got, want)
	}
	for _, p := range []string{"Templates/note.md", "Templates/sub/x.md", "Templates", "Daily/2024-01-01.md", "articles/scratch.tmp"} {
		if _, st := x.Lookup(p); st != Excluded {
			t.Errorf("Lookup(%q) status = %v, want Excluded", p, st)
		}
	}
	if _, st := x.Lookup("articles/typo.md"); st != Missing {
		t.Errorf("a missing file is reported as %v", st)
	}
}

func TestSymlinks(t *testing.T) {
	outside := writeDir(t, map[string]string{"real.md": "---\ntitle: Linked\n---\n", "dir/inner.md": ""})
	root := writeDir(t, map[string]string{"index.md": "---\ntitle: T\n---\n", "sub/x.txt": ""})
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("cannot make a symbolic link: %v", err)
		}
	}
	link(filepath.Join(outside, "real.md"), "link.md")
	link(filepath.Join(outside, "dir"), "sub/linked-dir")
	link(filepath.Join(outside, "gone"), "sub/broken.md")

	var out bytes.Buffer
	x, err := Scan(Options{Root: root}, diag.New(&out))
	if err != nil {
		t.Fatal(err)
	}
	f, st := x.Lookup("link.md")
	if st != Found || f.Note == nil || f.Note.Title != "Linked" {
		t.Errorf("file link: status = %v, file = %+v", st, f)
	}
	if _, st := x.Lookup("sub/linked-dir/inner.md"); st != Missing {
		t.Errorf("a nested directory link was followed: status = %v", st)
	}
	got := out.String()
	if !strings.Contains(got, "content/sub/linked-dir: warning: symbolic link to a directory skipped; only a link at the top of content/ is a mount\n") {
		t.Errorf("no warning for the directory link:\n%s", got)
	}
	if !strings.Contains(got, "content/sub/broken.md: ") || strings.Contains(got, "broken.md: warning") {
		t.Errorf("no error for the broken link:\n%s", got)
	}
}

func TestUnreadableExcludedIndex(t *testing.T) {
	root := writeDir(t, map[string]string{"trips/day1.md": "---\ntitle: T\n---\n"})
	if err := os.Symlink(filepath.Join(root, "gone"), filepath.Join(root, "trips", "index.md")); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	var out bytes.Buffer
	if _, err := Scan(Options{Root: root, Exclude: []string{"trips/index.md"}}, diag.New(&out)); err != nil {
		t.Fatal(err)
	}
	// The index could protect day1.md with a secret.
	if got := out.String(); !strings.HasPrefix(got, "content/trips/index.md: ") || strings.Contains(got, "warning") {
		t.Errorf("diagnostics = %q, want an error for content/trips/index.md", got)
	}
}

func TestMounts(t *testing.T) {
	archive := writeDir(t, map[string]string{
		"3c/3cf3.jpg":       "jpeg",
		"3c/3cf3.thumb.jpg": "thumb",
		"manifest.json":     "{}",
		"notes/n.md":        "not a note",
		"bad name.txt":      "",
	})
	root := writeDir(t, map[string]string{"index.md": "---\ntitle: T\n---\n"})
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(archive, filepath.Join(root, "photos")); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	if err := os.Symlink(filepath.Join(archive, "gone"), filepath.Join(root, "unplugged")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	x, err := Scan(Options{Root: root}, diag.New(&out))
	if err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Errorf("diagnostics:\n%s", &out)
	}
	if !x.mounts["photos"] || !x.mounts["unplugged"] || x.mounts["index.md"] {
		t.Errorf("mounts are not recognized")
	}
	if walked := slices.Sorted(maps.Keys(x.files)); !reflect.DeepEqual(walked, []string{"index.md"}) {
		t.Errorf("files = %q; a mount must not be walked", walked)
	}
	if len(x.Notes()) != 1 {
		t.Errorf("%d notes; files in a mount are not notes", len(x.Notes()))
	}

	f, st := x.Lookup("photos/3c/3cf3.jpg")
	if st != Found || f.URL != "/photos/3c/3cf3.jpg" || f.Size != 4 || f.Note != nil || f.Source != filepath.Join(root, "photos", "3c", "3cf3.jpg") {
		t.Errorf("photo: status = %v, file = %+v", st, f)
	}
	if again, _ := x.Lookup("photos/3c/3cf3.jpg"); again != f {
		t.Errorf("a second lookup returned a different file")
	}
	if f, st := x.Lookup("photos/notes/n.md"); st != Found || f.Note != nil || f.URL != "/photos/notes/n.md" {
		t.Errorf("a .md file in a mount: status = %v, file = %+v", st, f)
	}
	for _, p := range []string{"photos/3c/nope.jpg", "photos/3c", "photos/bad name.txt", "photos/../x", "photos/3C/3cf3.jpg", "photos/3c/3cf3.JPG"} {
		if _, st := x.Lookup(p); st != MissingFromMount {
			t.Errorf("Lookup(%q) status = %v, want MissingFromMount", p, st)
		}
	}
	if _, st := x.Lookup("unplugged/3c/3cf3.jpg"); st != MountMissing {
		t.Errorf("a missing mount: status = %v, want MountMissing", st)
	}
	if _, st := x.Lookup("photos"); st != Missing {
		t.Errorf("the mount itself: status = %v, want Missing", st)
	}
}

func TestBrokenTopLevelLinks(t *testing.T) {
	root := writeDir(t, map[string]string{"index.md": "---\ntitle: T\n---\n"})
	for name, target := range map[string]string{
		"about.md": "gone.md",
		"loop":     "loop", // a failure other than a missing target
		"photos":   "gone",
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("cannot make a symbolic link: %v", err)
		}
	}
	var out bytes.Buffer
	rep := diag.New(&out)
	if _, err := Scan(Options{Root: root}, rep); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !rep.Failed(false) || !strings.Contains(got, "content/about.md: ") || !strings.Contains(got, "content/loop: ") {
		t.Errorf("want errors for about.md and loop:\n%s", got)
	}
	if strings.Contains(got, "content/photos") {
		t.Errorf("an unused missing mount was reported:\n%s", got)
	}
}

func TestBodyOfChangedNote(t *testing.T) {
	const before = "---\ntitle: T\n---\nBody\n"
	tests := []struct{ name, after string }{
		{"made a draft", "---\ntitle: T\nvaultsite: {draft: true}\n---\nUnfinished\n"},
		{"equal length", "---\ntitle: U\n---\nBody\n"},
		{"shorter", "---\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := writeDir(t, map[string]string{"index.md": before})
			x, err := Scan(Options{Root: root}, diag.New(nil))
			if err != nil {
				t.Fatal(err)
			}
			n := x.Notes()[0]
			if err := os.WriteFile(n.Source, []byte(tt.after), 0o644); err != nil {
				t.Fatal(err)
			}
			if body, err := n.Body(); err == nil || body != nil {
				t.Errorf("Body = %q, %v; want an error", body, err)
			}
		})
	}
}

func TestScanMissingRoot(t *testing.T) {
	if _, err := Scan(Options{Root: filepath.Join(t.TempDir(), "nope")}, diag.New(nil)); err == nil {
		t.Error("Scan of a missing root succeeded")
	}
}
