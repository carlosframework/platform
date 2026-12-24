# Resizing images

A page can ask for any image in your app's asset folders at the size it shows it, and get a small copy instead of the whole file. Each server that runs your app makes a copy the first time a page asks for it, keeps it, and answers later requests from what it kept. Visitors whose requests arrive at another server are answered from there too. A resized copy carries no metadata: the location, the camera details and any comments in the original are removed.

You need:

- Asset folders, shipped with `--assets`. Only images under them can be resized.
- A deployment with image resizing turned on. Its operator turns it on for each server. On a server without it, a request under `/.carlos/img/` reaches your app like any other path.

## The URL

An image URL is `/.carlos/img/`, then the options, then the image's own path and query: `/.carlos/img/<options>/<path>?<query>`. For example, `/.carlos/img/w=80,h=80,fit=cover/media/avatar.jpg` is `/media/avatar.jpg` cropped to an 80 by 80 square.

The path must be under one of the release's asset folders, with no `.` or `..` parts, no doubled slashes and no `%` anywhere in it. Any character in it other than an ASCII letter, a digit or one of `-._~$&+,/:;=@` is percent-encoded, byte by byte in UTF-8, as `carlos images url` and the recipes below write it: `/media/my photo.jpg` is `/media/my%20photo.jpg`. The query is kept exactly as written and is part of which image it is. Because the URL starts with `/.carlos/img/`, it works on every hostname of the app, custom domains included.

## Options

Options are `key=value` pairs separated by commas, in the order of this table, each at most once. Give `w`, `h` or both.

