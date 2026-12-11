# Proposal: a plain site tree, edited in Neovim

Status: draft, 2026-11-27. Replaces the earlier photos proposal, with its
thumbnail rule and `vaultsite picker` web server.

## Summary

Drop Obsidian. A site becomes a visible directory tree whose `content/`
folder holds the notes, and a note's path is its URL:

```text
example.com/
  site.yaml
  templates/
  assets/
  static/
  state/                      local state, ignored by Git
  content/
    index.md                  /
    articles/
      index.md                /articles/
      azt.md                  /articles/azt/
    photos -> /Volumes/G/web-photos
```

- **Notes carry their titles** in front matter, since file names are now
  URL segments.
- **Photos come from an archivephotos archive** that is symlinked into
  `content/`. A figure is a plain image link to the full-size JPEG.
- **A Neovim plugin** shows images and picks photos from the archive.
- **Content paths are relative to `content/`**, in page queries and
  settings. Links follow the usual Markdown rule: a path that starts with
  `/` is relative to `content/`, and any other path to the linking note's
  directory.
- **vaultsite drops** Obsidian support, including callouts, as well as
  permalinks, photo links, `lr-publish`, and Unicode name normalization.

## Motivation

Much of vaultsite exists to fit Obsidian:

- The hidden site directory and its `.nosync` twin, the search for
  `.obsidian/`, and reading `.obsidian/app.json` for line breaks and
  link-format warnings.
- Obsidian syntax: `%%comments%%`, `==highlights==`, `^block` IDs,
  `> [!note]` callouts, heading text as link fragments, `.base` files, and
  `cssclasses: image-grid`.
- Photo links, `vaultsite-fullsize:`, and thumbnails, so that Obsidian
  scrolls quickly and clicking a photo doesn't create a stray note.
- `lr-publish` and the Vault Photos plugin, which edit notes from
  Lightroom: about 1,800 lines of Go in `lrpublish`, 2,600 with tests,
  plus a protocol shared with `../vaultphotos`.
- Permalinks: every note on gary.burd.info sets one, because Obsidian's
  folders and title-like file names don't make good URLs.

Neither site uses the Obsidian syntax:

| Feature | gary.burd.info (19 notes) | don.burd.info (5 notes) |
| ------- | ------------------------- | ----------------------- |
| `vaultsite-permalink` | 19 | 0 (2 use the old `permalink`) |
| `title` | 0 | 1 |
| `cssclasses` | 16 | 0 |
| Photo links | 16 | 0 |
| Comments, highlights, block IDs, heading links, callouts, wikilinks | 0 | 0 |
| `.base` files | 3 | 0 |

