# vaultsite user guide

Install vaultsite with the [build instructions](README.md#building-vaultsite).
Commands assume `vaultsite` is on your `PATH`.

- [Getting started](#getting-started)
- [Commands](#commands)
- [Configuration](#configuration)
- [Writing notes](#writing-notes)
- [Secret pages](#secret-pages)
- [Links and embeds](#links-and-embeds)
- [Markdown features](#markdown-features)
- [Templates](#templates)
- [Assets and static files](#assets-and-static-files)
- [Deploying to Cloudflare](#deploying-to-cloudflare)
- [Deploying to S3](#deploying-to-s3)
- [Local state](#local-state)
- [Troubleshooting](#troubleshooting)

## Getting started

A site is a directory with `site.yaml` in it. Notes and the files they link
to live in its `content/` directory; configuration, templates, and other
[site files](#site-files) are beside it.

Create this directory structure:

```text
my-site/
  site.yaml
  content/
    index.md
  templates/
    _default.html
```

Use your site's public origin in `my-site/site.yaml`, with no trailing slash:

```yaml
base_url: https://example.com
```

Write `my-site/content/index.md`:

```markdown
---
title: Home
---
Welcome to my site.
```

Create `my-site/templates/_default.html`:

```gotemplate
<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{block "title" .}}{{with .Page}}{{.Title}}{{end}}{{end}}</title>
  <link rel="canonical" href="{{url.Abs .URL}}">
  {{block "head" .}}{{end}}
</head>
<body>
  <main>
    {{block "body" .}}
      {{with .Page}}<h1>{{.Title}}</h1>{{end}}
      {{.Content}}
    {{end}}
  </main>
</body>
</html>
```

Check the site and start a preview:

```sh
vaultsite check -strict my-site
vaultsite serve my-site
```

Open `http://127.0.0.1:8080/`. After editing a note or template, click
**Reload**. The progress page shows diagnostics; click **Return to page**
when the build finishes. Stop the server with Ctrl-C; if it is still
finishing a build, press Ctrl-C again to exit at once.

To put the site online, follow
[Deploying to Cloudflare](#deploying-to-cloudflare) or
[Deploying to S3](#deploying-to-s3).

## Commands

```text
vaultsite [-v] <command> [flags] [dir]
```

Commands search from `dir` upward for the site root, the nearest directory
with `site.yaml` in it. `dir` defaults to the current directory. Put `-v` before the command to log
`File <source> -> <url>` for each resource, and command flags before `dir`.
Use `vaultsite -h` or `vaultsite <command> -h` for help. Output goes to stderr,
except what `url` and `builtin` print.

| Command | Flags | Purpose |
| ------- | ----- | ------- |
| `check` | `-strict` | Validate the site. Warnings fail the check only with `-strict`. |
| `serve` | `-addr`, `-drafts` | Preview the site over HTTP. |
| `cf-deploy` | `-n`, `-f` | Publish the site to Cloudflare. See [Deploying to Cloudflare](#deploying-to-cloudflare). |
| `cf-health` | | Probe the site that Cloudflare serves. See [Checking the setup](#checking-the-setup). |
| `s3-deploy` | `-n`, `-f`, `-i` | Synchronize the site to S3. See [Deploying to S3](#deploying-to-s3). |
| `s3-invalidate` | | Invalidate the site's CloudFront cache without building or uploading. |
| `url` | | Print the public URL of a published note, to share a [secret page](#secret-pages). Takes a content path before `dir`, as in `vaultsite url trips/index.md`. |
| `builtin` | | List the [built-in assets](#assets-and-static-files), or print one to stdout. Takes an asset name instead of `dir`. |

### Checking

```sh
vaultsite -v check -strict my-site
```

A check builds and validates the site without resizing images.
Exit status is 0 for success, 1 for a failed check or operation, and 2 for
usage errors or help. Image generation or uploads may still fail later.

### Previewing

| Flag | Default | Effect |
| ---- | ------- | ------ |
| `-addr` | `127.0.0.1:8080` | Listen address. |
| `-drafts` | `false` | Include draft notes, including in generated listings and feeds. |

```sh
vaultsite serve -drafts -addr 127.0.0.1:8081 my-site
```

The server builds at startup and serves partial output if the build fails.
Every HTML page, including the page for a missing URL, has a **Reload**
button that rebuilds the site. Failed reloads keep the previous build. Reloads run one at a time; leaving the progress page
cancels unfinished work. The page stays open when finished.

Missing URLs return status 404. For a custom error page, set `serve.not_found`
to a published URL such as `/404.html`. An unpublished target warns and falls
back to the built-in page. Configure an S3 site's error page separately.

The first request for an image variant generates it from the original, which
can take about a second. The server does not keep variants; it relies on the
browser's cache and generates a variant again if the browser requests it again.

Preview responses disable browser caching, except for content-addressed
files under `/_assets/` and `/_media/`, whose URLs change with their content. Responses
support HEAD, and all but HTML pages support byte ranges. Canonical URLs use
`base_url`; ordinary links stay on the preview server.

## Configuration

### Site files

| Path in the site root | Purpose |
| ---- | ------- |
| `site.yaml` | Site configuration. |
| `content/` | Notes and the files they link to, published at URLs from their [paths](#urls). |
| `templates/` | Page templates and optional `_build.tmpl`. |
| `templates/_partials/` | Shared template definitions. |
| `assets/` | Files published at content-addressed URLs through [template asset helpers](#assets-and-static-files). |
| `static/` | Files always published unchanged at their own paths. |
| `state/` | [Local state](#local-state); not part of the site. |

Only configuration, `content/`, and the templates your notes use are
required. Nothing outside `content/`, `static/`, and `assets/` is published.
A site without a published note is an error, since deploying it would delete
the published site.

| Directory | URL | Published | Processing |
| --------- | --- | --------- | ---------- |
| `content/` | From the content path | Notes, unless drafts or excluded; other files only when a published note links to them | Notes are rendered; images get responsive variants |
| `static/` | Path under `static/` | Always | None |
| `assets/` | From the file's bytes | When a template names it | CSS and JavaScript are minified and joined |

Use `content/` for what notes link to, `static/` for files that need a fixed
URL and are never linked, such as `robots.txt` and `.well-known/`, and
`assets/` for files that templates load. A URL produced by two directories is
an error.

Diagnostic paths are relative to the site root, such as
`content/articles/azt.md:12` or `templates/_default.html:3`. Run from the
root, `vaultsite check` output loads into an editor's error list, such as
Neovim's quickfix list with `:make`.

### Settings

| Key | Default | Meaning |
| --- | ------- | ------- |
| `base_url` | Required | Public HTTP(S) origin, such as `https://example.com`. No path, trailing slash, query, or fragment. |
| `secret_key` | None | Key for the URLs of [secret pages](#secret-pages): at least 32 characters, and never changed. |
| `params` | `{}` | Values available to templates as `.Site.Params`. |
| `exclude` | `[]` | Content-path globs excluded from publication and link lookup. `**` matches across directories. |
| `markdown.figures` | `true` | Turn image-led top-level paragraphs into [figures](#figures). |
| `images.quality` | `87` | JPEG variant quality, an integer from 1 to 100. Changing it produces new variant URLs. |
| `serve.not_found` | Built-in page | Site URL of the page [`vaultsite serve`](#previewing) shows for missing URLs, such as `/404.html`. A Cloudflare deployment uses it too. |
| `cloudflare.account_id` | `CLOUDFLARE_ACCOUNT_ID` | Cloudflare account ID. |
| `cloudflare.worker` | Host of `base_url`, with `-` for `.` | Name of the Worker that serves the site. |
| `cloudflare.media.bucket` | Required | R2 bucket for images. Sites can share one. |
| `cloudflare.media.url` | Required | Public origin of the bucket, such as `https://media.example.com`. |
| `cloudflare.media.prefix` | Host of `base_url` | Directory of the bucket for this site's images. It must differ between sites that share a bucket. Use ASCII letters, digits, dots, hyphens, and underscores, starting with a letter or digit. Required if the host of `base_url` has other characters, as in `münchen.example`. |
| `s3.bucket` | Host of `base_url` | Destination bucket. |
| `s3.region` | Discovered | Bucket region. |
| `s3.cloudfront_distribution_id` | Discovered | Distribution whose aliases include the `base_url` host. No match means no invalidation, noted in the log. |

For example:

```yaml
base_url: https://example.com
params:
  author: Gary
exclude: ["private/**"]
markdown:
  figures: true
images:
  quality: 87
serve:
  not_found: /404.html
s3:
  bucket: example.com
  region: us-west-2
  cloudfront_distribution_id: E123ABC
```

Unknown keys and invalid values produce errors with their `site.yaml` line.
Quote YAML strings that could be read as numbers or dates. Null means absent.

## Writing notes

### Front matter

A note may begin with YAML between two `---` lines:

```markdown
---
title: First walk
description: An afternoon above the valley.
date: 2026-10-04
tags: [walking, photos/alaska]
---
The walk begins here.
```

The opening delimiter must be the first line; a UTF-8 BOM and trailing
spaces, tabs, or CR are allowed. Missing closing delimiters and malformed
YAML are errors. Empty front matter is valid.

Properties that describe the note have plain names:

| Property | Type | Effect |
| -------- | ---- | ------ |
| `title` | String | Page title. Required for every published note. |
| `description` | String | Description available to templates and feeds. No default. |
| `tags` | String or list of strings | Hierarchical tags, described below. |
| `date` | Date or timestamp | Publication time. |
| `updated` | Date or timestamp | Modification time. No default. |

The `vaultsite` property holds publishing options, so that they cannot clash
with your own properties:

```yaml
vaultsite:
  unlisted: true
  template: list.html
```

| Option | Type | Effect |
| -------- | ---- | ------ |
| `draft` | Bool | Omit from publication except with `serve -drafts`. Default `false`. |
| `unlisted` | Bool | Omit from default listings while keeping the page published. Default `false`. |
| `template` | String | Exact HTML [template](#templates) filename, including extension. Defaults to `_default.html`. |
| `secret` | String | Publish at a URL that cannot be guessed. See [Secret pages](#secret-pages). |

Custom properties pass through to `.Page.Meta`. Known properties require
their listed types: `draft: "yes"` under `vaultsite`, `title: 2024`, and
numeric tag items are errors. Null means absent, except that a null `secret`
is an error.

So that a mistake doesn't publish a note meant to be a draft, these are
errors, even in a draft:

- `vaultsite` in any other letter case, such as `Vaultsite`.
- An unknown option under `vaultsite`, such as `drafts` or `Draft`.

In a published note, so is an option set outside `vaultsite`, such as a
top-level `draft`.

### Drafts and exclusions

The `draft` option omits a note from publication, queries, and link lookup.
Links to drafts warn as unresolved. `serve -drafts` includes and fully
validates them, with `.Page.Draft` set; add any draft banner in your template.

The `unlisted` option omits a published page from default listings. It remains
available by direct link and through `pages.IncludeUnlisted` and `pages.Get`.
It is not private; see [Secret pages](#secret-pages).

Paths that `exclude` matches are skipped, and links to them warn as
excluded. File symlinks are followed. A directory symlink at the top of
`content/` is a [mount](#mounts); others warn and are skipped. Content files
other than notes publish only when referenced by a published note. Use [`static/`](#assets-and-static-files) for files that
must always be present.

### URLs

A **content path** is a slash-separated path relative to `content/`, such as
`articles/azt.md`. `.Page.Path`, `pages.Get`, `pages.Glob`, and `exclude`
use content paths, and [links](#links-and-embeds) resolve to them. Published
URLs come from them:

| Content path | URL |
| ------------ | --- |
| `index.md` | `/` |
| `articles/index.md` | `/articles/` |
| `articles/azt.md` | `/articles/azt/` |
| `files/route.pdf` | `/files/route.pdf`, when linked |

A [secret](#secret-pages) adds a token to the URL. To change a note's URL
otherwise, move the file, and keep the old URL working with
[`publish.Redirect`](#feeds-and-redirects). Other URL shapes, such as
`/error.html`, come from [`publish.Render`](#generating-pages) or `static/`.

Every file and directory name in `content/` uses ASCII letters, digits, `-`,
`_`, and `.`, so that links and URLs need no percent-encoding. Other names
are errors, and a directory with such a name is skipped. Case is kept:
`Animals.md` publishes at `/Animals/`.

Generated output URLs must start with `/`. Use letters, digits, `-`, `.`,
`_`, `~`, `/`, and percent escapes; encode spaces as `%20`. Empty path
segments, `.` or `..` segments, NUL bytes, malformed escapes, and encoded
slashes are invalid. Queries and fragments do not belong in output URLs.
Invalid generated output URLs fail the build.

URLs are canonicalized: `/%41bc/` becomes `/Abc/`, and percent escapes use
uppercase hex. Paths are case-sensitive. Directory URLs represent
`index.html`, so `/foo/` and `/foo/index.html` collide, as do `foo.md` and
`foo/index.md`, while `/Foo/` and `/foo/` do not. Preview requests accept
either directory spelling. Do not publish your own pages or static files
under the reserved `/_assets/` and `/_media/`.

### Tags and dates

Tags are case-insensitive. `Photos/Alaska` also belongs to `photos`; templates
see lowercase tags and use `pages.TagName` for display spelling. A leading
`#` is removed. Tags allow letters, digits, `_`, `-`, and `/`, must contain
a non-digit, and cannot have empty path segments. Invalid tags warn and are
ignored.

Dates accept `YYYY-MM-DD` or RFC 3339 timestamps, quoted or unquoted. YAML
also accepts forms such as `2024-1-5` and `2024-01-15 10:00:00` (UTC).
Date-only values use midnight UTC; timestamps retain their offset. Formatting
uses that location, while comparisons use the instant. Invalid dates are
errors. Absent dates appear as zero times on `.Page` and as nil in queries
using `"$date"` or `"$updated"`.

## Secret pages

A secret gives a note a URL that cannot be guessed, for pages meant for a few
people:

```markdown
---
title: Day one
vaultsite:
  secret: "1"
---
```

```text
content/trips/day1.md    /trips/day1~k3v7xq2m7pfw4hzt6rbnc5ad/
```

The part after `~` is a **token**, made from the site's secret key, the note's
path, and the secret. The key keeps it from being guessed, so a secret can be
short. It must be a string that isn't empty; quote it if it could be read as a
number.

This is not access control. Anyone with the link can read the page or pass
it on, and the link appears in browser histories and server logs. vaultsite
keeps the link off the rest of the site, and changing the secret retires it.

### Creating the key

Create the key once, from the site's root, with one of these commands:

```sh
echo "secret_key: $(uuidgen)" >> site.yaml               # macOS
echo "secret_key: $(uuidgen -r)" >> site.yaml            # Linux
echo "secret_key: $(openssl rand -hex 32)" >> site.yaml  # either
```

On Linux, `uuidgen` without `-r` can make a UUID from the time and the
machine's network address, which can be guessed.

Never change the key, even its case: that changes the URL of every secret
page. Keep the repository private, since it holds the key and the notes.

### Protected paths

Set in `index.md`, a secret protects the directory. Every note and file
published from it gets a URL under the token. Set in another note, it protects
that note.

| Secret set in | URLs |
| ------------- | ---- |
| `trips/index.md` | `/trips~TOKEN/`, `/trips~TOKEN/day1/`, `/trips~TOKEN/route.pdf` |
| `trips/day1.md` | `/trips/day1~TOKEN/` |
| Both | `/trips~TOKEN/`, `/trips~TOKEN/day1~TOKEN2/` |

Content paths don't change, so links within a protected directory follow the
token. The root `index.md` cannot have a secret. A draft or excluded
`index.md` still protects its directory.

Files linked from a single protected note keep their ordinary URLs, unless
they are in a protected directory. Files in a [mount](#mounts) always do; copy
a file that needs a secret into a protected directory. [Image](#images) URLs never have a token:
they come from the image's content and are hard to guess. Files in `static/`
and `assets/` are not protected.

Print the URL to share:

```console
$ vaultsite url trips/index.md
https://example.com/trips~k3v7xq2m7pfw4hzt6rbnc5ad/
```

### Listings and links

A protected page is **visible from** a URL that is under every token in the
page's own URL. A protected directory's index is visible from the pages in the
directory, but not from above it. A single protected note is visible only from
itself.

[Page queries](#page-queries) leave out protected pages, so they don't appear
in listings, tag pages, or feeds. A page can list those that are visible from
it with `pages.VisibleFrom`.

These are errors, with no override:

- A note's link or embed of a protected note, or of a protected file other
  than an image, that is not visible from the note.
- A token in a page or a [generated output](#generating-pages) that is not
  under that token. This covers raw HTML, feeds, redirects, and templates.
  It doesn't cover `static/`, `assets/`, or a title printed without its URL.

Ask browsers and search engines not to reveal the URL, in your page head:

```gotemplate
{{with .Page}}{{if .Secret}}
<meta name="robots" content="noindex">
<meta name="referrer" content="no-referrer">
{{end}}{{end}}
```

### Changing and removing secrets

After you change a secret, the next deployment publishes the pages at their
new URLs and deletes the old ones. A browser can keep an old page for an hour,
as can the CDN with `-i=false`. Image URLs don't change: someone who saved one
can open it while any page uses the image.

Moving a protected note changes its token, but turning `foo.md` into
`foo/index.md` does not. Removing a secret publishes the page at its ordinary
URL. **Deleting or moving a protected `index.md` does the same for the rest of
its directory, without a warning.**

These mistakes are errors, so that they don't publish a page at its ordinary
URL:

- An empty or null `secret`, a misspelled option, or a secret with
  no `secret_key` in `site.yaml`.
- A secret in `trips.md` beside a `trips/` directory, which it would not
  protect. Set it in `trips/index.md`.
- A secret in `trips.md` beside a `trips/` mount, or in the `index.md` at the
  top of a mount. Nothing protects a mount.
- `trips.md` and `trips/index.md` together, even if only one has a secret.

## Links and embeds

Use Markdown links with file paths and extensions. A path that starts with
`/` is relative to `content/`; any other path is relative to the linking
note's directory, as in GitHub and other Markdown tools. From
`content/articles/azt.md`:

```markdown
[Arizona Trail, part 2](azt02.md)
[The route](azt02.md#the-route)
[This section](#the-route)
[Home](/index.md)
[Download the map](/files/route.pdf#page=3)
![Ridge at dawn](/photos/ridge.jpg)
[Generated tag page](/tags/walking/)
```

Prefer `/` for links into other directories and into
[mounts](#mounts): such a link keeps working when the note containing it
moves. A relative link breaks then, but suits notes that move together,
such as the chapters of a trip. Paths must match exactly, including case
and extension. A relative path may use `./` and `../`, but not leave
`content/`. Missing note links warn and remain unchanged.

A link with empty text takes the target note's title, so the text follows
the title when it changes: `[](/articles/azt.md)` renders as
`<a href="/articles/azt/">Arizona Trail</a>`. A fragment does not change the
text. Empty text on a link to anything but a note is an error, since only a
note has a title.

A path starting with one `/` that names no note and no file in `content/` or
a mount is a published **site URL**, such as a generated page or a file in
`static/`. A path ending in `.md` always names a note. Site URL links keep
queries and fragments and are checked after the build. They do not publish
content files. External links, including `//host/...`, are unchanged and not
fetched.

A fragment on a note link names an HTML ID in the rendered note: a
[heading ID](#headings-and-ids), or an `id` attribute in raw HTML. Missing
IDs warn. Fragments on other files, such as PDF page numbers, pass through
unchanged.

### Mounts

A **mount** is a symbolic link to a directory at the top of `content/`, such
as a photo archive on another drive:

```sh
ln -s /Volumes/G/photos my-site/content/photos
```

vaultsite does not scan a mount, but links into it resolve, and a linked
file publishes like any other content file. Unlinked files in the mount are
not published. Names in links into a mount follow the same rules as names in
`content/`, and must match the case on disk. A link to a `.md` file in a mount
is an error: a mount holds files, not notes.

A link to a file missing from a mount is an error, as is any link into a
mount whose target is missing, such as an unplugged drive. A machine without
the archive therefore cannot deploy a site without its photos. Commit the
symlink if the target has the same path on every machine; otherwise ignore it
in Git and create it on each machine.

A note can be a symbolic link too, but a missing target is then an error, even
if nothing links to the note.

### Images

```markdown
![Ridge at dawn](/photos/ridge.jpg "View from camp")
```

Supported image formats are JPEG, PNG, GIF, and SVG. Each gets an original URL.
JPEG images (`.jpg`, `.jpeg`) also get smaller JPEG variants at fixed widths:
3000, 2000, 1333, 889, 593, and 395 pixels. A width is skipped when it exceeds
80% of the original's width, so a 3100-pixel image starts at 2000 and an image
narrower than 494 pixels has no variants.
The browser chooses from `srcset`; images use `sizes="auto, 100vw"` and lazy
loading. Known dimensions become `width`, `height`, and `--aspect-ratio`.
Alt text and titles are preserved. Images and their variants publish under
`/_media/` at URLs that depend on content, so identical files share a URL. Ordinary image links also publish and link to the original.

Original bytes are published unchanged, including EXIF metadata such as GPS
coordinates and serial numbers. Remove unwanted metadata before putting the
image in `content/`, for example by exporting from Lightroom without it. JPEG
orientation is honored in dimensions and resized images; avoid CSS that
overrides the browser's orientation of the original.

Use sRGB originals. Variants omit metadata and do not convert colors; a
recognized non-sRGB JPEG or PNG profile produces a warning.

Image limits:

- PNG and GIF images keep their originals and dimensions, without variants
  or `srcset`.
- Other formats, such as WebP and AVIF, are not images: an embed of one is
  rendered as a link with a warning. Export photographs as JPEG.
- SVGs keep their original without variants. Only simple positive root
  `width` and `height` values in pixels are used; other units, percentages,
  `auto`, and `viewBox` fallback are unsupported.
- Images that cannot be probed warn and remain available without dimensions
  or variants. Generation failures appear when previewing or deploying.
- External and site-URL images remain plain images without resizing.

### Other embeds

The same `![alt](target)` syntax handles other content files:

| Target | Output |
| ------ | ------ |
| `.mp4`, `.webm`, `.mov` | Video player with controls and metadata preload. |
| `.mp3`, `.m4a`, `.ogg`, `.flac`, `.wav` | Audio player with controls. |
| `.pdf` | Link with class `embed-pdf`; alt text or filename supplies the label. |
| `.md` | Ordinary note link with a warning. |
| Other files | Published file link with a warning. |

Audio and video use alt text as fallback content. Other media keep readable
URLs from their content paths. Use raw HTML for external players such as YouTube;
external embed syntax produces an image.

## Markdown features

Notes use CommonMark with tables, strikethrough, task lists, footnotes, and
autolinks. A single newline is a soft break; end a line with `\` for a hard
break.

### Headings and IDs

A heading's ID comes from its visible inline text: lowercase it, keep Unicode
letters, marks, numbers, spaces, hyphens, and underscores, then replace each
space with a hyphen. An empty result becomes `section`. Duplicate IDs receive
`-1`, `-2`, and so on, skipping occupied IDs.

For an ID on another block, such as a paragraph, use raw HTML:
`<span id="camp"></span>`.

### HTML

Raw HTML passes through. Use final site or external URLs for its links and
images. Ordinary HTML blocks end at a blank line. Script, style, pre,
textarea, and comment blocks may contain blank lines and end at their closing
marker.

### Figures

With `markdown.figures` enabled, a top-level paragraph starting with an image
becomes a figure:

```markdown
![Ridge at dawn](/photos/one.jpg)
Two days on the north side.
```

The image links to its original. The remaining paragraph becomes a
`<figcaption>`, with leading whitespace removed and later images kept inline.
Empty captions are omitted. Alt text stays on the image.

Plain images at the start of a top-level paragraph qualify, including external images and images without dimensions.
Images in tables or quotes stay inline, as do paragraphs starting
with an ordinary link or other media. Put text before an image to keep it inline.

#### Galleries

A top-level list of images becomes a gallery, which contains nested
figures:

```markdown
- ![](/photos/one.jpg)
  Ridge at dawn
- ![](/photos/two.jpg)
  Camp below the pass
- Two days on the north side.
```

```html
<figure class="gallery">
<figure style="--aspect-ratio: 1.5000">
<a href="..."><img ...></a>
<figcaption>Ridge at dawn</figcaption>
</figure>
...
<figcaption>Two days on the north side.</figcaption>
</figure>
```

Each item must be a single paragraph starting with an image. That image is
the tile; the rest is its caption, with later images kept inline. The last
item may contain only text to caption the gallery. Captions keep formatting
and links.

Each image figure, including nested figures, carries `--aspect-ratio` when
dimensions are known, letting CSS size it before the image loads.

Other lists stay lists, including those with a text item before the end, a
sublist, or a second paragraph, and lists inside another block.

The built-in `$gallery.css` lays out each gallery in rows of equal height
without cropping, shows tile captions on hover, and styles the lightbox.
`$gallery.js` evens out the final row and opens a top-level figure's images in
a lightbox that can save the current image. A saved image is named for the
last segment of the page's URL path, decoded and without `index.html` or
`.html`, followed by its position among the page's figure images as three
digits: `/walks/ridge-walk/` saves `ridge-walk 007.jpg`. The site root
uses the host name, such as `example.com 007.jpg`. A
[secret page's](#secret-pages) token is left out.

In the lightbox, click an image or double-tap it to zoom in to full detail,
and again to zoom out. Pinch, or use `+`, `-`, and `0`, to change the zoom.
While zoomed, drag, scroll, or use the arrow keys to move around the image.

Include both in your page head:

```gotemplate
<link rel="stylesheet" href="{{assets "$gallery.css" "site.css"}}">
<script src="{{asset "$gallery.js"}}" defer></script>
```

Set `--gallery-column` to the content width in `rem`, as a bare number such
as `53`, if it is not 55. Or supply your own CSS for image grids or collages
and JavaScript for a lightbox.

## Templates

Templates use Go template syntax: `{{.Content}}` inserts the rendered note,
`{{with .Page}}...{{end}}` sets the current value to the page when present,
and `{{range ...}}...{{end}}` loops over a list. Pipelines pass each result
as the next function's last argument.

HTML templates escape values automatically. A note's `template`
[option](#front-matter) selects a file directly under `templates/`. Names include extensions;
missing or non-HTML note templates fail the build. Other subdirectories are
ignored except `_partials/`.

### Inheritance and partials

To share a layout, rename the getting-started `_default.html` to `base.html`.
Its `title`, `head`, and `body` blocks can be overridden. Replace
`templates/_default.html` with:

```gotemplate
{{/* extends base.html */}}
```

Create `templates/article.html` for dated articles:

```gotemplate
{{/* extends base.html */}}
{{define "body"}}
<article>
  <h1>{{.Page.Title}}</h1>
  {{with .Page}}{{if not .Date.IsZero}}<p>{{.Date.Format "January 2006"}}</p>{{end}}{{end}}
  {{.Content}}
</article>
{{end}}
```

Select it in a note's front matter:

```yaml
vaultsite:
  template: article.html
```

The `extends` comment must be the first token. Inheritance can span several
levels; the ancestor without a parent supplies the page shell. Only its
top-level content renders. Put child content inside `define` blocks;
anything outside them is discarded with a warning. Missing parents and
cycles are errors.

Put shared definitions in `templates/_partials/`. They load into every
presentation set. For example, `templates/_partials/nav.html`:

```gotemplate
{{define "nav"}}<nav><a href="/">Home</a></nav>{{end}}
```

Use `{{template "nav" .}}` in the layout. Partials cannot declare a parent.
Definitions override in this order: partials, the page shell, then each child.
The most specific nonempty definition wins. An empty or whitespace-only
`{{define "footer"}}{{end}}` keeps the inherited definition; use
`{{define "footer"}}{{""}}{{end}}` to suppress it.

Each selected file has its own template set. [`publish.Render`](#generating-pages)
can use non-HTML files as text templates, without inheritance or automatic
escaping. Use `html`, `js`, or `urlquery` where needed.

### Template data

| Value | Meaning |
| ----- | ------- |
| `.Site.BaseURL` | Configured public origin. |
| `.Site.Params` | The `params` map from `site.yaml`. |
| `.URL` | This output's URL. |
| `.Content` | Rendered note HTML; empty for generated outputs. |
| `.TOC` | Note headings with `Level`, `ID`, `Text`, and recursive `Children`; nil for generated outputs. |
| `.Page` | Note metadata; nil for generated outputs. |
| `.Data` | Value supplied to `publish.Render`; nil for note pages. |

Guard `.Page` in shared layouts, as the starter template does. Generated pages
can override its `title` block. Reuse that block with
`<h1>{{template "title" .}}</h1>`.

A page returned by a query has the same metadata as `.Page`:

| Field | Meaning |
| ----- | ------- |
| `.Path`, `.URL` | Content path and published URL. |
| `.Title`, `.Description` | Front matter values. |
| `.Tags` | Lowercase tags, including implied ancestors. |
| `.Unlisted`, `.Draft` | Publication flags. |
| `.Secret` | Whether the URL is [protected](#protected-paths), by the note's own secret or a directory's. |
| `.Date`, `.Updated` | Go times; zero when absent. |
| `.Meta` | All original front matter, including custom properties, except the note's secret. |

Queries return page metadata; `.Content` and `.TOC` belong to the current note.

Go formats dates using a reference date: `2006-01-02` prints an ISO date;
`January 2006` prints a month and year. Test `.Date.IsZero` before
formatting an optional date.

### Page queries

| Function | Result |
| -------- | ------ |
| `pages.All` | Published, listed notes sorted by content path, without [protected](#secret-pages) ones. |
| `pages.IncludeUnlisted` | Published notes, listed or not, in the same order, without protected ones. |
| `pages.VisibleFrom <URL>` | `pages.All` and the listed protected notes [visible from](#listings-and-links) the URL, in the same order. |
| `pages.Get <content-path-or-URL>` | One published note, including an unlisted or protected one, or nil. An argument starting with `/` is a published URL; otherwise use a content path. |
| `pages.Glob <pattern> <pages>` | Pages whose content paths match the pattern; `**` crosses directories. |
| `pages.Below <page> <pages>` | Pages in an index note's directory and its subdirectories, without the index itself. Any page but an `index.md` is an error. |
| `pages.WithTag <tag> <pages>` | Pages carrying the tag or a descendant tag, ignoring case. |
| `pages.TagGroups <pages>` | Groups with `Tag` and `Pages`, sorted by tag. Ancestor tags include their descendants' pages. |
| `pages.TagTree <pages>` | Top-level groups with recursive `Children`. |
| `pages.TagName <tag>` | Display spelling from the first occurrence in published content-path order, including unlisted notes but not protected ones. Unknown tags return lowercase. |

Tag groups keep supplied pages in input order. Display names come from all
published notes that aren't protected, using tag order within each note. Each ancestor gets its
own first-written spelling.

For a listing of a directory with introductory prose, save an index note
such as `content/articles/index.md`:

```markdown
---
title: Articles
vaultsite:
  unlisted: true
  template: list.html
---
These are my articles.
```

Create `templates/list.html`:

```gotemplate
{{/* extends base.html */}}
{{define "body"}}
<h1>{{.Page.Title}}</h1>
{{.Content}}
<ul>
{{range pages.VisibleFrom .URL | pages.Below .Page | collections.Sort "-$date" "$path"}}
  <li><a href="{{.URL}}">{{.Title}}</a></li>
{{end}}
</ul>
{{end}}
```

The same template serves the index note of any directory, protected or not.
It needs both functions: from inside a protected directory, the public pages
are visible too.

### Filtering and sorting

Collection functions work on page lists and string-keyed maps, such as a
front matter list of links. Input comes last for pipelines. Results support
`len`, `index`, and `range`. Queries preserve the input and its slice type,
so filtered pages still work with page functions.

| Function | Result |
| -------- | ------ |
| `collections.Where <field> <op> <value> <list>` | Matching items in input order. |
| `collections.Sort <fields...> <list>` | Stable sort by fields in priority order. Prefix a field with `-` for descending order (e.g., `"-$date"`, `"-order"`). Nil sorts last in either direction. |
| `collections.First <n> <list>` | Up to the first n items. Negative counts are errors. |
| `collections.Slice <values...>` | A list, useful with `in` and `not in`. |
| `collections.Map <key> <value> ...` | A map of unique string keys, each paired with a value. |

A plain field name reads raw front matter or a map key. Missing values are
nil. Built-in page properties start with `$`:

| Field name | Query value |
| ---------- | ----------- |
| `"$path"`, `"$url"` | Content path and URL. |
| `"$title"`, `"$description"` | Title and description. |
| `"$date"`, `"$updated"` | Parsed time, or nil if absent. |
| `"$tags"` | Lowercase tags, including ancestors. |
| `"$unlisted"` | Bool. |

For example, `"$date"` reads a quoted date as a time, while `"date"` reads it
as a string. Built-in fields are absent on maps; unknown `$`-prefixed names
are errors.

The item's field value is the left operand:

| Operator | Meaning |
| -------- | ------- |
| `==`, `!=` | Equal or unequal. |
| `<`, `<=`, `>`, `>=` | Ordered comparison. |
| `in`, `not in` | The field equals any element of the argument list, or none, respectively. |
| `contains` | The field contains the argument as a list element or substring. |
| `exists` | A bool argument: true selects non-nil values; false selects nil values. |

Strings compare bytewise, numbers numerically, and times as instants. Bools
support equality; sort orders false before true. A string argument compared
with a time must be a valid `YYYY-MM-DD` or RFC 3339 date. Tag arguments to
`contains` must be lowercase; `pages.WithTag` handles case for you.

Nil values and different scalar kinds are unequal and unordered: `==` and
ordering are false; `!=` is true. Membership tests use these equality rules
for each element. Lists and maps have no scalar comparison. Invalid operators
or argument types are errors. Each sort field must contain one kind of non-nil
value: strings, numbers, times, or bools. Mixed kinds and list/map sort values
are errors.

Examples:

```gotemplate
{{pages.All | collections.Where "$date" ">=" "2026-01-01"}}
{{pages.All | collections.Where "$tags" "contains" "photos/alaska"}}
{{pages.All | collections.Where "status" "in" (collections.Slice "final" "review")}}
{{pages.All | collections.Where "series" "exists" true}}
{{.Page.Meta.links | collections.Sort "name"}}
```

Undated pages sort last. To omit them, add
`collections.Where "$date" "exists" true` before sorting.

### Generating pages

Use `templates/_build.tmpl` to publish additional pages, feeds, and redirects.
It runs once with `.Site` populated and page queries available; its text is
discarded.

| Function | Effect |
| -------- | ------ |
| `publish.Render <URL> <template-file> <data>` | Render an output with `.Site`, `.URL`, and `.Data`. `.Page` is nil, `.Content` is empty, and `.TOC` is nil. |
| `publish.RSS <URL> <title> [description] <pages>` | Publish an RSS 2.0 feed. Description defaults to title. |
| `publish.Redirect <old-URL> <target> [title]` | Publish an HTML redirect. Title defaults to target. |

For tag pages, an article feed, and a redirect, use this `_build.tmpl`:

```gotemplate
{{$pages := pages.All}}
{{range pages.TagGroups $pages}}
  {{publish.Render (url.Join "/tags" .Tag "/") "tag.html" (collections.Map "tag" .Tag)}}
{{end}}
{{$articles := $pages | pages.Glob "articles/**"}}
{{publish.RSS "/feed.xml" "Articles" ($articles | collections.Where "$date" "exists" true | collections.Sort "-$date" "$path" | collections.First 20)}}
{{publish.Redirect "/walk/" "/articles/first-walk/"}}
```

This assumes the [sample article](#front-matter) is saved as
`articles/first-walk.md`. Create `templates/tag.html`:

```gotemplate
{{/* extends base.html */}}
{{define "title"}}Tag: {{pages.TagName .Data.tag}}{{end}}
{{define "body"}}
<h1>{{template "title" .}}</h1>
<ul>{{range pages.All | pages.WithTag .Data.tag}}<li><a href="{{.URL}}">{{.Title}}</a></li>{{end}}</ul>
{{end}}
```

Publication URLs follow [URL rules](#urls) and cannot collide with other
outputs. An output cannot contain the URL of a [secret page](#secret-pages)
unless its own URL is under that page's token. Calls finish immediately and return empty text. Presentation
templates may query pages and register assets, but cannot call `publish`.
The build template has no inheritance or presentation partials.

A failed publication reports an error and skips the output; later calls
continue. Other function errors stop the build template. The limit is 10,000
publication calls, including failures. Exceeding it stops execution and
reports the last ten URLs.

`publish.Render` determines content type and escaping from the template
extension, independently of the output URL:

| Template extension | Content type |
| ------------------ | ------------ |
| `.html` | `text/html; charset=utf-8` |
| `.xml` | `application/xml` |
| `.json` | `application/json` |
| `.txt` | `text/plain; charset=utf-8` |
| Other | Extension lookup, or `application/octet-stream` if unknown. |

Non-HTML output drops leading whitespace, so an XML declaration can start
at byte zero.

### Feeds and redirects

RSS preserves page order; filter, sort, and limit pages before publishing.
Include unlisted pages explicitly if wanted. Items contain titles, absolute
links and GUIDs, optional metadata descriptions, and nonzero publication
dates. Empty feeds are valid.

Feeds include an Atom self link and use the site origin plus `/` as the channel
link. Dates use UTC RFC 1123Z with English names. `lastBuildDate` is the latest
nonzero publication or updated date, or omitted.

Redirect targets are final site URLs starting with one `/`, or absolute
HTTP(S) URLs with a host. Queries and fragments are allowed. Use final HTML
IDs for fragments: they are neither converted nor checked. Content paths and
bare fragments are invalid targets.

Invalid target syntax warns and creates nothing. Valid syntax with a missing
site target warns but keeps the redirect. Redirects do not publish
their targets; external targets are not fetched. An invalid old URL is an error.

Redirect pages contain a meta refresh, absolute canonical URL, noindex tag,
and destination link. Site targets stay on the preview origin; only the
canonical URL gains `base_url`.

### Template utilities

| Function | Result |
| -------- | ------ |
| `asset <name>`, `assets <names...>` | Publish [site assets](#assets-and-static-files) and return a URL. |
| `time.Now` | The time the build started, as a Go time; the same for every output. |
| `url.Abs <URL>` | Prefix a single-slash site URL with `.Site.BaseURL`; leave other forms unchanged. |
| `url.Join <parts...>` | Join decoded parts, split on `/`, omit empty segments, and percent-encode. Preserve leading/trailing slashes from the first/last part. |
| `log.Error <format> <args...>` | Stop template execution and fail the build with that message. |

Format `time.Now` like a note's date: `{{time.Now.Year}}` or
`{{time.Now.Format "January 2006"}}`. Print only what the page needs: a time
of day in a shared layout changes every page on every build, forcing each
deployment to upload the whole site.

For example, `url.Join "/tags" "photos/alaska" "/"` returns
`/tags/photos/alaska/`. Normal Go template built-ins such as `printf`, `index`,
`eq`, `html`, and `urlquery` are also available.

## Assets and static files

Use `assets/` for files whose URLs should change with their content. They
publish under `/_assets/`. Reference them from a template:

```gotemplate
<link rel="stylesheet" href="{{assets "$gallery.css" "site.css"}}">
<script src="{{asset "site.js"}}"></script>
```

This example requires `assets/site.css` and `assets/site.js`. Both helpers
accept one or more names. Multiple files must share a CSS or JavaScript
extension; they are processed and joined in argument order. Put your CSS
after a built-in to override its rules.
Repeated calls with the same arguments reuse the result.

CSS and JavaScript are minified, preserving legal comments such as `/*! ... */`.
CSS `@import` and `url()` remain unchanged; modern syntax is not rewritten
for older browsers. JavaScript keeps identifiers and module format. Other
files pass through unchanged. CSS and JavaScript errors name the source file
and line. Filenames beginning with `$` are reserved for built-ins.
`vaultsite builtin` lists them, and `vaultsite builtin gallery.css` prints one,
for example to copy into `assets/` and customize. The `$` is optional there.

Publish asset dependencies explicitly, for example under `static/`, and use
final URLs such as `url("/fonts/site.woff2")` or `url(#mask)`. Relative paths
resolve against the hashed asset URL. Check these URLs separately; vaultsite
does not validate them. CSS imports stay where written; keep them before
ordinary rules or load stylesheets separately.

Use `static/` for predictable URLs:

| Site file | Published URL |
| --------- | ------------- |
| `static/favicon.ico` | `/favicon.ico` |
| `static/fonts/site.woff2` | `/fonts/site.woff2` |
| `static/docs/index.html` | `/docs/` |
| `static/.well-known/example` | `/.well-known/example` |

All static files, including those under dot-prefixed paths, are published
unchanged. Only `static/` accepts any name. URL collisions with notes or
generated outputs fail the build.
Files and assets use the built-in MIME table, then the system table, then a
content sniff when the extension is unknown. System MIME fallback can vary
between machines. Preview and deployment use the same content types.

## Deploying to Cloudflare

A Cloudflare Worker serves the site's pages and files. A public R2 bucket
serves the images in notes, which several sites can share. Set up the account,
the bucket, the Worker, and an API token once in the Cloudflare dashboard;
`vaultsite cf-deploy` then publishes the site with a token that can change
only that Worker and bucket.

### Cloudflare account

1. Add your domain to the Cloudflare account, so that Cloudflare runs its DNS.
2. Turn on **R2 object storage**, which needs a payment method.
3. Open **Workers & Pages** once. A new account chooses its `workers.dev`
   subdomain there, which test addresses use.

### Image bucket

1. Under **R2 object storage**, create a bucket. Keep the location
   **Automatic**, with no jurisdiction; vaultsite does not support
   jurisdictions.
2. In the bucket's **Settings**, under **Custom Domains**, connect a domain
   such as `media.example.com`. Choose a name without a DNS record; Cloudflare
   creates one. Wait until the domain is **Active**. The bucket's `r2.dev`
   address also works, but it is limited to testing.
3. Under the domain's **Rules**, create a response header transform rule. Match
   **Hostname** equals the bucket's domain, and **Set static** the header
   `Access-Control-Allow-Origin` to `*`. The image downloads of `$gallery.js`
   need it. The bucket's own CORS policy is not enough: a browser may reuse an
   image that it stored without the header.

Sites can share the bucket and its domain. Each site keeps its images under
its own [prefix](#settings), and a deployment changes only those.

### Worker

Under **Workers & Pages**, select **Create application**, start from the Hello
World template, and deploy it. Name it after the site's host, with `-` for
`.`, such as `www-example-com`, or set `cloudflare.worker` to the name you
choose. Don't connect a Git repository: Cloudflare would build it and replace
the site. The first `vaultsite cf-deploy` replaces the Worker's code with the
site.

### API token

Under **Manage Account** → **Settings** → **Account API tokens**, create a
token with two policies:

| Scope | Resource | Permission |
| ----- | -------- | ---------- |
| Specified Workers | The site's Worker | Individual Workers: Editor |
| R2 Buckets | The image bucket | Workers R2 Storage Bucket Item: Edit |

The token can change nothing else: not other Workers, buckets, or DNS. A
policy can name several Workers, so one token can serve all of your sites; add
each new site's Worker to it. A token from the **Manage API tokens** page of R2
does not work, because it cannot change Workers. Cloudflare shows the token
once; store it at once, as below.

### Storing the token

vaultsite reads the token from `CLOUDFLARE_API_TOKEN` in the environment.
Don't put it in `site.yaml`, Git, or a shell startup file, which every
program you run can read. Keep it in a password manager, and give it to
vaultsite only when it runs.

On macOS, store it in the Keychain. This prompts for the token; paste it
there:

```sh
security add-generic-password -a "$USER" -s vaultsite-cloudflare -U -w
```

Pasting into a terminal can add invisible characters. Check without showing
the token; this prints `clean` or `odd characters`:

```sh
security find-generic-password -a "$USER" -s vaultsite-cloudflare -w |
  LC_ALL=C grep -q '[^A-Za-z0-9_-]' && echo "odd characters" || echo clean
```

Then add a function to `~/.zshrc` that gives the token to vaultsite alone:

```sh
vaultsite() {
  CLOUDFLARE_API_TOKEN="$(security find-generic-password -a "$USER" -s vaultsite-cloudflare -w)" command vaultsite "$@"
}
```

If a remote session reports that user interaction is not allowed, run
`security unlock-keychain` first. With another password manager, replace the
`security find-generic-password` command with its own, such as `op read` for
1Password. To rotate the token, create a new one, store it with the same
command, and delete the old one in the dashboard.

### Site settings

Find the account ID with **Copy account ID** in the dashboard's search, and
add the settings:

```yaml
cloudflare:
  account_id: 0123456789abcdef0123456789abcdef
  media:
    bucket: my-media
    url: https://media.example.com
```

The account ID is not secret. Other [settings](#settings) have defaults.

### Publish to Cloudflare

Inspect the planned changes, and then publish:

```sh
vaultsite cf-deploy -n my-site
vaultsite cf-deploy my-site
```

| Flag | Effect |
| ---- | ------ |
| `-n` | Report changes without applying them. |
| `-f` | Upload every image again. |

A deployment uploads missing images and then replaces everything that the
Worker serves in one step. A failure before that step leaves the published
site as it was. The log uses the prefixes of [S3 deployments](#preview-and-publish-changes);
it lists images under `/_media/`.

Cloudflare differs from the preview server in these ways:

- A URL that ends in `.html` redirects to the URL without it.
- A file can be at most 25 MiB, and a site can have 20,000 files on the free
  plan. Images in notes do not count.
- Byte ranges are not supported, so Safari may not play video or audio files.

### Site domain

The deployment prints the Worker's `workers.dev` address until the site has its
own domain; check the site there. Then connect the domain:

1. Under **Workers & Pages**, select the Worker, then **Settings** →
   **Domains & Routes** → **Add** → **Custom Domain**.
2. Enter the host of `base_url`. Cloudflare creates its DNS record and
   certificate. It does not replace a record, so to move a site from another
   host, delete the host's record first; the site is offline until the new
   record works, usually a few minutes.

### Checking the setup

Probe the published site as a visitor would, without credentials:

```sh
vaultsite cf-health my-site
```

It prints a line for each check, `ok`, `FAIL` with the reason, or `skip`, and
exits with status 1 if any check fails:

- Cloudflare serves the home page, a missing page has status 404, and files
  under `/_assets/` are cached for good.
- An image that the site shows loads from the media domain with
  `Access-Control-Allow-Origin: *`, with and without an `Origin` header. The
  check follows the site's links from the home page to find one.
- Nobody can list the bucket, either through the media domain or through R2's
  S3 endpoint. A listing would reveal every image, including those of
  [secret pages](#secret-pages).

The checks see Cloudflare's cache: a fix to a response header shows only after
the cache for the media domain is purged.

### Retired images

Images that the site no longer uses stay in the bucket for at least 30 days,
so that restoring an earlier version of the Worker in the dashboard also
restores its images. A later deployment deletes them. A deleted image can
remain in Cloudflare's cache; purge its URL in the dashboard to remove it at
once.

## Deploying to S3

### Hosting setup

Before deploying, configure the bucket, its access policy, DNS, and TLS for
public hosting. Bucket owner enforced ownership is supported.

Use either a public S3 website endpoint or CloudFront with access to the
bucket. For CloudFront origin access control, allow the distribution to read
objects with `s3:GetObject`. Directory URLs such as `/articles/` must serve
`articles/index.html`: S3 website hosting handles this, while a CloudFront
S3 origin needs an appropriate rewrite, such as a CloudFront function.
After deploying, check access and routing at the public URL. Don't allow
public listing of the bucket (`s3:ListBucket`), which would show the URLs of
[secret pages](#secret-pages).

Provide credentials through the standard AWS SDK credential chain, such as
a profile or environment credentials. The deploying identity needs permission
to list, upload, and delete destination objects, plus any bucket-region lookup
and CloudFront discovery or invalidation operations in use. Set region and
distribution explicitly to avoid discovery calls.

By default, the bucket is the host of `base_url`; region and distribution
are discovered. Override them under [`s3` settings](#settings). Use
`-i=false` to skip CloudFront discovery and invalidation.

### Preview and publish changes

Inspect the planned changes first:

```sh
vaultsite s3-deploy -n my-site
```

A dry run builds and validates the site, lists the AWS bucket, and reports
planned actions. It does not generate image variants or change remote
objects, invalidations, or deletion deadlines. The build may update the
local image metadata cache.

Publish with:

```sh
vaultsite s3-deploy my-site
```

**Deployment deletes everything else in the bucket.** Objects absent from the
build are removed, whatever put them there. Use a bucket for one site alone,
and publish extra files from `static/`.

| Flag | Default | Effect |
| ---- | ------- | ------ |
| `-n` | `false` | Report changes without applying them. |
| `-f` | `false` | Upload every resource again, generating every image variant. |
| `-i` | `true` | Submit one CloudFront invalidation for `/*` when the deployment changes pages or other files at ordinary URLs. |

The build must succeed before deployment. Failures leave completed changes
in place; fix the problem and rerun the command.

The log uses these prefixes:

| Prefix | Meaning |
| ------ | ------- |
| `N <url>` | New upload. |
| `U <url>` | Changed upload. |
| `F <url>` | Forced upload. |
| `D /<key>` | Deleted object. |
| `R /<key> until <deadline>` | Asset or image retained until its deletion deadline. |
| `RESIZE <file> -> <width>` | Image variant generated for upload. |
| `I /* (request <id>)` | Submitted invalidation. |

The public `base_url` is printed on success. Invalidation is asynchronous;
submission failures fail the command.

A deployment affecting only content-addressed files submits no invalidation:
new files have new URLs and retired ones are no longer referenced. If a
deployment fails, the next `s3-deploy` submits an invalidation even with
nothing left to upload. To invalidate at any other time:

```sh
vaultsite s3-invalidate my-site
```

This reads `site.yaml`, finds the distribution as `s3-deploy` does, and submits
one invalidation for `/*`. It fails if no distribution serves the site.

### Caching and deletion

Pages, feeds, redirects, and files at ordinary URLs use
`Cache-Control: public, max-age=3600`. Content-addressed assets and images use
`public, max-age=31536000, immutable`. Configure the CDN to honor the mutable
cache lifetime.

Retired assets and images remain for at least two hours after mutable updates finish
to protect cached and open pages. A later deployment deletes them after
their deadline. Keep the local deletion file between deployments. Deployments
sharing a bucket must run serially and share that file.

Existing assets and images are skipped by key. Generated outputs are compared by content
MD5 and the bucket's ETag. Ordinary files are compared by size and modification
time. An equal-size replacement with an equal or older timestamp can therefore
be missed. Use `-f` after such restorations, bucket damage, or changes to
content-type or cache policy. It preserves validation and deletion grace
periods but can be slow for image-heavy sites.

## Local state

vaultsite creates `state/` in the site root as needed. Ignore it in Git:

```gitignore
/state/
```

`state/cache.json` stores image hashes, dimensions, and profile metadata.
Unchanged size and mtime allow reuse without rereading images. Deleting the
cache safely forces rehashing, useful when content changed without changing
either value. Invalid or outdated entries are cache misses. Deployment stops
if an image to upload no longer matches its hash.

`state/delete-<bucket>.json` stores deletion deadlines for assets and images. Keep it
local and retain it between deployments; do not upload it. Missing or
malformed files restart grace periods, delaying cleanup. Malformed data warns;
other read errors and all write failures stop deployment.

`state/delete-r2-<bucket>-<id>.json` is the same file for a Cloudflare
deployment. The ID identifies the account, bucket, and prefix, so changing any
of them starts a new file.

`state/invalidate-<bucket>` marks a pending invalidation. It exists from just
before pages change until invalidation is submitted. Deleting it prevents
automatic retry after an interrupted deployment.

Image variants are not stored. Deployment generates only the variants
missing from the bucket, or all variants when forced.

## Troubleshooting

Diagnostics use `path:line: message`, with `warning: ` before warnings.
Unknown location fields are omitted; duplicate messages are suppressed.
Fix errors before deploying. Warnings allow normal builds, but fail
`check -strict`.

| Symptom | Action |
| ------- | ------ |
| No site found | Run the command in the site, or give a directory in it; the site root is the nearest directory upward with `site.yaml` in it. |
| Unresolved link | Check case and extension, and that a path starting with `/` is relative to `content/` and any other to the linking note. Confirm the target is published. |
| A file is not in a mount | Check the photo's path, and that the mount's target is present. See [Mounts](#mounts). |
| A link would publish a secret URL | Link only from a [visible](#listings-and-links) page, or move the linking note into the protected directory. |
| Missing fragment | Use the target's rendered [HTML ID](#headings-and-ids), not its heading text. |
| Duplicate output | Check note paths, static files, and `publish` calls for equivalent URLs, including directory/index aliases. |
| Missing template | Include the exact filename and extension. Note templates must be HTML files directly under `templates/`. |
| Content discarded outside `define` | Put child-template content inside a named block. |
| `.Page` is nil | Guard note fields in templates used by generated outputs; use `.Data` for their supplied data. |
| CSS image or font does not load | Put it under `static/` and use a final URL inside CSS, or publish it explicitly and use its final URL. |
| Image color or orientation differs | Review [image limitations](#images); use sRGB and avoid unsupported transforms. |
| Preview still shows an older page | Read the reload errors. A failed rebuild keeps the previous version. |
| Downloads of images fail on Cloudflare | Run `vaultsite cf-health`. Every response from the media domain needs `Access-Control-Allow-Origin: *`. See [Image bucket](#image-bucket). |
| `CLOUDFLARE_API_TOKEN` has a space, quote, or invisible character | Store the token again. See [Storing the token](#storing-the-token). |
| Cloudflare reports `Authentication error` or a missing permission | Check the token's policies. See [API token](#api-token). |
| Found no Worker | Create the Worker, and add it to the token's policy. See [Worker](#worker). |
| Listing the bucket fails with `AccessDenied` | Check that the token's R2 policy names the bucket in `cloudflare.media.bucket`, and that the bucket has no jurisdiction. |
| Uploads succeed but URLs fail | Check bucket access, CloudFront origin setup, DNS, and directory-index handling. |
| A restored file is not uploaded | Use `s3-deploy -f` to bypass size/mtime comparisons. |

A failed preview image request returns HTTP 500; the same source, decode, or
encode error fails deployment. A previous successful check does not prevent
these deferred failures.

Publication errors name `_build.tmpl`, the function, and output URL, usually
without a call-site line because execution continues. Errors in rendered
templates include their file and line. Other function failures stop the
template at the reported line.