| Option | Values | Default |
|---|---|---|
| `w` | width in pixels, 1 to 4096 | none |
| `h` | height in pixels, 1 to 4096 | none |
| `fit` | `inside` fits the whole image in the box. `cover` fills the box and crops the rest from the centre, and needs both `w` and `h`. | `inside` |
| `q` | quality, 1 to 100 | chosen for each format |
| `f` | `avif`, `webp`, `jpeg` or `png` | the best format the browser accepts |
| `s` | the signature (see [Signing a URL](/docs/images#signing-a-url)) | none |

Each image has exactly one URL for each set of options. A default written out (`fit=inside`), options out of order, a number with a leading zero or an unknown option is refused with 400. An image is never made larger than the original: a size past the original's gives the original's size, with its shape kept.

## Sizes that need no signature

Ship with `--image-sizes 48,80,112,160`, or save `"imageSizes": [48, 80, 112, 160]` in `.carlos/config`, and a page can ask for those sizes without a signature. Give 1 to 8 sizes, each 16 to 4096 pixels, with none twice. The sizes belong to the release, as the asset folders do.

Without a signature, a page may ask for a width from the list, a square of one of those sizes, or a height from the list on its own, fitted inside or cropped to cover, with no `q` and no `f`. Anything else needs a signed URL, and without one it is refused with 403 before the image is read. An app that declares no sizes needs a signature on every image URL.

## Examples

An avatar shown at 80 pixels, with a sharper copy for high-density screens:

```html
<img src="/.carlos/img/w=80,h=80,fit=cover/media/avatar.jpg"
     srcset="/.carlos/img/w=160,h=160,fit=cover/media/avatar.jpg 2x"
     width="80" height="80" alt="">
```

A product photo that is 112 pixels wide on a phone and 160 on a wider screen, where the browser picks the copy it needs:

```html
<img src="/.carlos/img/w=160/media/photo.jpg"
     srcset="/.carlos/img/w=112/media/photo.jpg 112w,
             /.carlos/img/w=160/media/photo.jpg 160w"
     sizes="(min-width: 600px) 160px, 112px" alt="">
```

Both use only the sizes 48, 80, 112 and 160, so they work without a signature on `shop.example.com` once the app ships with `--image-sizes 48,80,112,160`.

## Signing a URL

Any other size, a quality or a format needs a URL signed with the app's image key. `carlos images key --app shop` creates the key, and your app reads it from `CARLOS_IMAGE_KEY` after its next restart. Sign URLs in your app's own code, on the server. The key must never reach a browser.

The signature is an HMAC-SHA256 of `carlos-img-v1`, the options, the image's path before percent-encoding (`/media/my photo.jpg`, not `/media/my%20photo.jpg`) and its query as written, joined by newlines, with an empty line for no query. Keep the first 16 bytes, encode them as base64url without padding, and put the key id and a dot in front. It goes last in the options, as `s=`. A signed URL works on every hostname of the app and does not expire.

Each recipe below is one function that uses only the language's standard library. With the key `vectorsa.AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA`, the options `w=80,h=80,fit=cover` and the path `/media/avatar.jpg`, both give `/.carlos/img/w=80,h=80,fit=cover,s=vectorsa.HJgcwdNmB2v6KS7s-cmGDg/media/avatar.jpg`.

```go
import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
)

// keyValue is CARLOS_IMAGE_KEY: the key id, a dot, and the key in base64url.
// options are written as in the table above, without s, for example "w=320,q=75".
// sourcePath is the image's path as your app serves it, before percent-encoding, for example "/media/my photo.jpg".
// rawQuery is the image's query without the "?", or "" for none.
func signImageURL(keyValue, options, sourcePath, rawQuery string) (string, error) {
	kid, encoded, ok := strings.Cut(keyValue, ".")
	key, err := base64.RawURLEncoding.DecodeString(encoded)
	if !ok || err != nil {
		return "", errors.New("CARLOS_IMAGE_KEY should be a key id, a dot and a key")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("carlos-img-v1\n" + options + "\n" + sourcePath + "\n" + rawQuery))
	s := kid + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	u := "/.carlos/img/" + options + ",s=" + s + (&url.URL{Path: sourcePath}).EscapedPath()
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	return u, nil
}
```

```js
import { createHmac } from "node:crypto";

const unescaped = /[A-Za-z0-9\-._~$&+,/:;=@]/;

// keyValue is CARLOS_IMAGE_KEY: the key id, a dot, and the key in base64url.
// options are written as in the table above, without s, for example "w=320,q=75".
// sourcePath is the image's path as your app serves it, before percent-encoding, for example "/media/my photo.jpg".
// rawQuery is the image's query without the "?", or "" for none.
export function signImageURL(keyValue, options, sourcePath, rawQuery) {
  const dot = keyValue.indexOf(".");
  if (dot < 0) {
    throw new Error("CARLOS_IMAGE_KEY should be a key id, a dot and a key");
  }
  const kid = keyValue.slice(0, dot);
  const key = Buffer.from(keyValue.slice(dot + 1), "base64url");
  const mac = createHmac("sha256", key)
    .update(`carlos-img-v1\n${options}\n${sourcePath}\n${rawQuery}`)
    .digest();
  const s = `${kid}.${mac.subarray(0, 16).toString("base64url")}`;
  const path = Array.from(new TextEncoder().encode(sourcePath), (b) => {
    const c = String.fromCharCode(b);
    return b < 0x80 && unescaped.test(c) ? c : `%${b.toString(16).toUpperCase().padStart(2, "0")}`;
  }).join("");
  const query = rawQuery ? `?${rawQuery}` : "";
  return `/.carlos/img/${options},s=${s}${path}${query}`;
}
```

## Changing or removing the key

`carlos images rotate-key --app shop` makes a new key. Your app signs with it after its next restart, and URLs signed with the previous key keep working until the next rotation. So rotate a second time only once no page still uses URLs signed before the first.

`carlos images key --app shop --delete` removes both keys. Servers that can reach the platform stop accepting the app's signed URLs within about a minute, and a server that cannot within an hour. A key retired by a second rotation stops working the same way. URLs that need no signature keep working.

## The original image

The server fetches the original from your app as it fetches any asset, without the visitor's cookies or headers. Your app must answer with a 200 that sets a lifetime in `Cache-Control`, such as `max-age=86400`, with no `Set-Cookie`, not as HTML, and at most 32 MiB. There is no default lifetime. Without one the request is refused with 422 and `Carlos-Image: source-not-cacheable`.

A copy never lives longer than the original it was made from, and `carlos assets purge --app shop` removes copies with their originals. An original sent with `Cache-Control: no-transform` is never resized: the request is refused with 422 and `Carlos-Image: no-transform`.

## Formats and metadata

Without `f`, the browser's `Accept` header picks the format: AVIF when the browser accepts it and the server offers it, else WebP, else JPEG, or PNG for an image with transparent parts. These answers carry `Vary: Accept`. With `f`, you get that format whatever the browser accepts, and `f=jpeg` puts a transparent image on white.

Resizing reads JPEG, PNG and WebP. Any other file, such as an SVG, a GIF or an animated image, is sent as it is, with `Carlos-Image: passthrough`. A resized copy is turned the right way up first, then has all its metadata removed. A file sent as it is keeps your app's bytes, metadata included.

## Limits

| Limit | Value |
|---|---|
| Original | 32 MiB, 40 megapixels, 16384 pixels a side |
| Copy | 4096 pixels a side, 16 MiB |
| Time to make one copy | 10 seconds |
| Copies a server makes at once | half its processors, at least 1, unless its operator sets another number |
| Copies made for one app without a signature | 2 a second on each server, in bursts of up to 10, unless its operator sets other numbers |
| Copies made for one app with a signature | 5 a second on each server, in bursts of up to 20, unless its operator sets other numbers |

The limits count copies being made, not copies already kept. While another app is waiting, one app uses at most half of what a server makes at once, and its signed requests go before its unsigned ones. Copies count against the app's share of the server's asset cache.

An original over 40 megapixels or 16384 pixels a side is refused with 422 and `Carlos-Image: too-large`, and one over 32 MiB with 422 and `Carlos-Image: source-not-cacheable`. Asking again gets the same answer: these need a smaller original. A copy that would be over 16 MiB is refused with 422 and `Carlos-Image: invalid`, and so is one not made within 10 seconds, which may be made in time when the server has less to do.

When the server cannot make a copy just now, the answer is 503 with `Carlos-Image: busy` and `Retry-After: 2`. It may be making as many copies as it can, the app may have used up its rate, the original may not have been fetched, or the server may be part way through an update. Wait at least `Retry-After` before asking again; a later request usually works, but nothing promises it will. The server never sends the original in place of a copy, so a busy server shows a missing image rather than the full-size one.

## Answers

Every answer that got as far as the original carries a `Carlos-Image` header:

| Status | `Carlos-Image` | Meaning |
|---|---|---|
| 200 | `resized` | A resized copy. `Carlos-Cache` says `miss` the first time and `hit` after that. |
| 200 | `passthrough` | The original, unchanged, as resizing does not read its format. |
| 422 | `source-not-cacheable` | The original sets no lifetime, or cannot be kept. |
| 422 | `no-transform` | The original says `Cache-Control: no-transform`. |
| 422 | `too-large` | The original is over 40 megapixels or 16384 pixels a side. |
| 422 | `invalid` | The original is damaged, or its copy would be over 16 MiB or was not made within 10 seconds. |
| 503 | `busy` | The server could not make the copy just now: it is busy, the app has used up its rate, the original could not be fetched, or the server is updating. Wait at least `Retry-After` before trying again. |

Refusals that come before any work carry no `Carlos-Image`: 400 for options not written in their one spelling, 403 for a missing or wrong signature, 404 for a path outside the asset folders, and 405 for a method other than `GET` and `HEAD`.