In Neovim, a [prototype plugin](#neovim-plugin) already shows images and
picks photos. With Neovim as the editor, the Obsidian support is cost
without benefit.

## Design

### Site layout

The site root is the directory holding `site.yaml`. Commands search for it
from `dir` upward, as they now search for `.obsidian/`. The site files keep
their current names, now at the root: `site.yaml`, `templates/`, `assets/`,
`static/`, and `state/`. The `fullsize/` folder goes away.

`content/` holds the notes and the files they link to. Nothing outside it
is content, so `.vaultsite/` versus `.vaultsite.nosync/`, and the rule that
dot-prefixed vault paths are skipped, both go away. The `.nosync` suffix
was for iCloud, which synced the vault to Obsidian on the phone.

Three directories publish files, as in Hugo, which uses the same names:

| Directory | URL | Published | Processing |
| --------- | --- | --------- | ---------- |
| `content/` | From the content path, as in [URLs come from paths](#urls-come-from-paths) | Notes, unless drafts or excluded; other files only when a published note links to them | Notes are rendered; images get responsive variants |
| `static/` | Path under `static/`: `static/favicon.ico` is `/favicon.ico` | Always | None; copied unchanged |
| `assets/` | Hashed from the file's bytes | When a template names it in `asset` or `assets` | CSS and JavaScript are minified and joined |

Use `content/` for what notes link to, `static/` for files that need a
fixed URL and are never linked, such as `robots.txt` and `.well-known/`,
and `assets/` for files that templates load. Only `static/` accepts any
name, including dot-prefixed ones. A URL produced by two directories is an
error.

A **content path** is relative to `content/`, such as `articles/azt.md`,
everywhere one appears: `.Page.Path`, `pages.Get`, `pages.Glob`, and the
`exclude` setting. Links resolve to content paths, as below.

Diagnostics locate files rather than name content, so their paths are
relative to the site root, which also covers templates and `site.yaml`:
`content/articles/azt.md:12: warning: …`. Run from the root, `vaultsite
check` output loads into Neovim's quickfix list with `:make`.

### URLs come from paths

| Content path | URL |
| ------------ | --- |
| `index.md` | `/` |
| `articles/index.md` | `/articles/` |
| `articles/azt.md` | `/articles/azt/`, written as `articles/azt/index.html` |
| `files/route.pdf` | `/files/route.pdf`, when linked |

- **No permalinks.** To change a URL, move the file. Keep the old URL with
  `publish.Redirect` in `_build.tmpl`. `vaultsite-permalink` becomes an
  error, so that a missed note doesn't silently change URL.
- **URL-safe names.** Every file and directory name under `content/` uses
  ASCII letters of either case, digits, `-`, `_`, and `.`. Other names are
  errors. Links then need no percent-encoding, and NFC normalization, its
  collision checks, and the `golang.org/x/text` dependency go away.
- **Case is kept.** `Animals.md` publishes at `/Animals/`. Paths and URLs
  are case-sensitive, as today, so a link must match a name's case exactly.
- **Collisions.** `azt.md` and `azt/index.md` both produce `/articles/azt/`,
  which is an error, as duplicate outputs are today.
- **Other URL shapes**, such as `/error.html`, come from `publish.Render` in
  `_build.tmpl`, or from `static/`.

Links are file paths with extensions. As in GitHub, VS Code, Neovim's
`gf`, and Markdown language servers such as marksman, a path that starts
with `/` is relative to the root, here `content/`, and any other path is
relative to the linking note's directory: from `articles/azt.md`, both
`[Part 2](azt02.md)` and `[Part 2](/articles/azt02.md)` work. A rooted link
keeps working when the note containing it moves, so the photo picker
inserts rooted links, the same text in any note. A rooted path that names
no note and no file in `content/` or a mount is a site URL, such as a
generated tag page; a path ending in `.md` always names a note. Fragments
name the target's HTML ID as rendered (`#the-route`), not its heading
text.

A link with empty text takes the target note's title, so the text follows
the title when it changes. `[](/articles/azt.md)` renders as
`<a href="/articles/azt/">Arizona Trail</a>`. A fragment doesn't change
the text. Empty text on a link to a file that isn't a note is an error,
since the file has no title. Links with text are unchanged. Hugo has no
built-in form of this, but a link render hook that fills empty text with
`.LinkTitle` is a common pattern there.

### Front matter

| Property | Change |
| -------- | ------ |
| `title` | Required for published notes. File names no longer make titles, so a missing title is an error and `pages.Title` has no default. |
| `vaultsite-draft`, `vaultsite-unlisted`, `vaultsite-template`, `vaultsite-download-all` | Unchanged. |
| `description`, `tags`, `date`, `updated` | Unchanged. |
| `vaultsite-permalink`, `cssclasses` | Removed; errors. A gallery is a list of images, in any note. |

Publishing options keep the `vaultsite-` prefix, so that they can't clash
with your own properties, which pass through to `.Page.Meta`. As today,
unknown `vaultsite-` properties warn, and the unprefixed names, such as
`draft`, are errors.

### Markdown

Kept: CommonMark with tables, strikethrough, task lists, footnotes, and
autolinks; math; raw HTML; figures; galleries; and other embeds.

Removed:

- Obsidian comments, highlights, and block IDs. Use HTML comments, `<mark>`,
  and headings or raw HTML IDs instead.
- Callouts and the built-in `$callouts.css`. A `> [!note]` quote renders as
  an ordinary blockquote. Use raw HTML for an aside.
- The **Strict line breaks** setting. A single newline is a soft break, as
  in CommonMark. End a line with `\` for a hard break.
- Heading-text fragments, and the slug fallback for punctuation Obsidian
  omits.
- `.base` handling.

### Photos

Photos come from an [archivephotos](../archivephotos/README.md) archive,
unchanged:

- **The archive** is an Archive Photos service set to JPEG and sRGB, the
  format vaultsite makes variants of, at about 4,096 pixels on the long
  side. Its directory can be anywhere, such as another drive. It holds
  `{xx}/{id}.jpg`, `{xx}/{id}.thumb.jpg`, `manifest.json`, `README.txt`,
  `index.html`, and `galleries/`.
- **A mount** is a symlink to a directory at the top of `content/`, such as
  `content/photos -> /Volumes/G/web-photos`. vaultsite doesn't walk a mount,
  but links into it resolve, and a linked file publishes like any other
  content file. Thumbnails, the manifest, and the galleries publish only if
  linked. Other directory symlinks warn and are skipped, as today.
- **A figure** is a plain image link to the full-size photo, plus its
  caption:

  ```markdown
  ![](/photos/3c/3cf3e45a531d4e4e961e1ddb2f039cd2.jpg)
  Fog over the ridge.
  ```

  The photo gets responsive variants, and the figure links to the
  original, as for any JPEG.
- **A missing photo is an error**, whether the file is gone or the mount
  dangles, so that a machine without the archive can't deploy a site
  without its photos.
- **Git:** commit the symlink if the archive has the same path on every
  machine. Otherwise ignore it and create it on each machine.

Lightroom no longer writes notes. You choose photos with the Neovim picker.

### Neovim plugin

The prototype lives in the dotfiles as `imgview.nvim`. Move it into this
repository as `nvim/`, so that the plugin and the site format change
together. Load it with `vim.opt.rtp:append("…/vaultsite/nvim")`.

It needs Neovim 0.13 (`vim.ui.img` draws images), macOS (`sips` converts
images), and a terminal with the kitty graphics protocol, such as Ghostty,
outside tmux.

| Feature | Behavior |
| ------- | -------- |
| Preview link | `,i` opens the target of the link or image under the cursor in the preview window with `:pedit`. With `'previewpopup'` set, the window floats and takes the image's shape. A `.thumb.jpg` beside the image is shown instead, because it's faster. Converted PNGs are cached in `stdpath("cache")`. |
| Pick photos | `:PhotoPick [source]` lists a collection, a source folder, or all photos from the archive's manifest, with fuzzy completion as you type. A preview follows the cursor. `<Tab>` marks, `<CR>` inserts photos in mark order, as a figure or a gallery, Visual `<CR>` inserts a range, and `u` hides photos that a note already uses. |
| Show link titles | A link with empty text shows the target note's title as virtual text between its brackets. |
| Check | `makeprg=vaultsite check`, so `:make` fills quickfix. |

Changes from the prototype: find the site root by `site.yaml`, resolve
links by vaultsite's rule, find archives as mounts at the top of
`content/`, and show the titles of links with empty text. `gf` needs no
plugin: the user's Neovim configuration sets `path=.`, `suffixesadd=.md`,
and an `includeexpr` that drops fragments and turns a leading `/` into the
content directory, as the user guide shows.

A language server is a natural next step: go to definition, backlinks,
link completion, and updating links when you rename a file in oil.nvim. It
can start in Lua, inside Neovim, and move to `vaultsite lsp` if it starts
duplicating vaultsite's rules. It isn't part of this proposal.

### Removed

- **Commands and config:** `lr-publish` and the `lr_publish` key; the
  `lrpublish` package (about 1,800 lines, plus its golden tests); and the
  `../vaultphotos` repository with `PROTOCOL.md`.
- **Photo links:** the `vaultsite-fullsize:` scheme, `fullsize/`,
  `site.FullsizeDir`, and the photo-link transform (`site/photos.go`,
  `build/photos.go`, `markdown/photos.go`).
- **Obsidian:** vault detection, `app.json` reading and link-setting
  warnings, two site-directory names, `cssclasses`, comments, highlights,
  block IDs, callouts and `$callouts.css`, heading-text fragments, the
  hard-break option, and `.base` handling.
- **Names and URLs:** permalinks and NFC normalization.
- **USER-GUIDE:** Obsidian setup in "Getting started", "Full-size images",
  "Photo links", "Callouts", "Lightroom publishing", and the link-setting
  troubleshooting row. "Site files", "URLs", and "Links and embeds" are
  rewritten. A short "Editing in Neovim" section points to the plugin.

## Trade-offs

Gained:

- The URL is visible in the file tree, with no permalinks or encoding, and
  links follow the usual Markdown rule.
- No hidden directory and no twin site-directory names.
- Photos from one archive, with no protocol, no notes written by
  Lightroom, and no thumbnails in the site.
- Images and photo picking inside the editor.
- Less code: `lrpublish` and the Obsidian paths are roughly a fifth of
  the non-test Go, about 10,400 lines.

Lost:

- **Obsidian:** editing and viewing on the phone, its graph and search, and
  its link updates on rename (`alwaysUpdateLinks` is on in both vaults).
  Until a language server exists, `vaultsite check` finds broken links
  after a rename. On an iPad, the Rex app from Superlogical can edit in
  Neovim on the Mac. It connects over SSH or Tailscale to a Rex server
  there, where the photo archive is mounted. Whether it shows images is
  untested.
- **Free-form names:** no spaces or non-ASCII letters in file names, and
  titles typed in front matter.
- **Automatic galleries:** Lightroom no longer creates notes or adds and
  removes figures. Removing a photo from a collection leaves its figures.
- **Viewing images in other terminals:** the plugin needs the kitty
  graphics protocol. Other terminals still edit, check, and follow links.

## Migration

A one-time script, not shipped, does most of each site. In both sites, a
link whose text matches its target note's current title, the file name
without `.md`, gets empty text, so that it follows later title changes.

Links were first content paths from any note, with no `/`. When links
changed to the usual Markdown rule, `/` was added to every link to content,
476 in the two sites, which keeps each link's target; both sites then
rendered byte-identical output.

### gary.burd.info

1. Move `.vaultsite.nosync/*` to the root, except `fullsize/`, and notes
   and `attachments/` into `content/`.
2. For each note, add `title:` from its file name, then move it to the path
   that its permalink names: `/articles/azt/` becomes
   `content/articles/azt.md`, and `/` becomes `content/index.md`. Every URL
   stays the same. The not-found page, `/error.html`, becomes a template
   rendered by `publish.Render "/error.html"`.
3. In notes with `cssclasses: [image-grid]`, turn each run of figures
   into a list of images, a gallery. Remove `cssclasses`,
   `vaultsite-permalink`, `lightroom-collection`, and `lightroom-path`.
4. Create the Archive Photos web service, add every gallery's photos, and
   publish to a directory outside the repository. Photo IDs are the same in
   both plugins, since both come from the Lightroom UUID. Link it as
   `content/photos`.
5. Rewrite each photo link: `[![](T)](vaultsite-fullsize:garyburd/{p})`
   becomes `![](photos/{p}.jpg)`.
6. Rename any `attachments/` files with unsafe names, and update their
   links.
7. Compare `vaultsite deploy -n` with the current site. Expect only photo
   asset URLs to change, since the archive renders new JPEG bytes.
8. Delete `.obsidian/`, the three `.base` files,
   `Galleries/Attachments/thumbs/`, `fullsize/`, and the Vault Photos
   service and plugin.

### don.burd.info

`Don Burd.md` becomes `content/index.md`. `Animals.md`, `Landscapes.md`,
and `Penguins.md` move to `content/` unchanged, keeping their URLs, and
gain titles. `Oops.md` becomes the not-found template. `Z/` moves to
`content/Z/`. The site used hard line breaks. Captions are one line each,
so only one break, mid-sentence in `Don Burd.md`, becomes a space.

## Later

- **Name.** vaultsite keeps its name for now, though without a vault it
  describes the old design. Candidates for a later rename: **cairn**, a
  stack of stones that marks a trail; **sheaf**, a bundle of pages;
  **pagetree**; and **folio**. A rename touches the Go module path, the
  repository, the binary, the guide, and the front matter prefix, which
  should follow the name, as in `cairn-draft`.
