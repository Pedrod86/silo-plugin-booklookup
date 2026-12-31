# Book Lookup for Silo

A Silo plugin that searches every major book and audiobook metadata provider at once, merges the results, and fills missing fields from the other sources.

It has two parts:

- **Metadata provider** (`metadata_provider.v1`, ID `book-lookup`) for **ebook** and **audiobook** libraries. It supplies covers, descriptions, authors, narrators, series and position, ISBN-10/13, ASIN, publisher, page count, runtime, genres and ratings.
- **Book Lookup page** (`http_routes.v1`), shown in Silo's menu. You can search by title, author, ISBN or ASIN, choose which sources to use, compare results and copy IDs.

## Sources

| ID | Source | Books | Audio | Key |
|---|---|:-:|:-:|---|
| `hardcover` | Hardcover (GraphQL) | ✓ | ✓ | Free token, needed |
| `googlebooks` | Google Books API | ✓ | ✓ | Optional (raises quota) |
| `openlibrary` | Open Library | ✓ | ✓ | – |
| `isbndb` | ISBNdb API v2 | ✓ | ✓ | Paid key, needed |
| `apple` | Apple Books (iTunes Search) | ✓ | ✓ | – |
| `audible` | Audible catalog API | | ✓ | – |
| `audnexus` | Audnexus (ASIN lookups) | | ✓ | – |

Goodreads, Amazon and StoryGraph aren't included because none of them has a public API. Getting their data would mean scraping their sites, which breaks often and goes against their terms.

## How matching works

- **Search:** every enabled source is queried in parallel, with a 12-second limit and a rate limit per source. Results are grouped by ISBN-13, then ASIN, then title plus author surname. An ebook is never grouped with an audiobook.
- **Ranking:** results are ordered by how closely the title, author and year match, plus how many sources agree. For books, Hardcover's fields take priority, then Google, Open Library, ISBNdb and Apple. For audiobooks, Audible and Audnexus come first.
- **Get metadata:** the source you picked loads first. With **Fill gaps** on, the other sources fill any empty fields using their own IDs and the ISBN or ASIN. A record found that way is only used if its title matches.
- A bare ISBN (`978…`) or ASIN (`B0…`) in the title field is detected automatically.
- Silo sends the book's title and author as one string (`Dune Frank Herbert`). The plugin searches it as keywords and works out which words are the author, so the novel *Dune* ranks above a study guide called *Frank Herbert's Dune*.

## Grab metadata into your library

On the Book Lookup page, open a result and use **Grab metadata**: find the book in your library and apply the result to it. The plugin:

1. links the book to the result's IDs (its source ID, ISBN and ASIN) with Silo's match, so later refreshes keep it,
2. writes the result's title, description, subtitle, year, release date, publisher, genres and runtime straight onto the book, and
3. downloads the result's cover and uploads it as the book's cover.

The page then lists what it applied and warns about any step that didn't work.

- Admins only, because it changes library metadata.
- Needs an **API key from an admin account** in the plugin's settings (**Silo API key**). Make it unscoped, or scoped to cover catalog reads, metadata edits, artwork and match repair.
- **Silo address** defaults to `http://127.0.0.1:8080`. Change it if the plugin reaches Silo another way.
- Authors and narrators come through the match step, so keep Book Lookup in that library's metadata provider chain.
- A link such as `…/booklookup?content_id=<id>&q=<title>` opens the page ready to grab metadata for that one book.

## Build

The plugin needs Go 1.26 and the Silo plugin SDK v0.36.0.

```bash
make test                                  # go mod tidy, vet, tests
make package                               # dist/silo-plugin-booklookup-linux-amd64.zip
make package GOOS=linux GOARCH=arm64       # for ARM servers
```

You can also push this folder to GitHub. The included workflow (`.github/workflows/release.yml`) builds zips for linux amd64/arm64, darwin arm64 and freebsd amd64 on every push. Download them from the run's **Artifacts**. Pushing a `v1.0.1`-style tag also attaches the zips to a GitHub release.

## Install

1. Download the zip for your server from the [latest release](../../releases/latest) (`linux-amd64` for most VPSes). In Silo, go to **Admin → Plugins → Upload Plugin** and upload it.
2. Open the plugin's settings:
   - **Region:** your Audible or Apple store (default `uk`).
   - **ISBNdb API key** and **ISBNdb plan** (Basic, Premium or Pro; this sets the host and the request rate).
   - **Hardcover API token:** get one at hardcover.app → Settings → API.
   - **Google Books API key:** optional.
   - **Enabled sources:** leave empty to use everything that is configured.
   - **Fill gaps:** on or off.
3. Add **Book Lookup** to the metadata provider chain of each ebook or audiobook library, and drag it above the built-in providers if you want it to lead.
4. Open **Book Lookup** from the navigation menu to search manually.

## Layout

```
main.go            SDK glue: metadata provider, HTTP route adapter, settings
manifest.json      capabilities, routes, settings form
books/             sources + merge engine (standard library only, fully tested)
lookup/            lookup page (index.html, embedded) + JSON API
```

## Open the lookup page from a book

The page accepts search terms in its URL and searches as soon as it loads. Any link, bookmark or injected button can open it pre-filled:

```
…/booklookup?q=Dune&author=Frank%20Herbert&type=ebook
…/booklookup?isbn=9780441013593
…/booklookup?asin=B002V1OF70&type=audiobook
```

To re-match a book in your library from its own page, use Silo's **Identify** (or **Edit metadata → Search**) and pick **Book Lookup** as the provider. That uses the same merged search.

Lookup page API (behind Silo auth): `GET …/booklookup/api/sources`, `…/api/search?q=&author=&type=ebook|audiobook&sources=a,b`, `…/api/item?primary=<source>&<source>=<id>&isbn=&asin=`.
