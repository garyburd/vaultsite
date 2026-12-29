package content

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/resource"
	"github.com/garyburd/vaultsite/site"
)

// tokenMark separates a path element from its token. Names in the content
// directory cannot have it.
const tokenMark = "~"

const secretKey = "secret"

// Protection lists the protected prefixes of a URL: the parts of it, each
// ending in "/", that end with a token. It is empty for an unprotected URL.
type Protection []string

// VisibleFrom reports whether a page at url, a canonical URL, may link to
// the URL with protection p: url is under every prefix.
func (p Protection) VisibleFrom(url string) bool {
	for _, prefix := range p {
		if !strings.HasPrefix(url, prefix) {
			return false
		}
	}
	return true
}

// Secret is a secret set in a note. It puts a token that cannot be guessed in
// URLs. Set in an index note, it protects the directory: everything published
// from it gets a URL under the token. Set in another note, it protects that
// note. The note need not be published: an index note that is a draft or
// excluded still protects its directory.
type Secret struct {
	// Path is the content path of the note that sets the secret.
	Path string
	// Token is the token in the URLs that the secret protects.
	Token string
	// Prefix is the URL prefix ending with the token and "/".
	Prefix string

	line int
}

// secretToken returns the token for a secret set in the note whose URL,
// without tokens, is url. Including the URL keeps a reader of one page from
// learning the token of another with the same secret.
func secretToken(key, url, secret string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(url + "\x00" + secret))
	return resource.HashName([sha256.Size]byte(h.Sum(nil)))
}

// readSecret returns the note's secret and whether the property is present.
// Null and empty values are errors: one is more likely a mistake than a page
// meant to be public.
func readSecret(p *properties, ps *problems) (secret string, present bool) {
	p = p.options
	v, present := p.meta[secretKey]
	if !present {
		return "", false
	}
	switch s, ok := v.(string); {
	case v == nil, ok && strings.TrimSpace(s) == "":
		ps.errorf(p.line(secretKey), "%s is empty", p.name(secretKey))
	case !ok:
		ps.errorf(p.line(secretKey), "%s must be a string", p.name(secretKey))
	default:
		return s, true
	}
	return "", true
}

// addSecret records the secret that a note's properties set, if any.
func (x *Index) addSecret(contentPath string, p *properties, ps *problems) {
	secret, present := readSecret(p, ps)
	if !present {
		return
	}
	line, name := p.options.line(secretKey), p.options.name(secretKey)
	url := noteURL(contentPath)
	if url == "/" {
		ps.errorf(line, "%s cannot protect the whole site: the root has no path element for the token", name)
		return
	}
	// With an invalid key or secret, the build fails, but a preview still
	// treats the pages as protected.
	if x.opts.SecretKey == "" {
		ps.errorf(line, "%s needs secret_key in %s", name, site.File)
	}
	x.secrets[contentPath] = &Secret{
		Path:  contentPath,
		Token: secretToken(x.opts.SecretKey, url, secret),
		line:  line,
	}
}

// scanUnpublishedIndex checks an index note that is excluded and reads its
// secret, since the rest of its directory is published.
func (x *Index) scanUnpublishedIndex(contentPath, source string, rep *diag.Reporter) {
	ps := &problems{rep: rep, name: Name(contentPath)}
	if _, props := readProperties(source, ps); props != nil {
		x.checkUnpublished(contentPath, props, ps)
	}
}

// checkMountIndex reports a secret in the index.md of the mount at
// contentPath, which would have no effect. Other problems in the file do not
// matter, since it is not a note of the site.
func (x *Index) checkMountIndex(contentPath, source string, rep *diag.Reporter) {
	ignored := &problems{rep: diag.New(nil)}
	_, props := readProperties(filepath.Join(source, IndexName), ignored)
	if props == nil {
		return
	}
	if _, ok := props.options.meta[secretKey]; ok {
		rep.Errorf(diag.Pos{Path: Name(contentPath + "/" + IndexName), Line: props.options.line(secretKey)},
			"%s has no effect in a mount: files linked from it keep their ordinary URLs", props.options.name(secretKey))
	}
}

// checkUnpublished reads the secret of a note that is not published, and
// checks the names of its options.
func (x *Index) checkUnpublished(contentPath string, p *properties, ps *problems) {
	x.addSecret(contentPath, p, ps)
	checkNames(p, ps)
}

// protect sets the URLs of the scanned files, once every secret is known.
func (x *Index) protect(rep *diag.Reporter) {
	for _, p := range slices.Sorted(maps.Keys(x.secrets)) {
		s := x.secrets[p]
		dir := strings.TrimSuffix(p, ".md")
		switch {
		case path.Base(p) == IndexName:
		case x.mounts[dir]:
			rep.Errorf(diag.Pos{Path: Name(p), Line: s.line}, "%s does not protect the mount %s/, and nothing can: move files that need a secret into a directory of %s/",
				optionsKey+"."+secretKey, Name(dir), site.ContentDir)
		case x.dirs[dir]:
			rep.Errorf(diag.Pos{Path: Name(p), Line: s.line}, "%s does not protect the directory %s/; set it in %s/%s",
				optionsKey+"."+secretKey, Name(dir), Name(dir), IndexName)
		}
		// The last prefix of the note's own URL ends with its token.
		_, prot := x.protectedURL(p)
		s.Prefix = prot[len(prot)-1]
	}
	for _, f := range x.files {
		f.URL, f.Protection = x.protectedURL(f.Path)
	}

	// Tokens must not hide a collision, or both pages would be published.
	first := make(map[string]*Note)
	for _, n := range x.notes {
		u := noteURL(n.Path)
		if f := first[u]; f == nil {
			first[u] = n
		} else if f.URL != n.URL {
			rep.Errorf(diag.Pos{Path: Name(n.Path)}, "%s and %s both produce %s without their secrets", Name(f.Path), Name(n.Path), u)
		}
	}
}

// protectedURL returns the URL of the file at contentPath, with the tokens
// of the secrets that protect it.
func (x *Index) protectedURL(contentPath string) (string, Protection) {
	var b strings.Builder
	var prot Protection
	b.WriteByte('/')
	element := func(name string, s *Secret) {
		b.WriteString(name)
		if s != nil {
			b.WriteString(tokenMark + s.Token)
		}
		b.WriteByte('/')
		if s != nil {
			prot = append(prot, b.String())
		}
	}
	rest, dir := contentPath, ""
	for {
		name, after, ok := strings.Cut(rest, "/")
		if !ok {
			break
		}
		dir += name + "/"
		element(name, x.secrets[dir+IndexName])
		rest = after
	}
	switch stem, isNote := strings.CutSuffix(rest, ".md"); {
	case rest == IndexName:
	case isNote:
		element(stem, x.secrets[contentPath])
	default:
		b.WriteString(rest)
	}
	return b.String(), prot
}

// Secrets returns the secrets set in the content directory, in content-path
// order, including those of unpublished notes.
func (x *Index) Secrets() []*Secret {
	return slices.SortedFunc(maps.Values(x.secrets), func(a, b *Secret) int { return cmp.Compare(a.Path, b.Path) })
}
