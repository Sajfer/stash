# stash

A paste board for my own devices: paste, drop or share links, text, pictures
and files, and find them again on the others.
Things can be tagged, and open pages update live. A link straight to a picture
or video is saved with a copy, so it still plays when the link stops working.

## Security

There is no login: **anyone who can reach it can read and delete everything.**
Only run it on a private network. Requests from other websites are refused,
and saved files never run as part of the site.

## Use

- **Computer**: Ctrl+V anywhere on the page, drop files on it, or type and
  press Ctrl+Enter.
- **Android**: install the page as an app from Chrome's menu; Stash then shows
  up in the share sheet.
- **iPhone/iPad**: use the Paste button, or make a Shortcut that is shown in
  the share sheet, with the action *Get Contents of URL*: `POST` to
  `https://stash.lab.bretting.se/api/items`, request body *Form*, and either a
  text field `text` or a file field `file` set to *Shortcut Input*.
- **Terminal**:

  ```sh
  curl -F 'text=https://example.com' https://stash.lab.bretting.se/api/items
  curl -F 'file=@photo.jpg' https://stash.lab.bretting.se/api/items
  curl -F 'text=Pancakes' -F 'tags=recipes, dinner' https://stash.lab.bretting.se/api/items
  some-command | curl -F 'text=<-' https://stash.lab.bretting.se/api/items
  ```

## Configuration

| Variable | Default | |
|---|---|---|
| `STASH_ADDR` | `:8080` | Listen address |
| `STASH_DATA_DIR` | `data` | SQLite database and file contents |
| `STASH_MAX_UPLOAD_MB` | `512` | Largest single upload |
| `STASH_FETCH_LINKS` | `true` | Look up titles of saved links and keep a copy of linked pictures and videos, from public addresses only |
| `STASH_MAX_MEDIA_MB` | `100` | Larger pictures and videos stay ordinary links |
| `TZ` | UTC | Time zone of the dates on the page |

## API

| | |
|---|---|
| `GET /api/items?q=&kind=&tag=&limit=` | List; `kind` is `text`, `link`, `image` or `file` |
| `POST /api/items` | Save a form with `text`, `url`, `title`, `tags` (comma-separated) and any number of `file` |
| `DELETE /api/items/{id}` | Delete |
| `PUT`, `DELETE /api/items/{id}/pin` | Pin, unpin |
| `POST /api/items/{id}/tags` | Add the tags in the form field `tags` |
| `DELETE /api/items/{id}/tags?tag=` | Remove a tag |
| `GET /api/tags` | Tags in use |
| `GET /files/{id}` | Contents; `?download` to force a download |

## Development

`go run .` and open http://localhost:8080. The page is Go templates
(`web/templates`) with [htmx](https://htmx.org); `web/static/app.js` only does
what htmx cannot, like the clipboard. htmx and idiomorph are copied into
`web/static`, with the version in the file name, so there is no build step. To
update one, replace the file and its name in `page.html`.

## Release

Set `version` and `appVersion` in `deployments/Chart.yaml`, then tag the commit
`v<appVersion>`. GitHub Actions builds the image, and `targetRevision` in the
gitops repo's `applications/stash.yaml` picks the version to run.
