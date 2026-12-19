# SilverBullet

A [Marmot](https://github.com/marmotdata/marmot) community plugin that catalogs the pages of a [SilverBullet](https://silverbullet.md) space, so the notes that explain a dataset or a decision can be found next to the data they describe. It can also let Marmot tasks read and edit those pages, with each change approved first.

## What it catalogs

Each Markdown page becomes a `Page` asset named by its path, such as `Projects/Marmot`, with:

- its folder, size, created and last modified times and a link to open it in SilverBullet
- tags from the frontmatter `tags` key and from `#hashtags` in the page
- the frontmatter as metadata
- a description from the frontmatter `description` key, or else the first paragraph
- the page's Markdown as documentation, up to 256 KiB a page

A `[[wiki link]]` to another page in the space becomes a `REFERENCES` edge between the two pages.

The plugin leaves out files that aren't Markdown, hidden files and folders, the `_plug` and `Library` folders and the configuration pages `CONFIG.md`, `SETTINGS.md`, `PLUGS.md` and `SECRETS.md`, which often hold API keys. A page over 1 MiB is cataloged without its content.

## Install

```bash
marmot plugins install charlie-haley/silverbullet
```

## Settings

| Setting | Required | Description |
| --- | --- | --- |
| `url` | Yes | The address of the SilverBullet server, such as `https://notes.example.com`. Include the port when it isn't 443, such as `http://192.0.2.10:3000` |
| `token` | No | An API token from the SilverBullet dashboard. Leave it out if the server has no sign-in |
| `max_pages` | No | The most pages one run catalogs. Defaults to 10000 |

The standard `tags`, `filter`, `external_links` and `zone` settings work as for every plugin. A filter matches page names, so `exclude: ["^Journal/"]` leaves out a journal folder.

## Signing in

SilverBullet accepts an API token as a bearer token. To create one, open the SilverBullet dashboard at `/.dashboard` on your server, create an API token for the account the plugin should act as and set it as the plugin's `token`. The plugin can read every page that account can read, and its tools can change every page that account can change.

A server with no sign-in needs no token.

## Sample pipeline

```yaml
name: silverbullet-notes
runs:
  - silverbullet:
      url: https://notes.example.com
      token: ${SILVERBULLET_TOKEN}
      filter:
        exclude: ["^Journal/"]
      tags:
        - notes
```

## Tools

The plugin offers tools a Marmot task can use. Each write is planned first, shows a diff of the page and waits for the approvals the task sets. Marmot treats the writes as changes the plugin can't undo.

| Tool | What it does |
| --- | --- |
| `read_page` | Returns a page's current Markdown and when it last changed |
| `write_page` | Creates a page, or replaces the whole of one |
| `append_to_page` | Adds Markdown to the end of an existing page |
| `edit_page` | Replaces up to 5 exact pieces of text in a page, in order. Each must occur exactly once, or nothing is written |

Every write takes an optional `expected_last_modified`, as `read_page` returns it, and refuses if anyone changed the page since. A write also refuses if the page changed between its plan and its approval.

The tools write only pages the plugin catalogs. They never add Space Lua blocks or `${...}` expressions, or change existing ones, because SilverBullet runs them in the browser of everyone who opens the page. Each text value is at most 1 KiB, the limit Marmot sets on a tool's parameters, so use `edit_page` or `append_to_page` for long pages.

## Develop

Run `go test ./...`. To try a build against your own server, run `marmot plugins dev` in this folder. To release, push a tag such as `v0.1.0`.
