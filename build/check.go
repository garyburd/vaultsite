package build

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/garyburd/vaultsite/content"
	"github.com/garyburd/vaultsite/diag"
	"github.com/garyburd/vaultsite/site"
	"github.com/garyburd/vaultsite/tmpl"
	"github.com/garyburd/vaultsite/urlpath"
)

// checkTokens returns an error if data, the output at u, has a token of a
// protected URL that u is not under. It does not print the token. Escaping
// does not change a token, so a search of the bytes finds it.
func (b *builder) checkTokens(u string, data []byte) error {
	for _, s := range b.index.Secrets() {
		if !strings.HasPrefix(u, s.Prefix) && bytes.Contains(data, []byte(s.Token)) {
			return fmt.Errorf("the output has the secret URL of %s", content.Name(s.Path))
		}
	}
	return nil
}

// checkFragments reports fragments that name no ID in their target note,
// after all notes render.
func (b *builder) checkFragments() {
	for _, l := range b.fragLinks {
		ids, ok := b.ids[l.target]
		if !ok {
			// The note was not rendered, and that was reported.
			continue
		}
		if !slices.Contains(ids, l.fragment) {
			b.rep.Warnf(l.pos, "ID %q not found in %s", l.fragment, content.Name(l.target))
		}
	}
}

// trimQuery returns target without its query and fragment.
func trimQuery(target string) string {
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		return target[:i]
	}
	return target
}

// isPublished looks up a site URL by output key, ignoring query and fragment.
// Thus /foo/ and /foo/index.html resolve to the same resource.
func (b *builder) isPublished(target string) bool {
	key, err := urlpath.Key(trimQuery(target))
	if err != nil {
		return false
	}
	return b.m.ByKey(key) != nil || b.media["/"+key] != nil
}

// checkSiteLinks reports unpublished link and redirect targets, ignoring queries
// and fragments. Call it after all publication; later notes may publish targets.
func (b *builder) checkSiteLinks() {
	for _, l := range b.siteLinks {
		if !b.isPublished(l.target) {
			b.rep.Warnf(l.pos, "unresolved site link %q", l.target)
		}
	}
	for _, r := range b.redirects {
		if !b.isPublished(r.target) {
			b.rep.Warnf(diag.Pos{Path: tmpl.BuildPath}, "redirect %q has unresolved target %q", r.oldURL, r.target)
		}
	}
	if u := b.cfg.Serve.NotFound; u != "" && !b.isPublished(u) {
		b.rep.Warnf(diag.Pos{Path: site.File}, "serve.not_found %q is not published", u)
	}
}
