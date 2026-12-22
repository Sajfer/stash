# stash

A paste board for my own devices: paste, drop or share links, text, pictures
and files, and find them again on the others. Open pages update live.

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
  some-command | curl -F 'text=<-' https://stash.lab.bretting.se/api/items
  ```

## Configuration

| Variable | Default | |
|---|---|---|
| `STASH_ADDR` | `:8080` | Listen address |
| `STASH_DATA_DIR` | `data` | SQLite database and file contents |
| `STASH_MAX_UPLOAD_MB` | `512` | Largest single upload |
| `STASH_FETCH_TITLES` | `true` | Look up titles of saved links, from public addresses only |

## API

| | |
|---|---|
| `GET /api/items?q=&kind=&limit=` | List; `kind` is `text`, `link`, `image` or `file` |
| `POST /api/items` | Save a form with `text`, `url`, `title` and any number of `file` |
| `DELETE /api/items/{id}` | Delete |
| `PUT`, `DELETE /api/items/{id}/pin` | Pin, unpin |
| `GET /files/{id}` | Contents; `?download` to force a download |

## Release

Set `version` and `appVersion` in `deployments/Chart.yaml`, then tag the commit
`v<appVersion>`. GitHub Actions builds the image, and `targetRevision` in the
gitops repo's `applications/stash.yaml` picks the version to run.
