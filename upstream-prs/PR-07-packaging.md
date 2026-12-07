# 7/13 manager: stream the bundle zip; serve it only when complete

Branch: `upstream/07-packaging`, one commit on `upstream/06-upload-token`.

## Motivation

Packaging ran `zip -r` on the collected directory, which keeps every source file until the end: the manager needed twice the bundle size on disk, and node zips were compressed a second time. `/bundle` served whatever file existed at the bundle path, so a client polling during packaging could download a half-written zip with `200`.

## Changes

- `compress.go`: the manager writes the zip itself and deletes each collected file once it is in the archive, so it needs about one bundle of disk. Already compressed files (node zips, `.gz`, `.txz`) are stored.
- `/bundle` answers `404` until packaging has recorded the finished file, and only serves a regular file.

## Compatibility

Same archive layout and file names.

## Tests

2 new tests: the archive content and the peak disk use while packaging, and `/bundle` before packaging.
